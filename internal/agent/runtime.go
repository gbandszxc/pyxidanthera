// 单次 Agent 运行：协议无关工具循环 + 取消 + 预算 + 压缩 + 有限纠正
// （对应 Rust agent/runtime.rs）。
//
// 运行层与业务无关：工具由调用方注入，子 Agent 只能通过调用方提供的
// `dispatch_*` 工具启动（runtime 不内置派生能力）。
//
// 事件：预览节流由 EventSink 实现负责；本模块只按「首条、≥120ms、终态」
// 产生预览事件，避免逐 token 刷屏。
package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/llm"
)

// 预览事件的最小间隔（事件层还有 150ms 的合并窗口）。
const previewEmitInterval = 120 * time.Millisecond

// 预览文本只保留最近 240 字符（界面再取尾部 60 字符展示）。
// 逐轮累积会让同一槽位同时容纳多轮内容，尾窗保证滚动的始终是最新生成。
const previewTailChars = 240

// 单轮工具结果预算地板：防止极小窗口把预算压到 0 后模型完全读不到任何块。
const minTurnToolTokens uint32 = 1_024

// 紧急截断后单个工具结果保留的 token 上限。
const truncatedResultTokens uint32 = 512

func runtimeHistoryReserve(budget BudgetConfig) uint32 {
	recent := budget.RecentTokens
	if recent > 8_192 {
		recent = 8_192
	}
	return addSaturatingU32(recent, budget.SummaryTokens)
}

// TurnToolBudget 计算单轮工具结果的累计 token 预算：可用输入扣掉固定开销与
// 历史保留，保证「预算内的结果 + 固定开销 + 压缩到保留区内的历史」装得下可用输入。
func TurnToolBudget(budget BudgetConfig, overheadTokens uint32) uint32 {
	available := AvailableInput(budget.ContextWindow, budget.OutputLimit)
	available = subtractSaturating(available, overheadTokens)
	available = subtractSaturating(available, runtimeHistoryReserve(budget))
	if available < minTurnToolTokens {
		return minTurnToolTokens
	}
	return available
}

func subtractSaturating(value, delta uint32) uint32 {
	if delta >= value {
		return 0
	}
	return value - delta
}

// RunLimits 是单次运行限制。
type RunLimits struct {
	// MaxTurns 是模型请求轮次上限（一轮 = 一次模型调用，不含传输层重试）。
	MaxTurns uint32
	// MaxNoProgress 是连续无进展轮次上限。
	MaxNoProgress uint32
	// MaxToolCorrections 是工具参数 / 结构纠正次数上限。
	MaxToolCorrections uint32
}

// DefaultRunLimits 返回推荐默认值（24 / 8 / 2）。
func DefaultRunLimits() RunLimits {
	return RunLimits{MaxTurns: 24, MaxNoProgress: 8, MaxToolCorrections: 2}
}

// RunStatus 是运行终态（仅 Completed 会带回 RunOutcome；其余以 *RunError 返回）。
type RunStatus string

const (
	RunStatusCompleted        RunStatus = "completed"
	RunStatusCancelled        RunStatus = "cancelled"
	RunStatusBudgetExceeded   RunStatus = "budget_exceeded"
	RunStatusNoProgress       RunStatus = "no_progress"
	RunStatusMaxTurns         RunStatus = "max_turns"
	RunStatusCompactionFailed RunStatus = "compaction_failed"
	RunStatusInputTooLarge    RunStatus = "input_too_large"
	RunStatusFailed           RunStatus = "failed"
)

// RunErrorKind 标识运行错误的种类。
type RunErrorKind string

const (
	RunErrorKindCancelled        RunErrorKind = "cancelled"
	RunErrorKindBudgetExceeded   RunErrorKind = "budget_exceeded"
	RunErrorKindNoProgress       RunErrorKind = "no_progress"
	RunErrorKindCompactionFailed RunErrorKind = "compaction_failed"
	RunErrorKindInputTooLarge    RunErrorKind = "input_too_large"
	RunErrorKindInvalidToolArgs  RunErrorKind = "invalid_tool_args"
	RunErrorKindMaxTurns         RunErrorKind = "max_turns"
	RunErrorKindProvider         RunErrorKind = "provider"
	RunErrorKindRefused          RunErrorKind = "refused"
	RunErrorKindInternal         RunErrorKind = "internal"
)

// RunError 是运行错误。Cancelled 与业务失败分开，调用方据此决定 Job 状态。
type RunError struct {
	// Kind 区分错误种类。
	Kind RunErrorKind
	// Class 是模型请求失败分类（Kind == RunErrorKindProvider 时有意义）。
	Class llm.FailureClass
	// ProviderCode 是服务返回的机器码（可能为空）。
	ProviderCode string
	// Message 是安全消息（已脱敏 / 截断），不含凭据或正文。
	Message string
	// Reason 是内容拒绝的原因码（Kind == RunErrorKindRefused）。
	Reason string
	// Limit 是轮次上限（Kind == RunErrorKindMaxTurns）。
	Limit uint32
}

// Error 实现 error；文案与 Rust 逐字一致。
func (e *RunError) Error() string {
	switch e.Kind {
	case RunErrorKindCancelled:
		return "运行已取消"
	case RunErrorKindBudgetExceeded:
		return "模型调用预算耗尽"
	case RunErrorKindNoProgress:
		return "连续无进展，停止运行"
	case RunErrorKindCompactionFailed:
		return "上下文压缩失败: " + e.Message
	case RunErrorKindInputTooLarge:
		return "输入超出上下文窗口"
	case RunErrorKindInvalidToolArgs:
		return "工具参数纠正次数用尽"
	case RunErrorKindMaxTurns:
		return fmt.Sprintf("达到模型轮次上限 %d", e.Limit)
	case RunErrorKindProvider:
		return "模型请求失败（" + string(e.Class) + "）：" + e.Message
	case RunErrorKindRefused:
		return "模型按内容政策拒绝处理该块（" + e.Reason + "）：" + e.Message
	default:
		return "运行内部错误: " + e.Message
	}
}

