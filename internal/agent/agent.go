// Package agent 是通用 Agent 内核：运行层、预算、有限恢复与共享词汇。
//
// 这一层不依赖 Pixiv、阅读页或翻译术语；翻译服务负责注入业务资源、工具与
// 存储拥有者（对应 Rust `src-tauri/src/agent/mod.rs`）。
//
// 本文件只放公共类型与能力接口：事件出口、模型请求调度、上下文压缩与检查点
// 存储都由基础设施单元在 events.go / scheduler.go / compaction.go / storage.go
// 中实现；运行层（runtime.go）只通过接口调用。
package agent

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"strings"
	"sync"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/llm"
)

// JobID 是任务标识：`<yyyymmddHHMMSS>-<6hex>`。
type JobID = string

// ChunkID 是分块标识：`c0001`。
type ChunkID = string

// SegmentID 是片段标识：`p003-l012-s0`。
type SegmentID = string

// ConstraintVersion 是冻结约束版本：冻结一次 +1。
type ConstraintVersion = uint64

// JobState 是任务状态。阶段与状态分离；等待确认／暂停／需要处理都可以在
// 检查后恢复。字符串值与 Rust serde 输出一致，已有检查点可直接续跑。
type JobState string

const (
	JobStateQueued               JobState = "queued"
	JobStateRunning              JobState = "running"
	JobStateAwaitingConfirmation JobState = "awaiting_confirmation"
	JobStatePausing              JobState = "pausing"
	JobStatePaused               JobState = "paused"
	JobStateNeedsAttention       JobState = "needs_attention"
	JobStateCancelling           JobState = "cancelling"
	JobStateCancelled            JobState = "cancelled"
	JobStateInterrupted          JobState = "interrupted"
	JobStateCompleted            JobState = "completed"
	// JobStateDeleted 是删除标记；此后任何写入都必须拒绝，避免迟到回调复活目录。
	JobStateDeleted JobState = "deleted"
)

// IsTerminal 判断终态：不会再继续执行，也不会再写产物。
func (s JobState) IsTerminal() bool {
	switch s {
	case JobStateCancelled, JobStateInterrupted, JobStateCompleted, JobStateDeleted:
		return true
	default:
		return false
	}
}

// AcceptsWrites 判断是否允许新写入。只有 Deleted 明确拒绝；删除中的目录由
// `.deleting` 标记拦截。
func (s JobState) AcceptsWrites() bool { return s != JobStateDeleted }

// String 返回落盘 / IPC 使用的状态字符串。
func (s JobState) String() string { return string(s) }

// ToContract 转换为跨 IPC 的契约类型。
func (s JobState) ToContract() contract.JobState { return contract.JobState(s) }

// Phase 是任务阶段。
type Phase string

const (
	PhasePrepareSource      Phase = "prepare_source"
	PhasePrepareConstraints Phase = "prepare_constraints"
	PhaseTranslate          Phase = "translate"
	PhaseReview             Phase = "review"
	PhaseRepair             Phase = "repair"
	PhaseGlobalReview       Phase = "global_review"
	PhasePublish            Phase = "publish"
)

// AllPhases 是阶段全集，按业务顺序排列。
var AllPhases = [...]Phase{
	PhasePrepareSource,
	PhasePrepareConstraints,
	PhaseTranslate,
	PhaseReview,
	PhaseRepair,
	PhaseGlobalReview,
	PhasePublish,
}

// String 返回落盘 / IPC 使用的阶段字符串。
func (p Phase) String() string { return string(p) }

// ToContract 转换为跨 IPC 的契约类型。
func (p Phase) ToContract() contract.Phase { return contract.Phase(p) }

// Role 是 Agent 角色。子 Agent 默认一层：只有 Main 可以派发，
// Translator / Reviewer / Scanner 不再派生。零值为 Main。
type Role string

const (
	RoleMain       Role = "main"
	RoleTranslator Role = "translator"
	RoleReviewer   Role = "reviewer"
	RoleScanner    Role = "scanner"
)

// String 返回落盘 / IPC 使用的角色字符串。
func (r Role) String() string { return string(r) }

// ToContract 转换为跨 IPC 的契约类型。
func (r Role) ToContract() contract.Role { return contract.Role(r) }

// DefaultPhase 返回角色对应的默认阶段（仅用于日志与预览事件，不改变业务阶段机）。
func (r Role) DefaultPhase() Phase {
	switch r {
	case RoleReviewer:
		return PhaseReview
	case RoleScanner:
		return PhasePrepareConstraints
	default:
		return PhaseTranslate
	}
}

