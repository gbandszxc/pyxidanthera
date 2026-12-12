// 监督循环：同一小说串行、活跃小说槽位、运行期 panic 观察与终态驱逐。
//
// 三个不变量：
//   - 同一小说同时只有一个 Job 在跑（小说锁先于活跃槽位取得，排队中的小说不占
//     活跃名额）；
//   - 两段排队等待都必须响应取消，否则排队中的 Job 无法退出，cancel 的轮询会
//     超时强转终态但 running 仍为 true，delete / resume 被永久拒绝；
//   - supervisor 是唯一把 running 置回 false 的地方（panic 时由观察者代劳）。
package translation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// errSupervisorPanic 是 supervisor panic 后落盘的稳定错误码。
const errSupervisorPanic = "supervisor_panicked"

// spawnSupervisor 启动监督 goroutine（已运行则不重复启动）。
//
// 观察者单独一个 goroutine：supervise panic 时尾部的 `Running.Store(false)` 不会
// 执行，若无人观察，running 位永久为 true —— pause / cancel 的轮询永远超时，
// resume / delete 永久被拒，只能重启应用。观察者捕获 panic 后复位 running 并落
// interrupted 终态（可恢复）。
func (s *TranslationService) spawnSupervisor(handle *JobHandle) {
	if handle == nil || handle.Ctx == nil {
		return
	}
	if handle.Running.Swap(true) {
		return
	}
	go s.supervise(handle)
}

// supervise 是监督主循环：取小说锁 → 占活跃小说槽位 → 驱动 → 复位 → 终态驱逐。
func (s *TranslationService) supervise(handle *JobHandle) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("翻译监督循环 panic",
				"novel", handle.Ctx.scope.NovelID,
				"job", handle.Ctx.scope.JobID,
				"panic", fmt.Sprint(recovered),
				"stack", string(debug.Stack()))
			handle.Running.Store(false)
			code := errSupervisorPanic
			s.transition(handle, agent.JobStateInterrupted, errSupervisorPanic, &code)
			s.evictTerminalJob(handle)
		}
	}()
	cancel := handle.Ctx.control.CancelToken().Child()
	// 排队等待用的 context：任务取消即结束（Bind 在取消时关闭它，取消是幂等的）。
	queueCtx, cancelQueue := cancel.Bind(context.Background())
	defer cancelQueue()

	novelLock := s.novelLock(handle.Ctx.scope.NovelID)
	if !novelLock.acquire(queueCtx) {
		s.abandonQueue(handle)
		return
	}
	defer novelLock.release()

	// 活跃小说槽位：排队中的小说不占活跃名额。
	permit, err := s.enterNovel(queueCtx, handle.Ctx.scope.NovelID)
	if err != nil {
		s.abandonQueue(handle)
		return
	}
	defer permit.Release()

	result := s.drive(handle)
	handle.Running.Store(false)
	if result != nil {
		slog.Warn("翻译任务失败",
			"novel", handle.Ctx.scope.NovelID,
			"job", handle.Ctx.scope.JobID,
			"err", agent.SafeText(result.Error(), 160))
	}
	// supervisor 退出即终态驱逐点：Completed / Cancelled 的句柄在此离开注册表
	// （transition 已先落盘并 flush 事件，磁盘回落路径自此接管）。
	s.evictTerminalJob(handle)
}

// enterNovel 取活跃小说槽位；ctx 取消时返回错误（调度器自行补偿计数）。
func (s *TranslationService) enterNovel(ctx context.Context, novelID int64) (*agent.NovelPermit, error) {
	scheduler := s.schedulerRef()
	if scheduler == nil {
		return &agent.NovelPermit{}, nil
	}
	return scheduler.EnterNovel(ctx, novelID)
}

// abandonQueue 排队期间被取消：退出等待并按终态收尾。
//
// running 先复位（cancel 的轮询据此结束），再 transition(Cancelled) 落盘并广播
// 事件；尚未取得的锁与活跃槽位在各自的取消路径上自行补偿，无资源泄漏。
func (s *TranslationService) abandonQueue(handle *JobHandle) {
	handle.Running.Store(false)
	code := "cancelled"
	s.transition(handle, agent.JobStateCancelled, "cancelled", &code)
	s.evictTerminalJob(handle)
}