// Code 返回安全错误码（写事件 / 日志用）。
func (e *RunError) Code() string {
	switch e.Kind {
	case RunErrorKindCancelled:
		return "cancelled"
	case RunErrorKindBudgetExceeded:
		return "budget_exhausted"
	case RunErrorKindNoProgress:
		return "no_progress"
	case RunErrorKindCompactionFailed:
		return "compaction_failed"
	case RunErrorKindInputTooLarge:
		return "input_too_large"
	case RunErrorKindInvalidToolArgs:
		return "invalid_tool_args"
	case RunErrorKindMaxTurns:
		return "max_turns"
	case RunErrorKindProvider:
		return string(e.Class)
	case RunErrorKindRefused:
		return "content_refused"
	default:
		return "internal"
	}
}

// Status 返回对应的运行终态。
func (e *RunError) Status() RunStatus {
	switch e.Kind {
	case RunErrorKindCancelled:
		return RunStatusCancelled
	case RunErrorKindBudgetExceeded:
		return RunStatusBudgetExceeded
	case RunErrorKindNoProgress:
		return RunStatusNoProgress
	case RunErrorKindCompactionFailed:
		return RunStatusCompactionFailed
	case RunErrorKindInputTooLarge:
		return RunStatusInputTooLarge
	case RunErrorKindMaxTurns:
		return RunStatusMaxTurns
	default:
		return RunStatusFailed
	}
}

// Refusal 返回内容拒绝的原因码与脱敏说明；其余错误 ok 为 false。
func (e *RunError) Refusal() (reason, message string, ok bool) {
	if e.Kind != RunErrorKindRefused {
		return "", "", false
	}
	return e.Reason, e.Message, true
}

func newRunError(kind RunErrorKind) *RunError { return &RunError{Kind: kind} }

func newProviderRunError(class llm.FailureClass, code, message string) *RunError {
	return &RunError{Kind: RunErrorKindProvider, Class: class, ProviderCode: code, Message: message}
}

// RunOutcome 是单次运行结果。
type RunOutcome struct {
	// Text 是最终回答文本（可能为空，但不能作为“已完成”的业务判据）。
	Text string
	// Usage 是本次运行累计用量（含压缩摘要）。
	Usage TokenUsage
	// ToolCalls 是本轮运行解析到的工具调用数。
	ToolCalls uint32
	// Status 恒为 Completed。
	Status RunStatus
	// History 是本次运行结束时的对话投影（压缩后历史 + 末轮 prompt + 最终回答），
	// 供调用方续跑时注入；失败时不产出 RunOutcome。
	History []llm.Message
}

// RunRequest 是运行请求。业务资源与工具由调用方装配；System 必须包含角色定义、
// 工具契约与数据边界。
type RunRequest struct {
	// Role 是 Agent 角色；零值为 Main。
	Role Role
	// System 是系统提示词（角色定义、工具契约与数据边界）。
	System string
	// Prompt 是本轮用户提示。
	Prompt string
	// Client 是模型传输客户端（协议、端点、凭据、超时、看门狗已装配）。
	Client *llm.Client
	// Model 是请求体模型 ID；空串使用客户端默认模型。
	Model string
	// Tools 是暴露给模型的工具集合。
	Tools []Tool
	// Limits 是单次运行限制；零值使用 DefaultRunLimits。
	Limits RunLimits
	// Sink 是事件出口（非空）；Job 元数据与节流由实现负责。
	Sink EventSink
	// Scope 是 Job 身份（调度与日志用）。
	Scope JobScope
	// Budget 是任务级调用预算；nil 表示本次运行不额外计数（生产应始终传入）。
	Budget *BudgetTracker
	// BudgetConfig 是上下文预算与压缩参数；零值使用 DefaultBudgetConfig。
	BudgetConfig BudgetConfig
	// Compaction 是上下文压缩能力；nil 表示不做自动压缩与紧急截断。
	Compaction ContextCompactor
	// Scheduler 是模型请求调度器；nil 表示不限并发。
	Scheduler ModelScheduler
	// Phase 是事件与日志使用的阶段；空串按 Role.DefaultPhase()。
	Phase Phase
	// Current 是预览归属（角色 / 页 / 块）；主会话为空，子任务标记具体块。
	Current *CurrentWork
	// Cancel 是取消令牌；零值表示不额外取消（仍受 ctx 约束）。
	Cancel CancelToken
	// MaxTokens 是本次运行的输出上限；nil 取 BudgetConfig.OutputLimit。
	MaxTokens *uint64
	// AdditionalParams 是调用方按协议归一化后的请求扩展字段。
	AdditionalParams map[string]any
	// Reasoning 是思考配置（可选；AdditionalParams 中的同名字段优先）。
	Reasoning *llm.Reasoning
	// Store 只对 Chat / Responses 生效；nil 表示不下发该字段。
	Store *bool
	// ReasoningField 只对 Chat 生效（思考文本回放字段名）。
	ReasoningField string
	// History 是续跑时注入的先前历史（含回放项）；首跑为空。
	History []llm.Message
	// ResultEstimator 是工具结果大小预估器；传入后启用单轮工具结果预算。
	ResultEstimator ToolResultEstimator
}

