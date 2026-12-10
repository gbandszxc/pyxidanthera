package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/llm"
)

// SummarySystem 是摘要请求的固定系统提示。不得改成「自由总结」。
const SummarySystem = "你是上下文压缩器。只输出结构化摘要，不含原文、译文或任何逐字引用。\n" +
	"摘要必须依次覆盖：\n" +
	"1. 目标（当前任务要完成什么）；\n" +
	"2. 已确认约束（术语、风格、用户确认结果及其版本）；\n" +
	"3. 有效产物版本（已提交/已审查/待修复的块与版本号）；\n" +
	"4. 进度（完成到哪一步、当前块）；\n" +
	"5. 未决问题（需要后续处理或用户确认的事项）；\n" +
	"6. 下一步（接下来应执行的最小动作）。\n" +
	"控制在给定输出上限内；信息不足时写「未知」，不得编造。"

// CompactionEvent 是压缩生命周期事件的字符串值（只用于结构化记录，不携带正文）。
type CompactionEvent string

const (
	CompactionEventStart  CompactionEvent = "compact_start"
	CompactionEventDone   CompactionEvent = "compact_done"
	CompactionEventFailed CompactionEvent = "compact_failed"
)

// CompactionRecord 是一次压缩事件的结构化记录。
//
// 只含估算计数、耗时、保留范围与结果码；不包含摘要正文、原文、译文或提示词。
// 宿主可据此写入 Job 会话记录（sessions/journal.jsonl）。
type CompactionRecord struct {
	Event CompactionEvent
	// BeforeTokens / AfterTokens 是压缩前 / 压缩后的上下文估算 token。
	BeforeTokens *uint32
	AfterTokens  *uint32
	// KeepFrom 是保留区起点（历史消息下标）。
	KeepFrom *int
	// Retained 是保留的原始消息条数。
	Retained  *int
	ElapsedMS uint64
	// Code 是失败原因码；成功与开始事件为空。
	Code string
}

// CompactionConfig 是压缩参数与依赖。
type CompactionConfig struct {
	// Budget 是上下文与压缩参数。
	Budget BudgetConfig
	// Scope 是 Job 身份（用于日志与调度许可）。
	Scope JobScope
	// Scheduler 是可选的全局模型请求闸门；摘要请求同样经过它。
	Scheduler ModelScheduler
	// Tracker 是可选的调用预算；摘要调用计入任务总预算。
	Tracker *BudgetTracker
	// Journal 是可选的压缩事件记录钩子（不改变压缩策略或语义）。
	Journal func(CompactionRecord)
}

// NewCompactionConfig 构造压缩配置。
func NewCompactionConfig(budget BudgetConfig, scope JobScope) CompactionConfig {
	return CompactionConfig{Budget: budget, Scope: scope}
}

// WithScheduler 注入全局模型闸门。
func (c CompactionConfig) WithScheduler(scheduler ModelScheduler) CompactionConfig {
	c.Scheduler = scheduler
	return c
}

// WithTracker 注入任务调用预算。
func (c CompactionConfig) WithTracker(tracker *BudgetTracker) CompactionConfig {
	c.Tracker = tracker
	return c
}

// WithJournal 注入压缩事件记录钩子；记录失败不影响压缩本身。
func (c CompactionConfig) WithJournal(journal func(CompactionRecord)) CompactionConfig {
	c.Journal = journal
	return c
}

// availableInput 返回预算可用输入（window − output − safety）。
func (c CompactionConfig) availableInput() uint32 {
	return AvailableInput(c.Budget.ContextWindow, c.Budget.OutputLimit)
}

// threshold 返回自动压缩触发阈值；compact_pct 收敛到 50~90（同 Rust）。
func (c CompactionConfig) threshold() uint32 {
	percent := c.Budget.CompactPct
	if percent < 50 {
		percent = 50
	}
	if percent > 90 {
		percent = 90
	}
	return uint32(uint64(c.availableInput()) * uint64(percent) / 100)
}