// notifyAwaitingConfirmation 发送「术语与风格待确认」系统通知（ADR 0046）。
//
// 只在真正进入 awaiting_confirmation 的这一轮发送：重启后的等待由界面与底栏
// 提示，不重复打扰。开关实时读取全局设置，关闭时连小说标题都不读。
func (s *TranslationService) notifyAwaitingConfirmation(ctx *JobContext) {
	settings := s.settingsSnapshot()
	if !settings.NotificationsEnabled {
		return
	}
	var title *string
	if input, found := ReadJobInput(ctx.store, ctx.scope.NovelID); found && input != nil {
		value := input.Title
		title = &value
	}
	notificationTitle, body := awaitingNotificationTexts(settings.Language, title, ctx.scope.NovelID)
	if ctx.emitter != nil {
		ctx.emitter.Notify(agent.SystemNotification{Title: notificationTitle, Body: body})
	}
}

// transition 推进 Job 状态：先 flush journal，再让新状态对 runtime / manifest /
// 事件同时可见。返回这次磁盘扫描的结果供主任务构造首轮提示。
//
// 迟到的收尾回调（缓存已清理、世代变化）直接丢弃，不写回也不再广播。计数以磁盘
// 产物为准（内存 counts 只在 refreshCounts 时更新，子 Agent 直接写产物时容易
// 落后），不能作为 manifest / 事件的真相源。
func (s *TranslationService) transition(handle *JobHandle, state agent.JobState, message string, errorCode *string) (PendingState, agent.JobCounts) {
	if handle == nil || handle.Ctx == nil {
		return PendingState{}, agent.JobCounts{}
	}
	if generation := s.generationRef(); generation != nil && handle.Ctx.scope.Generation != generation.Get() {
		return PendingState{}, agent.JobCounts{}
	}
	// 先强制 flush journal 缓冲，再让新状态可见：并行观察者一旦看到终态就允许
	// 直接读磁盘 journal 回放，缓冲必须在此之前落盘。
	handle.Ctx.flushJournal(true)
	pending, counts := scanPendingAndCounts(handle.Ctx)
	phase := pending.phase
	runtime := handle.RuntimeSnapshot()
	handle.MutateRuntime(func(current *JobRuntime) {
		current.State = state
		current.Phase = phase
		current.Counts = counts
		current.Message = message
		current.ErrorCode = cloneStringPointer(errorCode)
	})
	_ = handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.State = state
		manifest.Phase = phase
		manifest.Counts = counts
		if runtime.ConstraintVersion > manifest.ConstraintVersion {
			manifest.ConstraintVersion = runtime.ConstraintVersion
		}
		if errorCode != nil {
			manifest.LastError = &agent.SafeError{Code: *errorCode, Message: message, Step: phase.String()}
		}
	})
	// 只记录状态 / 阶段 / 计数 / 错误码，不含原文、译文与预览正文。
	code := ""
	if errorCode != nil {
		code = *errorCode
	}
	logJob(handle.Ctx, "service", phase, "", "job_transition", map[string]string{
		"state":        state.String(),
		"phase":        phase.String(),
		"translated":   fmt.Sprint(counts.Translated),
		"reviewed":     fmt.Sprint(counts.Reviewed),
		"needs_repair": fmt.Sprint(counts.NeedsRepair),
		"code":         code,
	})
	if handle.Ctx.emitter == nil {
		return pending, counts
	}
	event := agent.WorkEvent(handle.Ctx.scope, state, phase, counts, nil, runtime.Usage, message)
	event.ErrorCode = cloneStringPointer(errorCode)
	handle.Ctx.emitter.EmitNow(event)
	handle.Ctx.emitter.Flush()
	return pending, counts
}

// cloneStringPointer 复制可选字符串指针（避免调用方与事件共享可变指针）。
func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

// logJob 写一行 agent 目标的结构化日志；只允许计数、耗时与原因码。
func logJob(ctx *JobContext, role string, phase agent.Phase, chunk, event string, fields map[string]string) {
	if ctx == nil || ctx.emitter == nil {
		return
	}
	attributes := make([]slog.Attr, 0, len(fields))
	for key, value := range fields {
		attributes = append(attributes, slog.String(key, value))
	}
	ctx.emitter.Log(slog.LevelInfo, ctx.scope, agent.Role(role), phase, chunk, event, attributes)
}

// agentLogInfo 写一条与 Job 无关的服务级日志（不携带业务正文）。
func agentLogInfo(message string) { slog.Info(message) }

// errServiceNil 是零值服务调用时的统一错误。
var errServiceNil = errors.New("Pyxidanthera：翻译服务尚未装配")