// runState 是单次运行的内部状态。运行在单个 goroutine 内推进，不需要锁。
type runState struct {
	scope           JobScope
	role            Role
	phase           Phase
	sink            EventSink
	limits          RunLimits
	budget          *BudgetTracker
	budgetConfig    BudgetConfig
	compactor       ContextCompactor
	scheduler       ModelScheduler
	resultEstimator ToolResultEstimator
	client          *llm.Client
	model           string
	tools           []Tool
	toolsByName     map[string]Tool
	overheadTokens  uint32
	cancel          CancelToken
	started         time.Time

	usage              TokenUsage
	toolCalls          uint32
	toolDispatches     uint32
	lastTurnDispatches uint32
	modelCalls         uint32
	stall              uint32
	corrections        uint32
	turnResultTokens   uint32

	preview         Preview
	lastPreviewEmit time.Time
	current         *CurrentWork
	compactionCache *compactionCache
	lastHistory     []llm.Message
	lastPrompt      []llm.Message
	hasLastContext  bool
}

type compactionCache struct {
	compacted   []llm.Message
	originalLen int
}

func (s *runState) emit(state JobState, preview Preview, message, errorCode string) {
	preview.Owner = s.current
	event := contract.JobEvent{
		State:   state.ToContract(),
		Phase:   s.phase.ToContract(),
		Usage:   s.usage.ToContract(),
		Preview: preview.ToContract(),
		Message: message,
	}
	if errorCode != "" {
		code := errorCode
		event.ErrorCode = &code
	}
	if s.current != nil {
		current := s.current.ToContract()
		event.Current = &current
	}
	s.sink.Emit(event)
}

func (s *runState) logEvent(level slog.Level, event string, fields ...slog.Attr) {
	s.sink.Log(level, s.scope, s.role, s.phase, "", event, fields)
}

func logStringAttr(key, value string) slog.Attr { return slog.String(key, value) }

func logIntAttr(key string, value int) slog.Attr { return slog.Int(key, value) }

func logUintAttr(key string, value uint32) slog.Attr {
	return slog.String(key, fmt.Sprintf("%d", value))
}

func (s *runState) maybeEmitPreview(force bool) {
	now := time.Now()
	if !s.lastPreviewEmit.IsZero() && !force && now.Sub(s.lastPreviewEmit) < previewEmitInterval {
		return
	}
	s.lastPreviewEmit = now
	s.emit(JobStateRunning, s.preview, "preview", "")
}

func (s *runState) appendPreview(text string, reasoning bool) {
	if reasoning {
		s.preview.Reasoning = previewTail(s.preview.Reasoning, text)
	} else {
		s.preview.Summary = previewTail(s.preview.Summary, text)
	}
	s.preview.Owner = s.current
}

// previewTail 追加文本并只保留最近 previewTailChars 个字符。
func previewTail(target, text string) string {
	combined := target + text
	runes := []rune(combined)
	if len(runes) <= previewTailChars {
		return combined
	}
	return string(runes[len(runes)-previewTailChars:])
}

// resetPreview 清空预览并（可选）立刻发一条空占位事件。
//
// 空的预览事件是「该角色这一轮生成结束」的标记：事件合并器据此把界面让给
// 其他仍在流式输出的角色，而不是让最后一句文本一直占着槽位。
func (s *runState) resetPreview(notify bool) {
	s.preview = Preview{}
	if notify {
		s.maybeEmitPreview(true)
	}
}

// projection 返回当前上下文投影（压缩缓存 + 压缩后新增的消息）。
func (s *runState) projection(history []llm.Message) []llm.Message {
	if s.compactionCache != nil && len(history) >= s.compactionCache.originalLen {
		result := make([]llm.Message, 0, len(s.compactionCache.compacted)+len(history)-s.compactionCache.originalLen)
		result = append(result, s.compactionCache.compacted...)
		result = append(result, history[s.compactionCache.originalLen:]...)
		return result
	}
	return history
}

func (s *runState) storeProjection(compacted []llm.Message, originalLen int) {
	s.compactionCache = &compactionCache{compacted: compacted, originalLen: originalLen}
}

func (s *runState) reportSchedulerFailure(class llm.FailureClass) {
	if s.scheduler != nil {
		s.scheduler.ReportFailure(class)
	}
}

