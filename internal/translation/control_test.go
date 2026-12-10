package translation

import (
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// TestControlPauseStopAndCancelAreIndependentSignals 迁移自 Rust
// `control_pause_stop_and_cancel_are_independent_signals`：暂停不等于取消，取消
// 不可逆（恢复不会清除取消），三者互不覆盖。
func TestControlPauseStopAndCancelAreIndependentSignals(t *testing.T) {
	control := NewControl()
	if control.PauseRequested() {
		t.Fatal("新控制位不应处于暂停")
	}
	if control.Cancelled() {
		t.Fatal("新控制位不应已取消")
	}
	control.Pause()
	if !control.PauseRequested() {
		t.Fatal("Pause 应置位暂停")
	}
	if control.Cancelled() {
		t.Fatal("暂停不等于取消")
	}
	control.Resume()
	if control.PauseRequested() {
		t.Fatal("Resume 应清除暂停")
	}
	control.Cancel()
	if !control.Cancelled() {
		t.Fatal("Cancel 应置位取消")
	}
	control.Resume()
	if !control.Cancelled() {
		t.Fatal("取消不可逆：Resume 不得清除")
	}
}

// TestControlStopSignalIsRefreshedOnResume 迁移自 Rust
// `control_stop_signal_is_refreshed_on_resume`：暂停取消当前停止令牌，恢复换发
// 新令牌，旧令牌保持已取消。
func TestControlStopSignalIsRefreshedOnResume(t *testing.T) {
	control := NewControl()
	first := control.StopSignal()
	if first.IsCancelled() {
		t.Fatal("初始停止令牌不应已取消")
	}
	control.Pause()
	if !first.IsCancelled() {
		t.Fatal("暂停应取消停止令牌（主运行停在检查点）")
	}
	control.Resume()
	second := control.StopSignal()
	if second.IsCancelled() {
		t.Fatal("恢复后应是新令牌")
	}
	if !first.IsCancelled() {
		t.Fatal("旧令牌保持已取消")
	}
}

// TestControlReworkCounterIsPerChunkAndClearable 迁移自 Rust
// `control_rework_counter_is_per_chunk_and_clearable`：计数按块隔离，最大值为
// 兼容字段，清空后全部归零。
func TestControlReworkCounterIsPerChunkAndClearable(t *testing.T) {
	control := NewControl()
	if got := control.ReworkRounds("c0001"); got != 0 {
		t.Fatalf("初始返工轮次应为 0，实际 %d", got)
	}
	if got := len(control.ReworkMap()); got != 0 {
		t.Fatalf("初始无任何块计数，实际 %d 项", got)
	}
	if got := control.BumpRework("c0001"); got != 1 {
		t.Fatalf("第一次返工应为 1，实际 %d", got)
	}
	if got := control.BumpRework("c0001"); got != 2 {
		t.Fatalf("第二次返工应为 2，实际 %d", got)
	}
	if got := control.BumpRework("c0002"); got != 1 {
		t.Fatalf("另一块独立计数应为 1，实际 %d", got)
	}
	if got := control.MaxReworkRounds(); got != 2 {
		t.Fatalf("最大轮次应为 2，实际 %d", got)
	}
	rounds := control.ReworkMap()
	if rounds["c0001"] != 2 || rounds["c0002"] != 1 {
		t.Fatalf("按块快照不符：%v", rounds)
	}
	rounds["c0001"] = 99
	if got := control.ReworkRounds("c0001"); got != 2 {
		t.Fatal("快照必须是副本，调用方修改不得影响内部计数")
	}
	control.ClearRework()
	if got := control.ReworkRounds("c0001"); got != 0 {
		t.Fatal("清空后计数应归零")
	}
	if got := control.MaxReworkRounds(); got != 0 {
		t.Fatal("清空后最大值应为 0")
	}
	if got := len(control.ReworkMap()); got != 0 {
		t.Fatal("清空后快照应为空")
	}
}

// TestControlTryReserveReworkStopsAtLimitPerChunk 迁移自 Rust
// `control_try_reserve_rework_stops_at_limit_per_chunk`：额度用尽拒绝且不记账，
// 另一块不受影响（块级隔离）。
func TestControlTryReserveReworkStopsAtLimitPerChunk(t *testing.T) {
	control := NewControl()
	if !control.TryReserveRework("c0001", 2) {
		t.Fatal("第一次预约应成功")
	}
	if !control.TryReserveRework("c0001", 2) {
		t.Fatal("第二次预约应成功")
	}
	if control.TryReserveRework("c0001", 2) {
		t.Fatal("额度用尽必须拒绝")
	}
	if got := control.ReworkRounds("c0001"); got != 2 {
		t.Fatalf("拒绝时不得记账，实际 %d", got)
	}
	if !control.TryReserveRework("c0002", 2) {
		t.Fatal("另一块额度独立，应成功")
	}
	if got := control.ReworkRounds("c0002"); got != 1 {
		t.Fatalf("另一块应为 1，实际 %d", got)
	}
}

// TestControlReviseCounterIsIndependentFromRework 迁移自 Rust 的定点修订语义：
// 修订不消耗返工额度，两者独立清空。
func TestControlReviseCounterIsIndependentFromRework(t *testing.T) {
	control := NewControl()
	if got := control.BumpRevise("c0001"); got != 1 {
		t.Fatalf("第一次修订应为 1，实际 %d", got)
	}
	if got := control.ReworkRounds("c0001"); got != 0 {
		t.Fatal("修订不得计入返工轮次")
	}
	// BumpRevise 已消耗该块 1 次：额度 1 时再次预约必须被拒绝且不记账。
	if control.TryReserveRevise("c0001", 1) {
		t.Fatal("额度已用尽必须拒绝")
	}
	if got := control.ReviseRounds("c0001"); got != 1 {
		t.Fatalf("拒绝时不得记账，实际 %d", got)
	}
	if !control.TryReserveRevise("c0003", 1) {
		t.Fatal("另一块额度独立，应成功")
	}
	control.ClearRevise()
	if got := control.ReviseRounds("c0001"); got != 0 {
		t.Fatal("清空后修订轮次应归零")
	}
	if got := control.ReviseRounds("c0002"); got != 0 {
		t.Fatal("未出现的块按 0 计")
	}
}

// TestControlNoteResetRecordsPhaseAndReason 迁移自 Rust
// `control_rework_counter_and_reset_notes_are_recorded`：重置记录含阶段与原因。
func TestControlNoteResetRecordsPhaseAndReason(t *testing.T) {
	control := NewControl()
	control.NoteReset(agent.PhaseTranslate, "译文方向整体错误")
	notes := control.ResetNotes()
	if len(notes) != 1 {
		t.Fatalf("应记录 1 条，实际 %d", len(notes))
	}
	if !strings.Contains(notes[0], "translate") {
		t.Errorf("记录应含阶段：%s", notes[0])
	}
	if !strings.Contains(notes[0], "译文方向整体错误") {
		t.Errorf("记录应含原因：%s", notes[0])
	}
}

// TestControlAwaitingConfirmationRequestsStop 保护确认门禁：进入等待确认时主运行
// 必须停在检查点，确认后标记可查。
func TestControlAwaitingConfirmationRequestsStop(t *testing.T) {
	control := NewControl()
	stop := control.StopSignal()
	control.SetAwaitingConfirmation(true)
	if !control.AwaitingConfirmation() {
		t.Fatal("应处于等待确认")
	}
	if !stop.IsCancelled() {
		t.Fatal("等待确认应让主运行停在检查点")
	}
	if control.Confirmed() {
		t.Fatal("未确认前 Confirmed 应为 false")
	}
	control.MarkConfirmed()
	if !control.Confirmed() {
		t.Fatal("确认后 Confirmed 应为 true")
	}
	control.SetAwaitingConfirmation(false)
	if control.AwaitingConfirmation() {
		t.Fatal("确认后应退出等待")
	}
}