func (c CompactionConfig) record(record CompactionRecord) {
	if c.Journal != nil {
		c.Journal(record)
	}
}

// CompactionError 是摘要请求的失败（模型错误 / 空摘要），Code 用于日志与事件。
type CompactionError struct {
	Code   string
	Detail string
}

// Error 实现 error；模型错误文案与 Rust `CompactionError::Model` 一致。
func (e *CompactionError) Error() string {
	return "摘要请求失败: " + e.Detail
}

// CompletionClient 是发一次普通完成请求的能力（生产实现是 *llm.Client）。
type CompletionClient interface {
	Complete(ctx context.Context, req llm.Request) (*llm.Response, error)
}

// Compactor 实现 ContextCompactor：在完整请求 / 工具批次之间做结构化摘要。
//
// 原始历史不被覆盖：成功只返回新的投影，失败返回错误由调用方保留原记录并
// 停止运行（不无限压缩）。
type Compactor struct {
	client CompletionClient
	config CompactionConfig
}

// NewCompactor 构造压缩器；client 是当前 Job 的模型客户端。
func NewCompactor(client CompletionClient, config CompactionConfig) *Compactor {
	return &Compactor{client: client, config: config}
}

// Config 返回压缩配置。
func (c *Compactor) Config() CompactionConfig { return c.config }

// ShouldCompact 判断投影输入是否超过阈值。
//
// 可用输入为 0 时只要有任何输入就触发（同 Rust）。
func (c *Compactor) ShouldCompact(projectedTokens uint32) bool {
	if c.config.availableInput() == 0 {
		return projectedTokens > 0
	}
	return projectedTokens > c.config.threshold()
}