// Run 执行一次 Agent 运行。
func Run(ctx context.Context, req RunRequest) (RunOutcome, error) {
	if req.Client == nil {
		return RunOutcome{}, &RunError{Kind: RunErrorKindInternal, Message: "缺少模型客户端"}
	}
	if req.Sink == nil {
		return RunOutcome{}, &RunError{Kind: RunErrorKindInternal, Message: "缺少事件出口"}
	}
	if req.Limits == (RunLimits{}) {
		req.Limits = DefaultRunLimits()
	}
	if req.BudgetConfig == (BudgetConfig{}) {
		req.BudgetConfig = DefaultBudgetConfig()
	}
	phase := req.Phase
	if phase == "" {
		phase = req.Role.DefaultPhase()
	}
	maxTurns := req.Limits.MaxTurns
	if maxTurns < 1 {
		maxTurns = 1
	}
	maxNoProgress := req.Limits.MaxNoProgress
	if maxNoProgress < 1 {
		maxNoProgress = 1
	}

	toolsByName := make(map[string]Tool, len(req.Tools))
	for _, tool := range req.Tools {
		toolsByName[tool.Name] = tool
	}
	overhead := EstimateTokens(req.System)
	for _, tool := range req.Tools {
		overhead = addSaturatingU32(overhead, estimateToolDefinitionTokens(tool))
	}

	state := &runState{
		scope:           req.Scope,
		role:            req.Role,
		phase:           phase,
		sink:            req.Sink,
		limits:          req.Limits,
		budget:          req.Budget,
		budgetConfig:    req.BudgetConfig,
		compactor:       req.Compaction,
		scheduler:       req.Scheduler,
		resultEstimator: req.ResultEstimator,
		client:          req.Client,
		model:           req.Model,
		tools:           req.Tools,
		toolsByName:     toolsByName,
		overheadTokens:  overhead,
		cancel:          req.Cancel,
		started:         time.Now(),
		current:         req.Current,
	}

	runCtx, cancelRun := req.Cancel.Bind(ctx)
	defer cancelRun()

	state.logEvent(slog.LevelInfo, "run_start",
		logIntAttr("max_turns", int(maxTurns)),
		logIntAttr("tools", len(req.Tools)))
	state.emit(JobStateRunning, Preview{}, "run_start", "")

	history := make([]llm.Message, len(req.History))
	copy(history, req.History)
	prompt := []llm.Message{{Role: llm.RoleUser, Text: req.Prompt}}
	var finalAssistant llm.Message
	turn := uint32(0)

	for {
		turn++
		if runCtx.Err() != nil || state.cancel.IsCancelled() {
			return finishRunError(state, newRunError(RunErrorKindCancelled))
		}
		if turn > maxTurns {
			return finishRunError(state, &RunError{Kind: RunErrorKindMaxTurns, Limit: maxTurns})
		}

		// 新一轮模型调用：预览只反映本轮生成；清空上一轮工具结果预算；
		// 记录上下文快照（成功后据此组装带回历史）。
		state.resetPreview(true)
		state.turnResultTokens = 0
		state.lastHistory = history
		state.lastPrompt = prompt
		state.hasLastContext = true

		// 无进展检测：上一次模型调用之后没有任何新的工具派发。
		state.modelCalls++
		if state.modelCalls > 1 {
			previous := state.lastTurnDispatches
			state.lastTurnDispatches = state.toolDispatches
			if state.toolDispatches == previous {
				state.stall++
				if state.stall >= maxNoProgress {
					return finishRunError(state, newRunError(RunErrorKindNoProgress))
				}
			} else {
				state.stall = 0
			}
		}

		if state.budget != nil && !state.budget.TryConsumeCall() {
			state.logEvent(slog.LevelWarn, "budget_exhausted",
				logUintAttr("turn", turn))
			return finishRunError(state, newRunError(RunErrorKindBudgetExceeded))
		}

		projection := state.projection(history)
		inputEst := projectedInputTokens(projection, prompt)
		inputEst = addSaturatingU32(inputEst, state.overheadTokens)

		if state.compactor != nil && state.compactor.ShouldCompact(inputEst) {
			result, err := state.compactor.Compact(runCtx, projection)
			switch {
			case err == nil:
				state.usage.Add(result.Usage)
				state.storeProjection(result.History, len(history))
				projection = state.projection(history)
				inputEst = addSaturatingU32(projectedInputTokens(projection, prompt), state.overheadTokens)
				state.logEvent(slog.LevelInfo, "completion_compacted",
					logUintAttr("turn", turn),
					logUintAttr("after_est", inputEst))
			case errors.Is(err, ErrCompactionCancelled),
				runCtx.Err() != nil || state.cancel.IsCancelled():
				return finishRunError(state, newRunError(RunErrorKindCancelled))
			case errors.Is(err, ErrCompactionBudgetExhausted):
				return finishRunError(state, newRunError(RunErrorKindBudgetExceeded))
			case errors.Is(err, ErrNothingToCompact):
				// 没有可切分的旧历史：交给后面的窗口预算检查决定是否停止。
				state.logEvent(slog.LevelWarn, "compact_skipped",
					logStringAttr("reason", "nothing_to_compact"))
			default:
				state.logEvent(slog.LevelWarn, "compaction_failed",
					logUintAttr("turn", turn),
					logStringAttr("reason", "model_error"))
				return finishRunError(state, &RunError{Kind: RunErrorKindCompactionFailed, Message: "摘要请求失败"})
			}
		}

		config := state.budgetConfig.Normalized()
		if !RequestFits(inputEst, config.OutputLimit, config.ContextWindow) {
			if state.compactor != nil {
				target := subtractSaturating(AvailableInput(config.ContextWindow, config.OutputLimit),
					runtimeHistoryReserve(config))
				truncated, count := state.compactor.EmergencyTruncate(projection, inputEst, target, truncatedResultTokens)
				if count > 0 {
					state.storeProjection(truncated, len(history))
					projection = state.projection(history)
					inputEst = addSaturatingU32(projectedInputTokens(projection, prompt), state.overheadTokens)
					state.logEvent(slog.LevelWarn, "emergency_truncate",
						logUintAttr("turn", turn),
						logIntAttr("results", count),
						logUintAttr("after_est", inputEst))
				}
			}
			if !RequestFits(inputEst, config.OutputLimit, config.ContextWindow) {
				state.logEvent(slog.LevelWarn, "input_too_large",
					logUintAttr("turn", turn),
					logUintAttr("input_est", inputEst),
					logUintAttr("window", config.ContextWindow))
				return finishRunError(state, newRunError(RunErrorKindInputTooLarge))
			}
		}

		state.logEvent(slog.LevelDebug, "completion_call",
			logUintAttr("turn", turn),
			logUintAttr("input_est", inputEst))

		// 每次模型请求都要经过调度器；工具执行与等待子任务期间不持有许可。
		var permit Permit
		if state.scheduler != nil {
			acquired, err := state.scheduler.AcquireModelPermit(runCtx, state.scope.NovelID)
			if err != nil {
				if runCtx.Err() != nil || state.cancel.IsCancelled() {
					return finishRunError(state, newRunError(RunErrorKindCancelled))
				}
				return finishRunError(state, &RunError{Kind: RunErrorKindInternal, Message: truncateSafeText(err.Error(), 160)})
			}
			permit = acquired
		}

		request := llm.Request{
			Model:            state.model,
			System:           req.System,
			Messages:         appendMessages(projection, prompt),
			Tools:            toolDefinitions(state.tools),
			MaxTokens:        maxTokensOr(req.MaxTokens, config.OutputLimit),
			AdditionalParams: req.AdditionalParams,
			Reasoning:        req.Reasoning,
			Store:            req.Store,
			ReasoningField:   req.ReasoningField,
		}

		streamed, runErr := state.consumeStream(runCtx, request, permit)
		if runErr != nil {
			return finishRunError(state, runErr)
		}

		assistant := llm.Message{
			Role:          llm.RoleAssistant,
			Text:          streamed.text,
			Reasoning:     streamed.reasoning,
			Signature:     streamed.signature,
			ToolCalls:     streamed.calls,
			ProviderItems: streamed.outputItems,
		}

		if len(streamed.calls) == 0 {
			finalAssistant = assistant
			break
		}
		if runCtx.Err() != nil || state.cancel.IsCancelled() {
			return finishRunError(state, newRunError(RunErrorKindCancelled))
		}

		// 模型已结束本轮发言、转入工具执行：清空本轮预览。
		state.resetPreview(true)

		invalid := state.firstInvalidToolCall(streamed.calls)
		if invalid >= 0 {
			state.corrections++
			state.logEvent(slog.LevelWarn, "invalid_tool_call",
				logStringAttr("tool", streamed.calls[invalid].Name),
				logUintAttr("attempt", state.corrections),
				logUintAttr("limit", state.limits.MaxToolCorrections))
			if state.corrections > state.limits.MaxToolCorrections {
				return finishRunError(state, newRunError(RunErrorKindInvalidToolArgs))
			}
			history = appendPrompt(history, prompt)
			history = append(history, assistant)
			prompt = state.invalidToolRetryResults(streamed.calls, invalid)
			continue
		}

		history = appendPrompt(history, prompt)
		history = append(history, assistant)
		results, toolErr := state.executeTools(runCtx, streamed.calls)
		if toolErr != nil {
			return finishRunError(state, toolErr)
		}
		prompt = results
	}

	// 组装带回历史：末次模型调用的压缩投影 + 末轮 prompt + 最终回答。
	var carried []llm.Message
	if state.hasLastContext {
		carried = append(carried, state.projection(state.lastHistory)...)
		carried = append(carried, state.lastPrompt...)
		if finalAssistant.Text != "" || len(finalAssistant.ProviderItems) > 0 {
			carried = append(carried, finalAssistant)
		}
	}

	outcome := RunOutcome{
		Text:      finalAssistant.Text,
		Usage:     state.usage,
		ToolCalls: state.toolCalls,
		Status:    RunStatusCompleted,
		History:   carried,
	}
	state.logEvent(slog.LevelInfo, "run_done",
		logUintAttr("tool_calls", outcome.ToolCalls),
		logStringAttr("input", fmt.Sprintf("%d", outcome.Usage.Input)),
		logStringAttr("output", fmt.Sprintf("%d", outcome.Usage.Output)),
		logIntAttr("final_chars", len([]rune(outcome.Text))),
		logStringAttr("final", truncateSafeText(outcome.Text, 300)),
		logStringAttr("elapsed_ms", fmt.Sprintf("%d", time.Since(state.started).Milliseconds())))
	completedPreview := Preview{Summary: tailText(outcome.Text, previewTailChars)}
	state.emit(JobStateCompleted, completedPreview, "completed", "")
	return outcome, nil
}

