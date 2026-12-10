package agent

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
)

func eventsTestScope() JobScope {
	return JobScope{NovelID: 7, JobID: "20261024210000-abc123", Generation: 1}
}

func testEmitter() (*JobEmitter, *RecordingSink) {
	sink := NewRecordingSink()
	emitter := NewJobEmitter(sink, eventsTestScope())
	return emitter, sink
}

func progressEvent() contract.JobEvent {
	return RuntimeEvent(eventsTestScope(), JobStateRunning, PhaseTranslate, TokenUsage{}, Preview{}, "progress", nil)
}

func progressWithCounts(counts JobCounts) contract.JobEvent {
	event := progressEvent()
	event.Counts = counts.ToContract()
	return event
}

func owner(role Role, chunk string) *CurrentWork {
	chunkID := chunk
	return &CurrentWork{Page: nil, ChunkID: &chunkID, Role: role}
}

func ownedPreview(role Role, chunk, text string, phase Phase) contract.JobEvent {
	return RuntimeEvent(eventsTestScope(), JobStateRunning, phase, TokenUsage{}, Preview{
		Summary: text,
		Owner:   owner(role, chunk),
	}, "preview", nil)
}

func emptyOwnedPreview(role Role, chunk string) contract.JobEvent {
	return RuntimeEvent(eventsTestScope(), JobStateRunning, role.DefaultPhase(), TokenUsage{}, Preview{
		Owner: owner(role, chunk),
	}, "preview", nil)
}

// TestProgressThrottledToWindowAndCountChanges 迁移自 Rust
// `progress_is_throttled_to_the_window_and_count_changes`。
func TestProgressThrottledToWindowAndCountChanges(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(20*time.Millisecond, 5*time.Millisecond, 64)
	emitter.Emit(progressWithCounts(JobCounts{Translated: 1}))
	if sink.Len() != 1 {
		t.Fatalf("第一条进度应立即发送，实际 %d", sink.Len())
	}
	emitter.Emit(progressWithCounts(JobCounts{Translated: 2}))
	if sink.Len() != 1 {
		t.Fatalf("窗口内的进度应被合并，实际 %d", sink.Len())
	}
	time.Sleep(25 * time.Millisecond)
	emitter.Emit(progressWithCounts(JobCounts{Translated: 2}))
	if sink.Len() != 2 {
		t.Fatalf("窗口到点应发送最新合并结果，实际 %d", sink.Len())
	}
	emitter.Emit(progressWithCounts(JobCounts{Translated: 2}))
	if sink.Len() != 2 {
		t.Fatalf("计数未变化不应发送，实际 %d", sink.Len())
	}
	emitter.Emit(progressWithCounts(JobCounts{Translated: 3}))
	if sink.Len() != 2 {
		t.Fatalf("窗口内应继续合并，实际 %d", sink.Len())
	}
	emitter.Flush()
	if sink.Len() != 3 {
		t.Fatalf("flush 应发送积压事件，实际 %d", sink.Len())
	}
	var seqs []uint64
	for _, event := range sink.Events() {
		seqs = append(seqs, event.Seq)
	}
	if len(seqs) != 3 || seqs[0] != 1 || seqs[1] != 2 || seqs[2] != 3 {
		t.Fatalf("seq 必须单调递增，实际 %v", seqs)
	}
	last, _ := sink.Last()
	if last.Counts.Translated != 3 {
		t.Fatalf("最后一条计数应为 3，实际 %d", last.Counts.Translated)
	}
}

// TestPhaseChangeAndTerminalFlushImmediately 迁移自
// `phase_change_and_terminal_flush_immediately`。
func TestPhaseChangeAndTerminalFlushImmediately(t *testing.T) {
	emitter, sink := testEmitter()
	emitter.Emit(progressWithCounts(JobCounts{Translated: 1}))
	review := progressWithCounts(JobCounts{Translated: 1})
	review.Phase = PhaseReview.ToContract()
	emitter.Emit(review)
	if sink.Len() != 2 {
		t.Fatalf("阶段切换应立即发送，实际 %d", sink.Len())
	}
	terminal := RuntimeEvent(eventsTestScope(), JobStateCompleted, PhaseReview, TokenUsage{}, Preview{}, "completed", nil)
	emitter.Emit(terminal)
	if sink.Len() != 3 {
		t.Fatalf("终态应立即发送，实际 %d", sink.Len())
	}
	last, _ := sink.Last()
	if last.State != contract.JobStateCompleted {
		t.Fatalf("最后一条应为 completed，实际 %s", last.State)
	}
}