// JobCounts 是任务计数快照。
type JobCounts struct {
	Pages       uint32 `json:"pages"`
	Chunks      uint32 `json:"chunks"`
	Translated  uint32 `json:"translated"`
	Reviewed    uint32 `json:"reviewed"`
	NeedsRepair uint32 `json:"needs_repair"`
	Terms       uint32 `json:"terms"`
	// Skipped 是用户显式跳过的块数（如内容政策被拒）：不计入翻译 / 审查目标。
	Skipped uint32 `json:"skipped"`
}

// IsZero 判断是否完全没有计数（事件合并时据此保留上一份已知计数）。
func (c JobCounts) IsZero() bool { return c == JobCounts{} }

// ToContract 转换为跨 IPC 的契约类型。
func (c JobCounts) ToContract() contract.JobCounts {
	return contract.JobCounts{
		Pages:       c.Pages,
		Chunks:      c.Chunks,
		Translated:  c.Translated,
		Reviewed:    c.Reviewed,
		NeedsRepair: c.NeedsRepair,
		Terms:       c.Terms,
		Skipped:     c.Skipped,
	}
}

// TokenUsage 是 token 用量累计。
type TokenUsage struct {
	Input  uint64 `json:"input"`
	Output uint64 `json:"output"`
	Total  uint64 `json:"total"`
}

// TokenUsageFromLLM 从模型传输层的用量映射；缺失的计数按 0 计，
// 不用估算值冒充真实用量。
func TokenUsageFromLLM(usage llm.Usage) TokenUsage {
	return TokenUsage{Input: usage.Input, Output: usage.Output, Total: usage.Total}
}

// Add 跨调用累计用量（饱和相加，不溢出）。
func (u *TokenUsage) Add(other TokenUsage) {
	u.Input = addSaturating(u.Input, other.Input)
	u.Output = addSaturating(u.Output, other.Output)
	u.Total = addSaturating(u.Total, other.Total)
}

func addSaturating(a, b uint64) uint64 {
	sum := a + b
	if sum < a {
		return ^uint64(0)
	}
	return sum
}

// ToContract 转换为跨 IPC 的契约类型。
func (u TokenUsage) ToContract() contract.TokenUsage {
	return contract.TokenUsage{Input: u.Input, Output: u.Output, Total: u.Total}
}

// AttemptBudget 是累计模型尝试预算。恢复、重试、返工都不清零。
type AttemptBudget struct {
	ModelCalls  uint32 `json:"model_calls"`
	Limit       uint32 `json:"limit"`
	ManualExtra uint32 `json:"manual_extra"`
	Exits       uint32 `json:"exits"`
}

// SafeError 是安全错误摘要：只保留可展示的类别、消息与步骤，不含凭据或正文。
type SafeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Step    string `json:"step"`
}

// CurrentWork 是当前工作位置（进度事件用）；page / chunk_id 缺省不出现。
type CurrentWork struct {
	Page    *uint32 `json:"page,omitempty"`
	ChunkID *string `json:"chunk_id,omitempty"`
	Role    Role    `json:"role"`
}

// ToContract 转换为跨 IPC 的契约类型。
func (c CurrentWork) ToContract() contract.CurrentWork {
	return contract.CurrentWork{
		Page:    c.Page,
		ChunkID: c.ChunkID,
		Role:    c.Role.ToContract(),
	}
}

// Preview 是生成内容预览（仅用于界面实时展示，不落盘、不写日志正文）。
//
// Owner 标明这段内容由哪个角色、哪一块流式产出：主会话与并发子任务共用同一个
// Job 预览槽位，界面据此决定展示对象（ADR 0037）。
type Preview struct {
	Summary   string       `json:"summary"`
	Reasoning string       `json:"reasoning"`
	Owner     *CurrentWork `json:"owner,omitempty"`
}

// IsEmpty 判断正文与思考都为空（空预览是「该角色本轮生成结束」的占位信号）。
func (p Preview) IsEmpty() bool { return p.Summary == "" && p.Reasoning == "" }

// LenBytes 返回预览字节数，用于事件节流判断。
func (p Preview) LenBytes() int { return len(p.Summary) + len(p.Reasoning) }

// ClearedText 清空文本但保留归属（用于「该角色本轮生成结束」的占位信号）。
func (p Preview) ClearedText() Preview {
	return Preview{Owner: p.Owner}
}