func finishRunError(state *runState, runErr *RunError) (RunOutcome, error) {
	jobState := JobStateNeedsAttention
	event := "run_failed"
	if runErr.Kind == RunErrorKindCancelled {
		jobState = JobStateCancelled
		event = "run_cancelled"
	}
	code := runErr.Code()
	fields := []slog.Attr{
		logStringAttr("reason", code),
		logStringAttr("elapsed_ms", fmt.Sprintf("%d", time.Since(state.started).Milliseconds())),
	}
	if runErr.Kind == RunErrorKindCancelled {
		state.logEvent(slog.LevelInfo, event, fields...)
	} else {
		fields = append(fields, logStringAttr("error", truncateSafeText(runErr.Error(), 160)))
		state.logEvent(slog.LevelWarn, event, fields...)
	}
	state.emit(jobState, state.preview, event, code)
	return RunOutcome{}, runErr
}

func appendMessages(history, prompt []llm.Message) []llm.Message {
	messages := make([]llm.Message, 0, len(history)+len(prompt))
	messages = append(messages, history...)
	messages = append(messages, prompt...)
	return messages
}

func appendPrompt(history, prompt []llm.Message) []llm.Message {
	extended := make([]llm.Message, len(history), len(history)+len(prompt)+1)
	copy(extended, history)
	extended = append(extended, prompt...)
	return extended
}

