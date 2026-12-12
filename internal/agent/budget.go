// token 估算、上下文窗口预算与任务级调用预算（对应 Rust agent/budget.rs）。
//
// 估算刻意保守：CJK 按 1 token/字符、ASCII 按 1/4，再统一加 10% 余量并向上
// 取整。它只用于「是否会超限」的决策，不宣称跨模型精确。
package agent

import (
	"math"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/textutil"
)

// 除输出预算外额外预留的安全余量（系统提示、工具定义与协议开销）。
const SafetyMarginTokens uint32 = 256

// 单条工具结果回传上限；超出由调用方分页或改传产物引用。
const ToolResultTokenLimit uint32 = 8_192

// 子任务回传父会话的上限（摘要 + 产物引用）。
const SubagentReturnTokenLimit uint32 = 8_192

// BudgetConfig 是上下文与压缩参数。
type BudgetConfig struct {
	// ContextWindow 是模型上下文窗口（token）。
	ContextWindow uint32 `json:"context_window"`
	// OutputLimit 是单请求输出上限（token）。
	OutputLimit uint32 `json:"output_limit"`
	// CompactPct 是自动压缩触发比例（可用输入预算的百分比，50~90）。
	CompactPct uint32 `json:"compact_pct"`
	// RecentTokens 是保留近期历史的 token 数。
	RecentTokens uint32 `json:"recent_tokens"`
	// SummaryTokens 是摘要目标 token 数。
	SummaryTokens uint32 `json:"summary_tokens"`
	// CallBudget 是整篇调用预算；0 = 自动公式。
	CallBudget uint32 `json:"call_budget"`
}

// DefaultBudgetConfig 返回推荐默认值（与 Rust Default 一致）。
func DefaultBudgetConfig() BudgetConfig {
	return BudgetConfig{
		ContextWindow: 32_768,
		OutputLimit:   16_384,
		CompactPct:    75,
		RecentTokens:  4_096,
		SummaryTokens: 2_048,
		CallBudget:    0,
	}
}

// FromSettings 从设置快照取运行参数；未知 / 越界值收敛到推荐区间。
func (c BudgetConfig) FromSettings(settings *config.Settings) BudgetConfig {
	if settings == nil {
		return DefaultBudgetConfig()
	}
	return BudgetConfig{
		ContextWindow: clampInt64(settings.TranslationAgentContextWindow, 16_384, 2_097_152),
		OutputLimit:   clampInt64(settings.TranslationAgentOutputCap, 1_024, 262_144),
		CompactPct:    clampInt64(settings.TranslationAgentCompactPercent, 50, 90),
		RecentTokens:  clampInt64(settings.TranslationAgentRecentHistoryTokens, 512, 131_072),
		SummaryTokens: clampInt64(settings.TranslationAgentSummaryTokens, 256, 65_536),
		CallBudget:    clampInt64(settings.TranslationCallBudget, 0, 1_000_000),
	}
}

// Normalized 返回合法化后的副本：输出预算不能超过上下文窗口。
func (c BudgetConfig) Normalized() BudgetConfig {
	if c.ContextWindow < 1_024 {
		c.ContextWindow = 1_024
	}
	if c.OutputLimit > c.ContextWindow {
		c.OutputLimit = c.ContextWindow
	}
	if c.CompactPct < 50 {
		c.CompactPct = 50
	}
	if c.CompactPct > 90 {
		c.CompactPct = 90
	}
	return c
}

// AvailableInput 返回可用输入预算：窗口 − 输出上限 − 安全余量。
func (c BudgetConfig) AvailableInput() uint32 {
	return AvailableInput(c.ContextWindow, c.OutputLimit)
}

// CompactThreshold 返回自动压缩触发阈值（token）。
func (c BudgetConfig) CompactThreshold() uint32 {
	available := c.AvailableInput()
	return uint32(uint64(available) * uint64(c.CompactPct) / 100)
}

func clampInt64(value, min, max int64) uint32 {
	if value < min {
		value = min
	}
	if value > max {
		value = max
	}
	return uint32(value)
}

// EstimateTokens 是保守 token 估算：CJK 1 token/字符，ASCII 1/4，非 ASCII
// 其他字符按 1；最后加 10% 余量并向上取整。空串为 0，非空至少为 1。
func EstimateTokens(text string) uint32 {
	var quarters uint64
	for _, r := range text {
		quarters += tokenQuarters(r)
	}
	// ceil(quarters / 4 × 1.1)，整数运算避免 50 × 1.1 被向上取整成 56。
	return uint32(min((quarters*11+39)/40, math.MaxUint32))
}

func tokenQuarters(r rune) uint64 {
	if r < utf8.RuneSelf {
		return 1
	}
	return 4
}

// RequestFits 判断请求是否装得下：输入估算 + 输出上限 + 安全余量 ≤ 窗口。
func RequestFits(inputEst, outputCap, window uint32) bool {
	return uint64(inputEst)+uint64(outputCap)+uint64(SafetyMarginTokens) <= uint64(window)
}

// AvailableInput 返回可用输入预算：窗口扣掉输出上限与安全余量，不能下溢。
func AvailableInput(window, outputCap uint32) uint32 {
	return subtractSaturating(subtractSaturating(window, outputCap), SafetyMarginTokens)
}

// AutoCallBudget 返回自动调用预算：`64 + 32 × 初始分块数`。
//
// 每个块至少要经历扫描、翻译、审查，再加上主 Agent 调度、压缩摘要与失败重派，
// 单块的真实调用量远高于 16；留足余量避免正常任务被预算截断。
func AutoCallBudget(chunks uint32) uint32 {
	return uint32(min(64+32*uint64(chunks), math.MaxUint32))
}