// ToContract 转换为跨 IPC 的契约类型。
func (p Preview) ToContract() contract.Preview {
	var owner *contract.CurrentWork
	if p.Owner != nil {
		converted := p.Owner.ToContract()
		owner = &converted
	}
	return contract.Preview{Summary: p.Summary, Reasoning: p.Reasoning, Owner: owner}
}

// JobScope 是一个 Job 的稳定身份。Generation 是创建 / 恢复时观察到的缓存世代。
//
// 存储、事件与日志都以它为准；运行层只用 NovelID 取调度许可、用 JobID 记日志。
type JobScope struct {
	NovelID    int64  `json:"novel_id"`
	JobID      JobID  `json:"job_id"`
	Generation uint64 `json:"generation"`
}

// ----- 取消令牌 -----

// CancelToken 是可中断的取消令牌。零值等价于永不取消；Child 与父共享同一
// 状态，父取消会传播到所有子令牌。语义与 tokio_util CancellationToken 对齐。
type CancelToken struct {
	state *cancelState
}

type cancelState struct {
	once sync.Once
	done chan struct{}
}

// NewCancelToken 创建一个未取消的令牌。
func NewCancelToken() CancelToken {
	return CancelToken{state: &cancelState{done: make(chan struct{})}}
}

// Cancel 取消令牌；幂等，零值令牌调用无效（没有可取消的状态）。
func (t CancelToken) Cancel() {
	if t.state == nil {
		return
	}
	t.state.once.Do(func() { close(t.state.done) })
}

// IsCancelled 判断是否已取消；零值返回 false。
func (t CancelToken) IsCancelled() bool {
	if t.state == nil {
		return false
	}
	select {
	case <-t.state.done:
		return true
	default:
		return false
	}
}

// Done 返回在取消时关闭的通道；零值返回 nil（在 select 中永久阻塞）。
func (t CancelToken) Done() <-chan struct{} {
	if t.state == nil {
		return nil
	}
	return t.state.done
}

// Child 派生一个共享同一取消源的令牌：父取消传播到子。
func (t CancelToken) Child() CancelToken { return t }