func maxTokensOr(value *uint64, fallback uint32) *uint64 {
	if value != nil {
		return value
	}
	maxTokens := uint64(fallback)
	return &maxTokens
}

func toolDefinitions(tools []Tool) []llm.Tool {
	definitions := make([]llm.Tool, 0, len(tools))
	for _, tool := range tools {
		definitions = append(definitions, tool.Definition())
	}
	return definitions
}

func tailText(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[len(runes)-limit:])
}

func estimateToolDefinitionTokens(tool Tool) uint32 {
	tokens := EstimateTokens(tool.Name)
	tokens = addSaturatingU32(tokens, EstimateTokens(tool.Description))
	if encoded, err := json.Marshal(tool.Parameters); err == nil {
		tokens = addSaturatingU32(tokens, EstimateTokens(string(encoded)))
	}
	return addSaturatingU32(tokens, 16)
}

func projectedInputTokens(history, prompt []llm.Message) uint32 {
	var tokens uint32
	for _, message := range history {
		tokens = addSaturatingU32(tokens, estimateMessageTokens(message))
	}
	for _, message := range prompt {
		tokens = addSaturatingU32(tokens, estimateMessageTokens(message))
	}
	return tokens
}

// estimateMessageTokens 按真实文本长度估算消息 token；工具结果必须计入正文长度，
// 否则预算会被低估。思考文本与回放项不计入（与 Rust 一致）。
func estimateMessageTokens(message llm.Message) uint32 {
	switch message.Role {
	case llm.RoleAssistant:
		tokens := EstimateTokens(message.Text)
		for _, call := range message.ToolCalls {
			tokens = addSaturatingU32(tokens, EstimateTokens(call.Name)+16)
		}
		return tokens
	case llm.RoleTool:
		return addSaturatingU32(16, EstimateTokens(message.Text))
	default:
		return EstimateTokens(message.Text)
	}
}

// streamOutcome 是一次模型流的结果。
//
// Text / Reasoning / Signature / Calls 是协议无关的展示与估算视图；
// OutputItems 是本轮 provider 原生输出项（Responses 的 reasoning 项、
// Anthropic 的 thinking / redacted_thinking / text / tool_use 块），按块序
// 原样回放给下一轮，保证同 provider 的多思考块与签名不被重建破坏。
type streamOutcome struct {
	text        string
	reasoning   string
	signature   string
	calls       []llm.ToolCall
	outputItems []jsontext.Value
	stop        llm.StopReason
}

func (s *runState) consumeStream(ctx context.Context, request llm.Request, permit Permit) (*streamOutcome, *RunError) {
	if permit != nil {
		defer permit.Release()
	}
	stream, err := s.client.Stream(ctx, request)
	if err != nil {
		return nil, s.mapStreamError(ctx, err)
	}
	defer stream.Close()

	var (
		outcome       streamOutcome
		text          strings.Builder
		reasoning     strings.Builder
		signatureText string
		calls         = make(map[int]*partialToolCall)
		indexes       []int
		done          bool
	)
	ensure := func(index int) *partialToolCall {
		call, ok := calls[index]
		if !ok {
			call = &partialToolCall{}
			calls[index] = call
			indexes = append(indexes, index)
		}
		return call
	}

	for {
		event, nextErr := stream.Next()
		if nextErr != nil {
			if errors.Is(nextErr, io.EOF) {
				break
			}
			return nil, s.mapStreamError(ctx, nextErr)
		}
		switch event.Kind {
		case llm.EventTextDelta:
			text.WriteString(event.Text)
			s.appendPreview(event.Text, false)
			if ctx.Err() != nil || s.cancel.IsCancelled() {
				return nil, newRunError(RunErrorKindCancelled)
			}
			s.maybeEmitPreview(false)
		case llm.EventReasoningDelta:
			reasoning.WriteString(event.Text)
			s.appendPreview(event.Text, true)
			if ctx.Err() != nil || s.cancel.IsCancelled() {
				return nil, newRunError(RunErrorKindCancelled)
			}
			s.maybeEmitPreview(false)
		case llm.EventReasoningSignature:
			// 签名可能分片到达（signature_delta）。llm 侧按协议发「截至当前的
			// 完整签名」，其它实现可能发增量；两种形态都接受，直接赋值会丢掉
			// 前面的片段，回放时 Anthropic 会拒绝不完整的 thinking 块。
			signatureText = accumulateSignature(signatureText, event.Text)
		case llm.EventToolCallStart:
			call := ensure(event.Index)
			call.id = event.ToolID
			call.name = event.ToolName
		case llm.EventToolCallDelta:
			ensure(event.Index).args.WriteString(event.ArgsDelta)
		case llm.EventToolCallStop:
			call := ensure(event.Index)
			if event.ToolID != "" {
				call.id = event.ToolID
			}
			if event.ToolName != "" {
				call.name = event.ToolName
			}
			if event.Args != "" {
				call.args.Reset()
				call.args.WriteString(event.Args)
			}
		case llm.EventUsage:
			s.usage.Add(TokenUsageFromLLM(event.Usage))
		case llm.EventDone:
			outcome.stop = event.StopReason
			done = true
		}
	}
	if !done {
		return nil, s.mapStreamError(ctx, llm.ErrStreamTruncated)
	}
	outcome.outputItems = stream.OutputItems()

	slices.Sort(indexes)
	parsed := make([]llm.ToolCall, 0, len(indexes))
	for _, index := range indexes {
		call := calls[index]
		if call.name == "" {
			continue
		}
		s.toolCalls++
		parsed = append(parsed, llm.ToolCall{ID: call.id, Name: call.name, Arguments: call.args.String()})
	}
	outcome.text = text.String()
	outcome.reasoning = reasoning.String()
	outcome.signature = signatureText
	outcome.calls = parsed

	// 结束原因按 Rig 的判定（turn_failure / is_failure）：
	// - 内容过滤永远判失败（即使已产出正文）；
	// - 未归一化的结束原因同样失败（默认不接受未知原因）；
	// - 输出上限只在「没有正文也没有工具调用」时才算截断失败，有正文时按
	//   成功接受（与「ended at the token limit with a call is finished」一致）。
	if message := turnFailureMessage(&outcome); message != "" {
		runErr := providerFromMessage(message)
		s.reportSchedulerFailure(runErr.Class)
		return nil, runErr
	}
	if s.scheduler != nil {
		s.scheduler.ReportSuccess()
	}
	return &outcome, nil
}