// Compact 强制压缩一次（不含阈值判断），返回新的历史投影与摘要用量。
func (c *Compactor) Compact(ctx context.Context, history []llm.Message) (CompactionResult, error) {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		c.journalFailure(nil, nil, nil, started, "cancelled")
		return CompactionResult{}, ErrCompactionCancelled
	}
	beforeTokens := projectedTokens(history)
	recentStart := recentStart(history, c.config.Budget.RecentTokens)
	if recentStart == 0 {
		c.journalFailure(newU32(beforeTokens), newInt(0), newInt(0), started, "nothing_to_compact")
		return CompactionResult{}, ErrNothingToCompact
	}
	retained := history[recentStart:]
	summarizable := history[:recentStart]

	logCompact(c.config.Scope, slog.LevelInfo, "compact_start", []slog.Attr{
		slog.String("context_est", fmt.Sprint(beforeTokens)),
		slog.String("trigger", fmt.Sprint(c.config.threshold())),
		slog.String("keep_from", fmt.Sprint(recentStart)),
	})
	c.config.record(CompactionRecord{
		Event:        CompactionEventStart,
		BeforeTokens: newU32(beforeTokens),
		KeepFrom:     newInt(recentStart),
		Retained:     newInt(len(retained)),
	})

	if tracker := c.config.Tracker; tracker != nil && !tracker.TryConsumeCall() {
		logCompact(c.config.Scope, slog.LevelWarn, "compact_failed", []slog.Attr{slog.String("reason", "budget_exhausted")})
		c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "budget_exhausted")
		return CompactionResult{}, ErrCompactionBudgetExhausted
	}

	transcriptBudget := c.config.availableInput()
	if c.config.Budget.SummaryTokens < transcriptBudget {
		transcriptBudget -= c.config.Budget.SummaryTokens
	} else {
		transcriptBudget = 0
	}
	if transcriptBudget < 256 {
		transcriptBudget = 256
	}
	transcript := clipMiddle(renderTranscript(summarizable), transcriptBudget)
	if strings.TrimSpace(transcript) == "" {
		c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "nothing_to_compact")
		return CompactionResult{}, ErrNothingToCompact
	}

	maxTokens := c.config.Budget.SummaryTokens
	if maxTokens < 256 {
		maxTokens = 256
	}
	temperature := 0.0
	request := llm.Request{
		System:      SummarySystem,
		Messages:    []llm.Message{{Role: llm.RoleUser, Text: transcript}},
		Temperature: &temperature,
	}
	maxTokens64 := uint64(maxTokens)
	request.MaxTokens = new(maxTokens64)

	var permit Permit
	if c.config.Scheduler != nil {
		acquired, err := c.config.Scheduler.AcquireModelPermit(ctx, c.config.Scope.NovelID)
		if err != nil {
			if ctx.Err() != nil {
				c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "cancelled")
				return CompactionResult{}, ErrCompactionCancelled
			}
			return CompactionResult{}, &CompactionError{Code: "model_error", Detail: SafeText(llm.Redact(err.Error(), ""), 240)}
		}
		permit = acquired
		defer permit.Release()
	}

	response, err := c.client.Complete(ctx, request)
	if err != nil {
		if ctx.Err() != nil {
			c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "cancelled")
			return CompactionResult{}, ErrCompactionCancelled
		}
		// 摘要请求失败：按结果未知收缩自适应容量（具体 HTTP 类别已丢失）。
		if c.config.Scheduler != nil {
			c.config.Scheduler.ReportFailure(llm.FailureUnknownOutcome)
		}
		message := SafeText(llm.Redact(err.Error(), ""), 240)
		logCompact(c.config.Scope, slog.LevelWarn, "compact_failed", []slog.Attr{
			slog.String("reason", "model_error"),
			slog.String("error", message),
			slog.String("elapsed_ms", fmt.Sprint(time.Since(started).Milliseconds())),
		})
		c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "model_error")
		return CompactionResult{}, &CompactionError{Code: "model_error", Detail: message}
	}
	if c.config.Scheduler != nil {
		// 摘要请求成功：自适应调度容量按连续成功爬升（ADR 0050）。
		c.config.Scheduler.ReportSuccess()
	}

	summaryLimit := c.config.Budget.SummaryTokens
	if summaryLimit < 64 {
		summaryLimit = 64
	}
	summary := TruncateToTokens(response.Text, summaryLimit)
	if strings.TrimSpace(summary) == "" {
		logCompact(c.config.Scope, slog.LevelWarn, "compact_failed", []slog.Attr{slog.String("reason", "empty_summary")})
		c.journalFailure(newU32(beforeTokens), newInt(recentStart), newInt(len(retained)), started, "empty_summary")
		return CompactionResult{}, &CompactionError{Code: "model_error", Detail: "摘要为空"}
	}

	newHistory := make([]llm.Message, 0, len(retained)+1)
	newHistory = append(newHistory, llm.Message{
		Role: llm.RoleUser,
		Text: "【历史摘要（已压缩，原始记录仍保留在产物中）】\n" + summary,
	})
	newHistory = append(newHistory, retained...)
	afterTokens := projectedTokens(newHistory)
	var usage TokenUsage
	if response.Usage != nil {
		usage = TokenUsageFromLLM(*response.Usage)
	}

	logCompact(c.config.Scope, slog.LevelInfo, "compact_done", []slog.Attr{
		slog.String("before_est", fmt.Sprint(beforeTokens)),
		slog.String("after_est", fmt.Sprint(afterTokens)),
		slog.String("retained", fmt.Sprint(len(retained))),
		slog.String("elapsed_ms", fmt.Sprint(time.Since(started).Milliseconds())),
	})
	c.config.record(CompactionRecord{
		Event:        CompactionEventDone,
		BeforeTokens: newU32(beforeTokens),
		AfterTokens:  newU32(afterTokens),
		KeepFrom:     newInt(recentStart),
		Retained:     newInt(len(retained)),
		ElapsedMS:    uint64(time.Since(started).Milliseconds()),
	})
	return CompactionResult{History: newHistory, Usage: usage}, nil
}

