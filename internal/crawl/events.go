// events.go 定义抓取任务的进度 / 终态事件出口与落库辅助函数。
//
// 语义对齐 Rust `core/crawler.rs` 的 emit_progress / emit_done / finish_task：
//   - `task:progress` 每个 item 结束发一次（无节流），status 恒为 "running"；
//   - `task:done` 终态发一次，failed 为失败项数量；
//   - 终态优先级：外层异常 > 超时 > 取消 / 正常。
package crawl

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// Sink 是抓取任务的事件出口；绑定层实现为 Emit 到主窗口（禁止 Broadcast）。
type Sink interface {
	// Progress 推送一次进度（每项结束一次）。
	Progress(contract.TaskProgress)
	// Done 推送终态（每次任务一次）。
	Done(contract.TaskDone)
}

// SinkFunc 便于测试与绑定层构造 Sink；未设置的字段视为丢弃。
type SinkFunc struct {
	ProgressFunc func(contract.TaskProgress)
	DoneFunc     func(contract.TaskDone)
}

// Progress 调用 ProgressFunc。
func (f SinkFunc) Progress(p contract.TaskProgress) {
	if f.ProgressFunc != nil {
		f.ProgressFunc(p)
	}
}

// Done 调用 DoneFunc。
func (f SinkFunc) Done(d contract.TaskDone) {
	if f.DoneFunc != nil {
		f.DoneFunc(d)
	}
}

// taskCounters 是任务计数（done / total / skipped / failed_ids，两种爬虫共用）。
type taskCounters struct {
	Total     int64
	Done      int64
	Skipped   int64
	FailedIDs []int64
}

// itemError 是单项抓取失败信息（保留已知 title 供 failed_item 载荷展示）。
type itemError struct {
	Title   *string
	Message string
}

func (e *itemError) Error() string { return e.Message }

func newItemError(title *string, err error) *itemError {
	return &itemError{Title: title, Message: err.Error()}
}

// emitProgress 组装并发送一条 `task:progress`。
//
// currentTitle / failed 至多一个非 nil（与 Rust 调用点一致）。
func emitProgress(sink Sink, taskID string, counters *taskCounters, currentTitle *string, failed *contract.FailedItem) {
	if sink == nil {
		return
	}
	sink.Progress(contract.TaskProgress{
		TaskID:       taskID,
		Status:       "running",
		Done:         counters.Done,
		Total:        counters.Total,
		Skipped:      counters.Skipped,
		CurrentTitle: currentTitle,
		FailedItem:   failed,
	})
}

// emitDone 发送终态事件。
func emitDone(sink Sink, taskID, status string, counters *taskCounters) {
	if sink == nil {
		return
	}
	sink.Done(contract.TaskDone{
		TaskID:  taskID,
		Status:  status,
		Done:    counters.Done,
		Total:   counters.Total,
		Skipped: counters.Skipped,
		Failed:  int64(len(counters.FailedIDs)),
	})
}

// startTask 与暂停、取消互斥。来源解析可能比用户命令晚，不能无条件把状态改回 running。
func startTask(ctx context.Context, db *store.DB, taskID string, controls *TaskControls, total int64) {
	controls.mu.Lock()
	defer controls.mu.Unlock()
	if controls.finished || controls.IsCancelled() {
		return
	}
	fields := []store.TaskField{{Name: "total", Value: total}}
	if controls.wake == nil {
		fields = append(fields, store.TaskField{Name: "status", Value: "running"})
	}
	if err := db.UpdateTaskFields(ctx, taskID, fields); err != nil {
		slog.Warn("任务启动状态写入失败", "task_id", taskID, "error", err)
	}
}

// updateTaskProgress 每项成功后的进度落库（done/total/skipped，不动 status）。
func updateTaskProgress(ctx context.Context, db *store.DB, taskID string, counters *taskCounters) {
	if err := db.UpdateTaskFields(ctx, taskID, []store.TaskField{
		{Name: "done", Value: counters.Done},
		{Name: "total", Value: counters.Total},
		{Name: "skipped", Value: counters.Skipped},
	}); err != nil {
		slog.Warn("任务进度落库失败", "task_id", taskID, "error", err)
	}
}

// markTaskFinished 终态落库（status + total/done/skipped + failed_ids JSON 数组）。
func markTaskFinished(ctx context.Context, db *store.DB, taskID, status string, counters *taskCounters) {
	failedIDs := marshalArray(counters.FailedIDs)
	if err := db.UpdateTaskFields(ctx, taskID, []store.TaskField{
		{Name: "status", Value: status},
		{Name: "total", Value: counters.Total},
		{Name: "done", Value: counters.Done},
		{Name: "skipped", Value: counters.Skipped},
		{Name: "failed_ids", Value: failedIDs},
	}); err != nil {
		slog.Error("任务写终态失败", "task_id", taskID, "status", status, "error", err)
	}
}

// markTaskFailed 失败终态落库（status=failed + error 文案）。
func markTaskFailed(ctx context.Context, db *store.DB, taskID, message string) {
	if err := db.UpdateTaskFields(ctx, taskID, []store.TaskField{
		{Name: "status", Value: "failed"},
		{Name: "error", Value: message},
	}); err != nil {
		slog.Error("任务写失败状态出错", "task_id", taskID, "error", err)
	}
}

// timeoutExceeded 判定是否超过最大等待时间（暂停时长不计入）：
// `elapsed - paused > max_wait_seconds`。
func timeoutExceeded(elapsed, paused time.Duration, maxWaitSeconds int64) bool {
	return elapsed.Seconds()-paused.Seconds() > float64(maxWaitSeconds)
}

// terminalStatus 选择终态：取消 → canceled（修正 Python 版写死 done 的 bug），
// 正常跑完 → done。
func terminalStatus(cancelled bool) string {
	if cancelled {
		return "canceled"
	}
	return "done"
}

// finishTask 循环结束后的统一终态处理（外层异常 / 超时 / 正常或取消）。
func finishTask(ctx context.Context, db *store.DB, sink Sink, taskID string, controls *TaskControls, counters *taskCounters, timedOut bool, maxWaitSeconds int64, outcome error) {
	controls.finish()
	switch {
	case outcome != nil:
		slog.Error("任务异常", "task_id", taskID, "error", outcome)
		markTaskFailed(ctx, db, taskID, outcome.Error())
		emitDone(sink, taskID, "failed", counters)
	case timedOut:
		msg := fmt.Sprintf("任务超过最大等待时间（%ds）", maxWaitSeconds)
		slog.Warn("任务超时", "task_id", taskID, "message", msg)
		markTaskFailed(ctx, db, taskID, msg)
		emitDone(sink, taskID, "failed", counters)
	default:
		status := terminalStatus(controls.IsCancelled())
		markTaskFinished(ctx, db, taskID, status, counters)
		emitDone(sink, taskID, status, counters)
	}
}