// Bind 把令牌与上游 context 合成为运行用 context：父 ctx 取消或令牌取消都会
// 结束它。调用方必须在运行结束时调用返回的 cancel，以释放监听 goroutine。
func (t CancelToken) Bind(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	if t.state == nil {
		return ctx, cancel
	}
	go func() {
		select {
		case <-t.state.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// ----- 能力接口 -----

// Permit 是一次模型请求的并发许可。Release 幂等且必须调用（通常 defer）。
type Permit interface {
	Release()
}

// ModelScheduler 是模型请求的三级并发闸门（全局 / 单小说 / 活跃小说，ADR 0050）。
//
// scheduler.go 的实现必须保证：等待许可可被 ctx 取消；成功按 AIMD 爬升容量；
// 只有限流、超时、断流等速率相关失败收缩容量，鉴权 / 余额 / 内容拒绝不收缩。
type ModelScheduler interface {
	// AcquireModelPermit 取一次模型请求许可；阻塞直到有许可或 ctx 取消。
	AcquireModelPermit(ctx context.Context, novelID int64) (Permit, error)
	// ReportSuccess 记录一次模型请求成功完成。
	ReportSuccess()
	// ReportFailure 记录一次失败（实现按分类决定是否收缩容量）。
	ReportFailure(class llm.FailureClass)
}

// CompactionResult 是一次压缩的产物：新的历史投影与摘要调用用量。
type CompactionResult struct {
	// History 是 `[摘要消息] + 最近历史` 的投影，不含当轮 prompt。
	History []llm.Message
	// Usage 是摘要请求的用量，计入任务总用量。
	Usage TokenUsage
}

// 压缩错误哨兵：运行层据此区分停止原因（取消 / 预算耗尽 / 无历史可压），
// 其余错误一律按压缩失败停止。
var (
	// ErrCompactionCancelled 表示摘要请求被取消。
	ErrCompactionCancelled = errorString("压缩已取消")
	// ErrCompactionBudgetExhausted 表示任务预算已耗尽，无法发起摘要请求。
	ErrCompactionBudgetExhausted = errorString("任务预算耗尽，无法发起摘要请求")
	// ErrNothingToCompact 表示没有可切分的旧历史。
	ErrNothingToCompact = errorString("没有可压缩的历史")
)

// errorString 是零依赖的静态错误（避免为此引入额外包级类型）。
type errorString string

func (e errorString) Error() string { return string(e) }

// ContextCompactor 是上下文压缩能力（compaction.go 实现）。
//
// 压缩只在完整工具批次之间执行；实现负责摘要请求的模型访问、调度许可、预算
// 计数与用量回报。原始历史不被覆盖：成功只返回新的投影，失败保留原记录。
type ContextCompactor interface {
	// ShouldCompact 按投影输入估算判断是否触发自动压缩。
	ShouldCompact(projectedTokens uint32) bool
	// Compact 生成压缩后的历史投影；取消返回 ErrCompactionCancelled，
	// 预算不足返回 ErrCompactionBudgetExhausted，没有可压缩历史返回
	// ErrNothingToCompact。
	Compact(ctx context.Context, history []llm.Message) (CompactionResult, error)
	// EmergencyTruncate 截断较早的超大成功工具结果正文，直到总估算降到
	// targetTokens；返回截断后的历史与截断条数。
	EmergencyTruncate(history []llm.Message, currentTokens, targetTokens, perResultTokens uint32) ([]llm.Message, int)
}

// CheckpointStore 是 Job 产物与检查点的持久化能力（storage.go 的 JobStore 实现）。
//
// 全量原文、译文、术语与审查记录始终从 Job 产物读取，不依赖有损摘要还原。
type CheckpointStore interface {
	// Read 读取相对路径产物；不存在返回 (nil, nil)。
	Read(rel string) ([]byte, error)
	// WriteAtomic 原子写入相对路径产物（临时文件 + rename）。
	WriteAtomic(rel string, data []byte) error
	// Exists 判断产物是否存在。
	Exists(rel string) bool
	// TouchCheckpoint 记录一次阶段检查点。
	TouchCheckpoint(phase Phase) error
	// Root 返回 Job 目录。
	Root() string
}

// EventSink 是 Agent 运行的事件与诊断出口（events.go 的 JobEmitter 实现）。
//
// 实现必须非阻塞；seq、节流、合并、系统通知与日志落盘由实现负责。运行层只
// 构造事件内容，Job 元数据（job_id / novel_id / seq / elapsed_ms）与计数合并
// 由实现补齐。
type EventSink interface {
	// Emit 提交一条运行事件。
	Emit(event contract.JobEvent)
	// Log 记录一行结构化运行诊断；fields 只允许计数、耗时与原因码，
	// 不得包含原文、译文、提示词或凭据。
	Log(level slog.Level, scope JobScope, role Role, phase Phase, chunk string, event string, fields []slog.Attr)
}

// ----- 工具 -----

// Tool 是暴露给模型的一个工具：名称、描述、JSON Schema 与执行函数。
//
// Run 接收模型给出的原始 JSON 参数文本；失败返回 *ToolError 时其 JSON 载荷
// 会原样交给模型并标记为错误结果（Anthropic is_error），便于模型自我纠正。
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Run         func(ctx context.Context, args string) (string, error)
}

// Definition 转换成本次请求的工具定义。
func (t Tool) Definition() llm.Tool {
	return llm.Tool{Name: t.Name, Description: t.Description, Parameters: t.Parameters}
}

// ToolError 是工具的结构化失败：错误码、消息与可选附加字段（只允许安全摘要）。
//
// 载荷形如 `{"error":{"code":..,"message":..}}`；Data 的键会合并到同一 JSON
// 顶层（如候选块 ID），不得包含正文或凭据。
type ToolError struct {
	Code    string
	Message string
	Data    map[string]any
}

// NewToolError 构造一个结构化工具错误。
func NewToolError(code, message string) *ToolError {
	return &ToolError{Code: code, Message: message}
}

// Error 实现 error；只返回消息（不含数据字段）。
func (e *ToolError) Error() string { return e.Message }

// Payload 返回交给模型的 JSON 载荷。
func (e *ToolError) Payload() string {
	payload := map[string]any{
		"error": map[string]any{"code": e.Code, "message": e.Message},
	}
	for key, value := range e.Data {
		if key == "error" {
			continue
		}
		payload[key] = value
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return `{"error":{"code":"tool_error","message":"工具错误载荷无法序列化"}}`
	}
	return string(encoded)
}

// ToolResultEstimator 预估一次工具调用回传的 token 数；0 表示小结果或不参与
// 单轮预算。运行层据此限制单轮工具结果的累计输入（ADR 0036）。
type ToolResultEstimator interface {
	Estimate(tool, args string) uint32
}

// truncateSafeText 压平控制字符并限长；不得传入原文、译文、提示词或凭据。
func truncateSafeText(value string, limit int) string {
	flattened := strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return ' '
		}
		return c
	}, value)
	runes := []rune(flattened)
	if len(runes) <= limit {
		return flattened
	}
	return string(runes[:limit]) + "…"
}