// TruncateToTokens 返回预算能容纳的最长完整前缀。摘要可能长期保留，
// 截短时复制结果，避免引用整段历史。
func TruncateToTokens(text string, limit uint32) string {
	prefix := tokenPrefix(text, limit)
	if len(prefix) < len(text) {
		return strings.Clone(prefix)
	}
	return text
}

// ceil(11q/40) ≤ limit 等价于 q ≤ floor(40 × limit / 11)。
// 每个字符的成本为正，因此首个超限字符就是切点。
func tokenPrefix(text string, limit uint32) string {
	budget := uint64(limit) * 40 / 11
	for i, r := range text {
		cost := tokenQuarters(r)
		if cost > budget {
			return text[:i]
		}
		budget -= cost
	}
	return text
}

func tokenSuffix(text string, limit uint32) string {
	budget := uint64(limit) * 40 / 11
	i := len(text)
	for i > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:i])
		cost := tokenQuarters(r)
		if cost > budget {
			break
		}
		budget -= cost
		i -= size
	}
	return text[i:]
}

// ManualGrant 是一次手动追加预算的记录（只保留数字与原因码，不保留自由文本正文）。
type ManualGrant struct {
	Amount uint32 `json:"amount"`
	Reason string `json:"reason"`
	AtMS   uint64 `json:"at_ms"`
}

// BudgetSnapshot 的 Limit 含手动追加，AttemptBudget.Limit 只保存基础值。
type BudgetSnapshot = contract.BudgetSnapshot

// BudgetTracker 是任务级调用预算；跨重试、返工与恢复不清零。
type BudgetTracker struct {
	mu      sync.Mutex
	state   AttemptBudget
	grants  []ManualGrant
	started time.Time
}

// NewBudgetTracker 使用显式上限；`0` 表示不限制（仅探测 / 测试），生产应使用
// AutoBudgetTracker。
func NewBudgetTracker(limit uint32) *BudgetTracker {
	return &BudgetTracker{state: AttemptBudget{Limit: limit}, started: time.Now()}
}

// RestoreBudgetTracker 直接恢复实际消耗。逐次扣减会把超出基础额度的调用丢掉。
func RestoreBudgetTracker(attempts AttemptBudget) *BudgetTracker {
	b := NewBudgetTracker(attempts.Limit)
	b.state.ModelCalls = attempts.ModelCalls
	b.AddManual(attempts.ManualExtra, "restart_resume")
	return b
}

// AutoBudgetTracker 按初始分块数使用自动公式。
func AutoBudgetTracker(chunks uint32) *BudgetTracker {
	return NewBudgetTracker(AutoCallBudget(chunks))
}

// TryConsumeCall 消耗一次调用；预算耗尽返回 false，且不增加计数。
func (b *BudgetTracker) TryConsumeCall() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit := addSaturatingU32(b.state.Limit, b.state.ManualExtra)
	if b.state.Limit != 0 && b.state.ModelCalls >= limit {
		return false
	}
	b.state.ModelCalls = addSaturatingU32(b.state.ModelCalls, 1)
	return true
}

// AddManual 手动追加预算并记录原因；只增不减。返回追加后的快照。
func (b *BudgetTracker) AddManual(amount uint32, reason string) BudgetSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	if amount > 0 {
		b.state.ManualExtra = addSaturatingU32(b.state.ManualExtra, amount)
		b.grants = append(b.grants, ManualGrant{
			Amount: amount,
			Reason: sanitizeGrantReason(reason),
			AtMS:   uint64(time.Since(b.started).Milliseconds()),
		})
	}
	return b.state.Snapshot()
}

// Snapshot 返回当前预算快照。
func (b *BudgetTracker) Snapshot() BudgetSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.Snapshot()
}

// ManualGrants 返回手动追加记录副本。
func (b *BudgetTracker) ManualGrants() []ManualGrant {
	b.mu.Lock()
	defer b.mu.Unlock()
	grants := make([]ManualGrant, len(b.grants))
	copy(grants, b.grants)
	return grants
}

// Remaining 返回剩余调用数。
func (b *BudgetTracker) Remaining() uint32 { return b.Snapshot().Remaining }

// Elapsed 返回预算追踪器创建至今的时长（仅用于诊断展示）。
func (b *BudgetTracker) Elapsed() time.Duration { return time.Since(b.started) }

// Snapshot 让磁盘上的 Job 与运行中使用相同的饱和计算。
func (state AttemptBudget) Snapshot() BudgetSnapshot {
	limit := addSaturatingU32(state.Limit, state.ManualExtra)
	var remaining uint32
	if state.Limit == 0 {
		remaining = math.MaxUint32
	} else if limit > state.ModelCalls {
		remaining = limit - state.ModelCalls
	}
	return BudgetSnapshot{
		Used:        state.ModelCalls,
		Limit:       limit,
		ManualExtra: state.ManualExtra,
		Remaining:   remaining,
	}
}

// addSaturatingU32 复刻 Rust u32 的 saturating_add；预算字段语义依赖它。
func addSaturatingU32(a, b uint32) uint32 {
	sum := a + b
	if sum < a {
		return math.MaxUint32
	}
	return sum
}

// sanitizeGrantReason 去掉控制字符并截到 120 字符（与 Rust 一致）。
func sanitizeGrantReason(reason string) string {
	cleaned := strings.Map(func(ch rune) rune {
		if unicode.IsControl(ch) {
			return -1
		}
		return ch
	}, reason)
	return textutil.Head(cleaned, 120)
}