// AssistantMessageFromResponse 把一次非流式完成结果转成可回放的 assistant 消息。
//
// 运行层自身走流式循环，但调用方（维护脚本、服务层的一次性请求）若用
// llm.Client.Complete，必须经此转换：Response.OutputItems 携带 provider 原生
// 输出项（Responses 的 reasoning 项、Anthropic 的 thinking / redacted_thinking
// 块），下一轮只有把它们放进 Message.ProviderItems 才能原样回放。
func AssistantMessageFromResponse(response *llm.Response) llm.Message {
	if response == nil {
		return llm.Message{Role: llm.RoleAssistant}
	}
	return llm.Message{
		Role:          llm.RoleAssistant,
		Text:          response.Text,
		Reasoning:     response.Reasoning,
		ToolCalls:     response.ToolCalls,
		ProviderItems: response.OutputItems,
	}
}

// accumulateSignature 合并签名事件：llm 对 Anthropic 发「截至当前的完整签名」
// （可直接覆盖），其它实现可能发增量分片；两种都支持，避免多思考块或分片签名
// 回放时只剩最后一段。
func accumulateSignature(current, piece string) string {
	if piece == "" {
		return current
	}
	if current == "" {
		return piece
	}
	if strings.HasPrefix(piece, current) {
		return piece
	}
	return current + piece
}

// turnFailureMessage 复刻 Rig 的 turn_failure 判定，返回失败消息；空串表示接受
// 本轮。内容过滤永远失败；未知结束原因默认失败；输出上限只在完全没有答案
// （无正文、无工具调用）时失败；其余情况（含带工具调用的 length）按成功接受。
func turnFailureMessage(outcome *streamOutcome) string {
	const prefix = "the provider failed the turn: Provider finish_reason: "
	switch outcome.stop {
	case llm.StopContentFilter:
		return prefix + "content_filter"
	case llm.StopOther:
		return prefix + "other"
	case llm.StopLength:
		if outcome.text == "" && len(outcome.calls) == 0 {
			return "the provider failed the turn without an answer: the model produced no answer " +
				"and stopped with finish_reason=Length; the turn ran out of output budget before " +
				"producing one — raise max_tokens for this request"
		}
	}
	return ""
}

// providerFromMessage 按 Rust 的 classify_provider_error 路径，用消息文本做
// HTTP 无关分类（状态码为 0）。
func providerFromMessage(message string) *RunError {
	class := llm.ClassifyHTTP(0, "", message)
	return newProviderRunError(class, "", truncateSafeText(message, 240))
}

type partialToolCall struct {
	id   string
	name string
	args strings.Builder
}

// mapStreamError 把传输 / 流错误映射为运行错误；取消优先于分类。
func (s *runState) mapStreamError(ctx context.Context, err error) *RunError {
	if ctx.Err() != nil || s.cancel.IsCancelled() || errors.Is(err, context.Canceled) {
		return newRunError(RunErrorKindCancelled)
	}
	var apiErr *llm.Error
	if errors.As(err, &apiErr) {
		class := apiErr.Class
		if class == "" {
			class = llm.ClassifyHTTP(apiErr.Status, apiErr.Code, apiErr.Message)
		}
		message := truncateSafeText(apiErr.Message, 240)
		if message == "" {
			message = truncateSafeText(apiErr.Error(), 240)
		}
		s.reportSchedulerFailure(class)
		return newProviderRunError(class, apiErr.Code, message)
	}
	class := llm.ClassifyHTTP(0, "", err.Error())
	s.reportSchedulerFailure(class)
	return newProviderRunError(class, "", truncateSafeText(err.Error(), 240))
}

// firstInvalidToolCall 返回第一个无效工具调用的下标；-1 表示全部有效。
//
// 与 Rig 的 ToolFunction::parse 对齐：空白参数等价 `{}`；`null` 等价 `{}`；
// 字符串里再包一层对象会被解包一次；其余非对象形态判为参数错误。
func (s *runState) firstInvalidToolCall(calls []llm.ToolCall) int {
	for index, call := range calls {
		if _, ok := s.toolsByName[call.Name]; !ok {
			return index
		}
		if !argumentsAreObject(call.Arguments) {
			return index
		}
	}
	return -1
}

// argumentsAreObject 判断参数文本是否可按「JSON 对象」分派。
func argumentsAreObject(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return false
	}
	switch typed := value.(type) {
	case nil:
		return true
	case map[string]any:
		return true
	case string:
		var inner any
		if err := json.Unmarshal([]byte(typed), &inner); err != nil {
			return false
		}
		_, ok := inner.(map[string]any)
		return ok
	default:
		return false
	}
}