// journalFailure 记录一次压缩失败；不改变错误返回路径。
func (c *Compactor) journalFailure(before *uint32, keepFrom, retained *int, started time.Time, code string) {
	c.config.record(CompactionRecord{
		Event:        CompactionEventFailed,
		BeforeTokens: before,
		KeepFrom:     keepFrom,
		Retained:     retained,
		ElapsedMS:    uint64(time.Since(started).Milliseconds()),
		Code:         code,
	})
}

func newU32(value uint32) *uint32 { return new(value) }
func newInt(value int) *int       { return new(value) }

// logCompact 输出压缩日志（固定键值，不含正文）。
func logCompact(scope JobScope, level slog.Level, event string, fields []slog.Attr) {
	slog.Log(context.Background(), level, LogLine(scope, RoleMain, PhaseTranslate, "", event, fields))
}

// projectedTokens 估算历史投影的 token 数（含工具结果正文）。
func projectedTokens(history []llm.Message) uint32 {
	var total uint32
	for i := range history {
		total = saturatingAdd32(total, EstimateTokens(renderMessage(history[i])))
	}
	return total
}

func saturatingAdd32(a, b uint32) uint32 {
	sum := a + b
	if sum < a {
		return ^uint32(0)
	}
	return sum
}

// recentStart 按「assistant 工具调用 + 对应 tool result」的配对边界，返回保留区起点。
//
// 从尾部向前累积到 recentTokens，只按整组切分；若起点仍是孤立的 tool result，
// 继续向前扩一组，保证配对完整。
func recentStart(history []llm.Message, recentTokens uint32) int {
	if len(history) == 0 {
		return 0
	}
	units := turnUnits(history)
	total := uint32(0)
	chosen := len(units)
	for index := len(units) - 1; index >= 0; index-- {
		start, end := units[index][0], units[index][1]
		cost := uint32(0)
		for i := start; i < end; i++ {
			cost = saturatingAdd32(cost, EstimateTokens(renderMessage(history[i])))
		}
		if total > 0 && saturatingAdd32(total, cost) > recentTokens {
			break
		}
		total = saturatingAdd32(total, cost)
		chosen = index
		if total >= recentTokens {
			break
		}
	}
	start := 0
	if chosen < len(units) {
		start = units[chosen][0]
	}
	// 不把孤立的 tool result 放进保留区开头。
	for start > 0 && start < len(history) && isToolResult(history[start]) {
		next := 0
		for index := len(units) - 1; index >= 0; index-- {
			if units[index][0] < start {
				next = units[index][0]
				break
			}
		}
		start = next
	}
	return start
}

// turnUnits 按「一个 assistant 回合 + 其后的全部 tool result」分组。
func turnUnits(history []llm.Message) [][2]int {
	units := make([][2]int, 0, len(history))
	index := 0
	for index < len(history) {
		start := index
		hasCalls := history[index].Role == llm.RoleAssistant && len(history[index].ToolCalls) > 0
		index++
		if hasCalls {
			for index < len(history) && isToolResult(history[index]) {
				index++
			}
		}
		units = append(units, [2]int{start, index})
	}
	return units
}

// isToolResult 判断消息是否为工具结果（llm 用 RoleTool 承载）。
func isToolResult(message llm.Message) bool {
	return message.Role == llm.RoleTool
}

// renderTranscript 把历史按行渲染为摘要输入。
func renderTranscript(messages []llm.Message) string {
	var builder strings.Builder
	for i := range messages {
		builder.WriteString(renderMessage(messages[i]))
		builder.WriteByte('\n')
	}
	return builder.String()
}

// renderMessage 把单条消息渲染为文本（近似 Rust `render_message`）。
//
// 工具结果必须计入正文长度，否则 token 预算会被低估。
func renderMessage(message llm.Message) string {
	switch message.Role {
	case llm.RoleSystem:
		return "[system] " + message.Text
	case llm.RoleUser:
		return "[user] " + message.Text
	case llm.RoleTool:
		return "[tool_result " + message.Name + "] " + message.Text
	case llm.RoleAssistant:
		parts := make([]string, 0, 1+len(message.ToolCalls))
		if message.Text != "" {
			parts = append(parts, message.Text)
		}
		for _, call := range message.ToolCalls {
			parts = append(parts, "[tool_call "+call.Name+"]")
		}
		return "[assistant] " + strings.Join(parts, "\n")
	default:
		return message.Text
	}
}