// TestPreviewUsesOwnWindowAndSupersedesProgress 迁移自
// `preview_uses_its_own_window_and_supersedes_progress`。
func TestPreviewUsesOwnWindowAndSupersedesProgress(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(50*time.Millisecond, 5*time.Millisecond, 64)
	previewEvent := func(text string) contract.JobEvent {
		return RuntimeEvent(eventsTestScope(), JobStateRunning, PhaseTranslate, TokenUsage{}, Preview{Summary: text}, "preview", nil)
	}
	emitter.Emit(previewEvent("first"))
	if sink.Len() != 1 {
		t.Fatalf("首个预览应立即发送，实际 %d", sink.Len())
	}
	emitter.Emit(previewEvent("second"))
	if sink.Len() != 1 {
		t.Fatalf("窗口内的小预览应被合并，实际 %d", sink.Len())
	}
	last, _ := sink.Last()
	if last.Preview.Summary != "first" {
		t.Fatalf("被合并的预览尚未发送，实际 %q", last.Preview.Summary)
	}
	time.Sleep(8 * time.Millisecond)
	emitter.Emit(previewEvent("third"))
	if sink.Len() != 2 {
		t.Fatalf("窗口到点应发送，实际 %d", sink.Len())
	}
	last, _ = sink.Last()
	if last.Preview.Summary != "third" {
		t.Fatalf("最新预览应为 third，实际 %q", last.Preview.Summary)
	}
	large := "x"
	for len(large) < 256 {
		large += "x"
	}
	emitter.Emit(previewEvent(large))
	if sink.Len() != 3 {
		t.Fatalf("预览字节阈值应优先，实际 %d", sink.Len())
	}
}

// TestZeroCountsInheritLastKnownCounts 迁移自 `zero_counts_inherit_last_known_counts`。
func TestZeroCountsInheritLastKnownCounts(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(50*time.Millisecond, time.Millisecond, 32)
	emitter.Emit(progressWithCounts(JobCounts{Chunks: 10, Translated: 4}))
	time.Sleep(2 * time.Millisecond)
	preview := RuntimeEvent(eventsTestScope(), JobStateRunning, PhaseTranslate, TokenUsage{}, Preview{Summary: "stream"}, "preview", nil)
	emitter.Emit(preview)
	last, _ := sink.Last()
	if last.Counts.Translated != 4 {
		t.Fatalf("零计数应沿用已知计数，实际 %d", last.Counts.Translated)
	}
	if last.Preview.Summary != "stream" {
		t.Fatalf("预览应更新为 stream，实际 %q", last.Preview.Summary)
	}
}

// TestSafeTextFlattensControlsAndLimitsLength 迁移自
// `safe_text_flattens_controls_and_limits_length`。
func TestSafeTextFlattensControlsAndLimitsLength(t *testing.T) {
	text := SafeText("line1\nline2\r\tend", 100)
	for _, forbidden := range []string{"\n", "\r", "\t"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("控制字符未压平: %q", text)
		}
	}
	long := make([]rune, 300)
	for i := range long {
		long[i] = 'a'
	}
	clipped := SafeText(string(long), 10)
	if len([]rune(clipped)) != 11 {
		t.Fatalf("限长后应附加省略号，实际 %d 字符", len([]rune(clipped)))
	}
}

// TestMainPreviewWinsAndSubtaskFillsGap 迁移自 `main_preview_wins_and_subtask_fills_the_gap`。
func TestMainPreviewWinsAndSubtaskFillsGap(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(0, 0, 1)
	emitter.Emit(progressEvent())
	emitter.Emit(ownedPreview(RoleMain, "", "主会话", PhaseTranslate))
	emitter.Emit(ownedPreview(RoleTranslator, "c0002", "子任务译文", PhaseTranslate))
	last, _ := sink.Last()
	if last.Preview.Summary != "主会话" {
		t.Fatalf("主会话在生成时不被子任务抢走，实际 %q", last.Preview.Summary)
	}

	// 主会话本轮结束（空占位）：子任务接管。
	emitter.Emit(ownedPreview(RoleMain, "", "", PhaseTranslate))
	last, _ = sink.Last()
	if last.Preview.Summary != "子任务译文" {
		t.Fatalf("空占位后应由子任务接管，实际 %q", last.Preview.Summary)
	}
	if last.Current == nil || last.Current.ChunkID == nil || *last.Current.ChunkID != "c0002" {
		t.Fatalf("当前工作位置应标子任务块 c0002，实际 %+v", last.Current)
	}

	// 主会话重新输出时立刻夺回；主会话预览不标块。
	emitter.Emit(ownedPreview(RoleMain, "", "主会话继续", PhaseTranslate))
	last, _ = sink.Last()
	if last.Preview.Summary != "主会话继续" {
		t.Fatalf("主会话应立刻夺回预览，实际 %q", last.Preview.Summary)
	}
	if last.Current != nil {
		t.Fatalf("主会话预览不标块，实际 %+v", last.Current)
	}
}