// normalizeToolArguments 把无效形态之外的参数归一为 JSON 对象文本，交给工具
// 与预估器（空白 / null → `{}`，字符串包对象解包一次）。
func normalizeToolArguments(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return "{}"
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return trimmed
	}
	switch typed := value.(type) {
	case nil:
		return "{}"
	case string:
		if argumentsAreObject(typed) {
			return typed
		}
		return trimmed
	default:
		return trimmed
	}
}

func (s *runState) invalidToolRetryResults(calls []llm.ToolCall, invalid int) []llm.Message {
	reason := "工具调用无效"
	if _, ok := s.toolsByName[calls[invalid].Name]; !ok {
		reason = "未知工具"
	} else {
		reason = "参数不是合法 JSON 对象"
	}
	available := make([]string, 0, len(s.tools))
	for _, tool := range s.tools {
		available = append(available, tool.Name)
	}
	slices.Sort(available)
	availableText := strings.Join(available, ",")
	if availableText == "" {
		availableText = "无"
	}
	feedback := fmt.Sprintf("工具调用无效：%s。只使用已提供的工具（%s），参数必须是合法 JSON 对象。", reason, availableText)
	results := make([]llm.Message, 0, len(calls))
	for index, call := range calls {
		text := feedback
		if index != invalid {
			text = "Tool not executed because another tool call in the same assistant turn was invalid."
		}
		results = append(results, llm.Message{
			Role:       llm.RoleTool,
			Text:       text,
			ToolCallID: call.ID,
			Name:       call.Name,
		})
	}
	return results
}

// executeTools 依次执行一轮工具调用并返回工具结果消息。单轮工具结果预算超出时
// 跳过该调用并把原因交给模型（ADR 0036）。
func (s *runState) executeTools(ctx context.Context, calls []llm.ToolCall) ([]llm.Message, *RunError) {
	results := make([]llm.Message, 0, len(calls))
	normalized := s.budgetConfig.Normalized()
	turnBudget := TurnToolBudget(normalized, s.overheadTokens)
	for _, call := range calls {
		if ctx.Err() != nil || s.cancel.IsCancelled() {
			return nil, newRunError(RunErrorKindCancelled)
		}
		arguments := normalizeToolArguments(call.Arguments)
		// 单轮工具结果预算：预估值超出本轮剩余额度时跳过该调用。
		if s.resultEstimator != nil {
			estimate := s.resultEstimator.Estimate(call.Name, arguments)
			if estimate > 0 {
				projected := addSaturatingU32(s.turnResultTokens, estimate)
				if projected > turnBudget {
					s.logEvent(slog.LevelWarn, "tool_budget_skip",
						logUintAttr("turn", s.modelCalls),
						logStringAttr("tool", call.Name),
						logUintAttr("estimate", estimate),
						logUintAttr("turn_total", projected),
						logUintAttr("budget", turnBudget))
					results = append(results, llm.Message{
						Role:       llm.RoleTool,
						Text:       toolBudgetSkipMessage(projected, turnBudget),
						ToolCallID: call.ID,
						Name:       call.Name,
					})
					continue
				}
				s.turnResultTokens = projected
			}
		}
		s.toolDispatches++
		s.logEvent(slog.LevelDebug, "tool_start",
			logUintAttr("turn", s.modelCalls),
			logStringAttr("tool", call.Name))

		tool := s.toolsByName[call.Name]
		output, toolErr := tool.Run(ctx, arguments)
		if toolErr != nil {
			code := toolErrorCode(toolFailureText(toolErr))
			s.logEvent(slog.LevelDebug, "tool_end",
				logUintAttr("turn", s.modelCalls),
				logStringAttr("tool", call.Name),
				logStringAttr("status", "error"),
				logStringAttr("code", code))
			results = append(results, llm.Message{
				Role:       llm.RoleTool,
				Text:       toolFailureText(toolErr),
				ToolCallID: call.ID,
				Name:       call.Name,
				ToolError:  true,
			})
			continue
		}
		s.logEvent(slog.LevelDebug, "tool_end",
			logUintAttr("turn", s.modelCalls),
			logStringAttr("tool", call.Name),
			logStringAttr("status", "ok"))
		results = append(results, llm.Message{
			Role:       llm.RoleTool,
			Text:       output,
			ToolCallID: call.ID,
			Name:       call.Name,
		})
	}
	return results, nil
}

func toolBudgetSkipMessage(projected, budget uint32) string {
	return fmt.Sprintf("本轮工具结果预算已用尽（本轮已批准约 %d tokens，上限 %d）。"+
		"本次调用被跳过；请在下一轮分批调用本工具，一次少量读取。"+
		"若单块内容始终超过预算，说明上下文窗口不足，需要调大窗口或调小块大小。", projected, budget)
}

// toolFailureText 返回交给模型的失败文本：结构化错误用 JSON 载荷，其它错误
// 用消息文本（与 Rig 的模型可见反馈一致）。
func toolFailureText(err error) string {
	var toolErr *ToolError
	if errors.As(err, &toolErr) {
		return toolErr.Payload()
	}
	return err.Error()
}

// toolErrorCode 从工具错误结果里提取结构化错误码（只取 `error.code`），
// 供 `tool_end` 诊断日志使用；解析不到时返回 "unknown"。
func toolErrorCode(text string) string {
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil || payload.Error.Code == "" {
		return "unknown"
	}
	return payload.Error.Code
}

// CurrentWorkFor 组装进度事件里的当前工作位置（对应 Rust runtime::current_work）。
func CurrentWorkFor(role Role, page *uint32, chunkID *string) CurrentWork {
	return CurrentWork{Page: page, ChunkID: chunkID, Role: role}
}