// clipMiddle 截断超长输入，保留头尾；头部保留目标与约束，尾部保留最近进度。
func clipMiddle(text string, limit uint32) string {
	if EstimateTokens(text) <= limit {
		return text
	}
	headBudget := limit / 3
	if headBudget < 64 {
		headBudget = 64
	}
	tailBudget := uint32(0)
	if limit > headBudget {
		tailBudget = limit - headBudget
	}
	if tailBudget < 64 {
		tailBudget = 64
	}
	head := TruncateToTokens(text, headBudget)
	runes := []rune(text)
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		tail := string(runes[len(runes)-mid:])
		if EstimateTokens(tail) <= tailBudget {
			low = mid
		} else {
			high = mid - 1
		}
	}
	tail := string(runes[len(runes)-low:])
	return head + "\n…（中间历史省略）…\n" + tail
}

// EmergencyTruncate 截断较早的超大成功工具结果正文，直到总估算降到 targetTokens。
//
// 一轮截完仍不达标时按半深迭代收紧单条上限（最低 64 tokens），保证极小窗口
// 下历史也能压到位。不调用模型、不改变消息结构（工具调用与结果保持配对）；
// 错误结果不截。返回（截断后的历史, 截断条数）。
func (c *Compactor) EmergencyTruncate(history []llm.Message, currentTokens, targetTokens, perResultTokens uint32) ([]llm.Message, int) {
	if currentTokens <= targetTokens || len(history) == 0 {
		return append([]llm.Message(nil), history...), 0
	}
	excess := currentTokens - targetTokens
	per := perResultTokens
	messages := append([]llm.Message(nil), history...)
	totalTruncated := 0
	for {
		next, count := truncatePass(messages, &excess, per)
		totalTruncated += count
		messages = next
		if excess == 0 || count == 0 || per <= 64 {
			return messages, totalTruncated
		}
		per /= 2
	}
}

// truncatePass 单遍截断：从旧到新把超出 perResultTokens 的工具结果正文替换为
// 截断版本；返回（新历史, 修改的消息条数）。excess 按腾出的估算 token 递减。
func truncatePass(history []llm.Message, excess *uint32, perResultTokens uint32) ([]llm.Message, int) {
	messages := make([]llm.Message, 0, len(history))
	truncated := 0
	for index := range history {
		replaced := replaceOversizedResult(history[index], perResultTokens, excess)
		if replaced != nil {
			truncated++
			messages = append(messages, *replaced)
		} else {
			messages = append(messages, history[index])
		}
		if *excess == 0 {
			messages = append(messages, history[index+1:]...)
			break
		}
	}
	return messages, truncated
}

// replaceOversizedResult 把单条消息中超大的工具结果正文替换为截断版本；
// 返回 nil 表示该消息无需修改。excess 按腾出的估算 token 递减。
func replaceOversizedResult(message llm.Message, perResultTokens uint32, excess *uint32) *llm.Message {
	if message.Role != llm.RoleTool || message.ToolError || *excess == 0 {
		return nil
	}
	textTokens := EstimateTokens(message.Text)
	if textTokens <= perResultTokens {
		return nil
	}
	clipped := clipMiddle(message.Text, perResultTokens) + "\n[已截断：正文过长，中段省略；如需完整内容请重新读取]"
	saved := uint32(0)
	if textTokens > perResultTokens+48 {
		saved = textTokens - (perResultTokens + 48)
	}
	if saved > *excess {
		*excess = 0
	} else {
		*excess -= saved
	}
	replaced := message
	replaced.Text = clipped
	replaced.ToolError = false
	return &replaced
}

// 编译期接口断言：Compactor 必须始终实现 ContextCompactor。
var _ ContextCompactor = (*Compactor)(nil)