// TestSubtaskPreviewSticksToFocusedChunk 迁移自 `subtask_preview_sticks_to_the_focused_chunk`。
func TestSubtaskPreviewSticksToFocusedChunk(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(0, 0, 1)
	emitter.Emit(progressEvent())
	emitter.Emit(ownedPreview(RoleTranslator, "c0001", "第一块", PhaseTranslate))
	emitter.Emit(ownedPreview(RoleTranslator, "c0002", "第二块", PhaseTranslate))
	last, _ := sink.Last()
	if last.Preview.Summary != "第一块" {
		t.Fatalf("并发子任务不应逐帧抢占同一行，实际 %q", last.Preview.Summary)
	}

	// 焦点块结束：让给仍在输出的另一块。
	emitter.Emit(emptyOwnedPreview(RoleTranslator, "c0001"))
	last, _ = sink.Last()
	if last.Preview.Summary != "第二块" {
		t.Fatalf("焦点块结束后应让给第二块，实际 %q", last.Preview.Summary)
	}
}

// TestSubtaskPreviewDoesNotOverrideJobPhase 迁移自
// `subtask_preview_does_not_override_job_phase`。
func TestSubtaskPreviewDoesNotOverrideJobPhase(t *testing.T) {
	emitter, sink := testEmitter()
	emitter = emitter.withWindows(0, 0, 1)
	emitter.Emit(progressEvent())
	emitter.Emit(ownedPreview(RoleReviewer, "c0005", "审查中", PhaseReview))
	last, _ := sink.Last()
	if last.Phase != PhaseTranslate.ToContract() {
		t.Fatalf("子任务的运行阶段不能改写 Job 阶段，实际 %s", last.Phase)
	}
}

const (
	concurrentThreads   = 8
	concurrentPerThread = 50
)

// assertSeqMatchesDeliveryOrder 断言记录出口观测到的序列与 seq 严格一致且无丢失。
//
// 这是前端去重契约（seq <= 已见即丢弃）的防线：观测顺序一旦与 seq 倒挂，
// 迟到的小 seq 会被永久丢弃。
func assertSeqMatchesDeliveryOrder(t *testing.T, events []contract.JobEvent) {
	t.Helper()
	if len(events) != concurrentThreads*concurrentPerThread {
		t.Fatalf("并发事件不得丢失，实际 %d", len(events))
	}
	for index, event := range events {
		if event.Seq != uint64(index+1) {
			t.Fatalf("seq 必须与实际下发顺序严格一致：第 %d 条为 %d", index, event.Seq)
		}
	}
}

// TestConcurrentEmitNowKeepsSeqOrder 迁移自 `concurrent_emit_now_keeps_seq_matching_delivery_order`。
func TestConcurrentEmitNowKeepsSeqOrder(t *testing.T) {
	emitter, sink := testEmitter()
	var wg sync.WaitGroup
	for range concurrentThreads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range concurrentPerThread {
				emitter.EmitNow(progressWithCounts(JobCounts{Translated: uint32(i + 1)}))
			}
		}()
	}
	wg.Wait()
	assertSeqMatchesDeliveryOrder(t, sink.Events())
}

// TestConcurrentAcceptKeepsSeqOrder 迁移自 `concurrent_accept_keeps_seq_matching_delivery_order`。
func TestConcurrentAcceptKeepsSeqOrder(t *testing.T) {
	emitter, sink := testEmitter()
	var wg sync.WaitGroup
	for range concurrentThreads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentPerThread {
				emitter.Emit(RuntimeEvent(eventsTestScope(), JobStateCompleted, PhaseReview, TokenUsage{}, Preview{}, "completed", nil))
			}
		}()
	}
	wg.Wait()
	assertSeqMatchesDeliveryOrder(t, sink.Events())
}
