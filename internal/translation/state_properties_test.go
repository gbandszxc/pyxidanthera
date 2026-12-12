package translation

import (
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// 所有长度为 5 的工具重置序列。模型按依赖关系计数，独立于版本字段和 Get 的映射。
func TestPhaseResetSequences(t *testing.T) {
	phases := [...]agent.Phase{agent.PhasePrepareSource, agent.PhasePrepareConstraints, agent.PhaseTranslate, agent.PhaseRepair, agent.PhaseReview, agent.PhaseGlobalReview, agent.PhasePublish}
	group := [...]int{0, 1, 2, 2, 3, 4, 4}
	for sequence := range 7 * 7 * 7 * 7 * 7 {
		v := DefaultPhaseVersions()
		want := [5]uint64{1, 1, 1, 1, 1}
		steps := sequence
		for range 5 {
			idx := steps % len(phases)
			v.Reset(phases[idx])
			for i := range want {
				if i >= group[idx] {
					want[i]++
				}
			}
			steps /= len(phases)
		}
		for i, phase := range phases {
			if got := v.Get(phase); got != want[group[i]] {
				t.Fatalf("%d %s 版本 %d，应为 %d", sequence, phase, got, want[group[i]])
			}
		}
	}
}

func TestSkipChunksCommitsAsOneBatch(t *testing.T) {
	for _, requested := range [][]string{{"c0001"}, {"c0001", "c0001"}, {"c0002", "c0001", "c0002"}} {
		for _, writable := range []bool{true, false} {
			s, h, scope := jobFixture(t, "skip-batch", nil)
			seedTranslatePendingJob(h.Ctx)
			for _, id := range []string{"c0001", "c0002"} {
				h.Ctx.blockRefused(id, "policy_refusal")
			}
			if _, err := h.Ctx.planIDs(); err != nil {
				t.Fatal(err)
			}
			if !writable {
				if err := h.Ctx.store.RemoveTree(); err != nil {
					t.Fatal(err)
				}
				if err := s.SkipChunks(t.Context(), scope.JobID, requested); err == nil || len(h.Ctx.refusedMap()) != 2 {
					t.Errorf("清单写入失败，拒绝标记应全部保留，输入 %v，错误 %v", requested, err)
				}
				continue
			}
			// 占住小说锁，保证恢复只排队，不会调用外部模型。
			lock := s.novelLock(scope.NovelID)
			if !lock.acquire(t.Context()) {
				t.Fatal("不能占用小说锁")
			}
			err := s.SkipChunks(t.Context(), scope.JobID, requested)
			cancelErr := s.Cancel(t.Context(), scope.JobID)
			lock.release()
			if err != nil || cancelErr != nil {
				t.Fatalf("跳过 %v，取消 %v", err, cancelErr)
			}
			m, err := h.Ctx.readManifest()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"c0001"}
			if requested[0] == "c0002" {
				want = []string{"c0001", "c0002"}
			}
			if !slices.Equal(m.SkippedChunks, want) || len(m.RefusedChunks)+len(want) != 2 || len(h.Ctx.refusedMap()) != len(m.RefusedChunks) {
				t.Errorf("输入 %v，跳过 %v，仍拒绝 %v", requested, m.SkippedChunks, m.RefusedChunks)
			}
			for _, id := range want {
				if _, found := m.RefusedChunks[id]; found || h.Ctx.isRefused(id) {
					t.Errorf("块 %q 仍被拒绝", id)
				}
			}
		}
	}
}

func TestJobCommandIsolation(t *testing.T) {
	s, _, scope := jobFixture(t, "isolated-command", nil)
	// 模拟另一个 Job 在等待凭据。当前任务的取消不能排在它后面。
	unlock := s.lockJob("other")
	done := make(chan error, 1)
	go func() { done <- s.Cancel(t.Context(), scope.JobID) }()
	select {
	case err := <-done:
		unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		unlock()
		<-done
		t.Fatal("不同任务的控制互相阻塞")
	}
	if len(s.inner.commands) != 0 {
		t.Fatal("空闲的控制锁未回收")
	}
}

func TestConfirmRequiresAwaitingState(t *testing.T) {
	for _, state := range []agent.JobState{
		agent.JobStateQueued, agent.JobStateRunning, agent.JobStatePausing, agent.JobStatePaused,
		agent.JobStateNeedsAttention, agent.JobStateCancelling, agent.JobStateCancelled,
		agent.JobStateInterrupted, agent.JobStateCompleted,
	} {
		s, h, scope := jobFixture(t, "late-confirm", nil)
		h.MutateRuntime(func(r *JobRuntime) { r.State = state })
		h.Running.Store(true) // 阻止有缺陷的实现意外派发模型
		if err := h.Ctx.updateManifest(func(m *agent.Manifest) { m.State = state }); err != nil {
			t.Fatal(err)
		}
		if err := s.Confirm(t.Context(), scope.JobID, ConstraintEdit{}); err == nil || h.RuntimeSnapshot().State != state {
			t.Errorf("迟到的确认更改了 %s 任务", state)
		}
		if _, found, err := h.Ctx.artifacts.ReadConstraints(); err != nil || found {
			t.Errorf("迟到的确认不能写约束，状态 %s，错误 %v", state, err)
		}
	}
}

func TestCancellationAcrossStates(t *testing.T) {
	for _, online := range []bool{false, true} {
		for _, state := range []agent.JobState{
			agent.JobStateQueued, agent.JobStateRunning, agent.JobStateAwaitingConfirmation,
			agent.JobStatePausing, agent.JobStatePaused, agent.JobStateNeedsAttention,
			agent.JobStateCancelling, agent.JobStateCancelled, agent.JobStateInterrupted, agent.JobStateCompleted,
		} {
			s, h, scope := jobFixture(t, "cancel-states", nil)
			h.MutateRuntime(func(r *JobRuntime) { r.State = state })
			if err := h.Ctx.updateManifest(func(m *agent.Manifest) { m.State = state }); err != nil {
				t.Fatal(err)
			}
			if !online {
				s.removeHandle(scope.JobID)
			}
			want := agent.JobStateCancelled
			if state == agent.JobStateCompleted {
				want = state
			}
			for range 2 {
				if err := s.Cancel(t.Context(), scope.JobID); err != nil {
					t.Fatal(err)
				}
				m, err := h.Ctx.readManifest()
				if err != nil {
					t.Fatal(err)
				}
				if m.State != want {
					t.Errorf("活动 %v，从 %s 取消后应为 %s，实际 %v", online, state, want, m.State)
				}
				if _, err := s.GrantBudget(t.Context(), scope.JobID, 1); err == nil {
					t.Error("终态不应接受预算")
				}
			}
		}
	}
}

// 四类轮次（有无工具 × 有无增长）的所有六步路径。独立检查相邻两轮。
func TestContinuationStopSequences(t *testing.T) {
	for sequence := range 1 << 12 {
		var guard continuationGuard
		var score uint64
		var lastIdle, lastEmpty bool
		for step := range 6 {
			event := (sequence >> (2 * step)) & 3
			idle, empty := event&1 == 0, event&2 == 0
			if !idle {
				score++
			}
			want := lastIdle && idle || lastEmpty && empty
			got := guard.stop(score, empty)
			if got != want {
				t.Fatalf("序列 %012b 的第 %d 步，停止=%t", sequence, step, got)
			}
			if got {
				break
			}
			lastIdle, lastEmpty = idle, empty
		}
	}
	guard := continuationGuard{best: 10}
	if guard.stop(5, false) || !guard.stop(10, false) {
		t.Fatal("回退到旧进度后不能重复计为增长")
	}
}

// 待办列表的先后级别独立于其他阶段。空转只改变回复方式，不改变首选动作。
func TestContinuationActionPriority(t *testing.T) {
	ctx := &JobContext{control: NewControl(), settings: *testSettings()}
	actions := [...]string{"prepare_source", "dispatch_scan", "freeze_constraints", "dispatch_translation", "revise_draft", "dispatch_review", "merge_drafts", "全部产物已落盘"}
	for mask := range 1 << 7 {
		ids := func(bit int) []string {
			if mask&(1<<bit) != 0 {
				return []string{"c0001"}
			}
			return nil
		}
		p := PendingState{
			phase: agent.PhaseTranslate, PendingScan: ids(1), ConstraintsFrozen: ids(2) == nil,
			PendingTranslate: ids(3), PendingRework: ids(4), PendingReview: ids(5), Published: ids(6) == nil,
		}
		if ids(0) == nil {
			p.ChunkIDs = []string{"c0001"}
		}
		want := actions[bits.TrailingZeros(uint(mask|128))]
		for _, empty := range []bool{false, true} {
			msg := p.continuationNudge(ctx, "未完成", empty)
			if !strings.Contains(msg, want) || strings.Contains(msg, "本次回复只允许是工具调用本身") != empty {
				t.Fatalf("状态 %07b，空转 %v，下一步应为 %s", mask, empty, want)
			}
		}
	}
}

// 只重启进程，不应增加剩余额度。旧自动上限才按现行公式升级。
func TestBudgetRestartConservation(t *testing.T) {
	for _, tc := range []struct{ base, used, extra, chunks, configured, effective uint32 }{
		{64, 63, 0, 1, 64, 64},
		{64, 64, 1, 1, 64, 65},
		{64, 65, 3, 1, 64, 67},
		{64, 67, 3, 1, 64, 67},
		{64, 70, 3, 1, 64, 67},
		{64, 65, 3, 2, 0, 131},
		{64, 65, 3, 2, 64, 67},
		{65, 67, 2, 2, 0, 67},
		{1000000, 0, ^uint32(0), 1, 1000000, ^uint32(0)},
		{1, ^uint32(0), ^uint32(0), 1, 1, ^uint32(0)},
	} {
		settings := testSettings()
		settings.TranslationCallBudget = int64(tc.configured)
		service, handle, scope := jobFixture(t, "restart-budget", settings)
		if err := handle.Ctx.store.UpdateManifest(func(m *agent.Manifest) {
			m.Counts.Chunks = tc.chunks
			m.State = agent.JobStatePaused
			m.Attempts = agent.AttemptBudget{Limit: tc.base, ModelCalls: tc.used, ManualExtra: tc.extra}
		}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			service.removeHandle(scope.JobID)
			restored, err := service.rehydrate(scope.JobID)
			if err != nil {
				t.Fatal(err)
			}
			got := restored.Ctx.budget.Snapshot()
			service.removeHandle(scope.JobID)
			disk, err := service.Snapshot(t.Context(), scope.JobID)
			if err != nil {
				t.Fatal(err)
			}
			want := BudgetSnapshot{Used: tc.used, Limit: tc.effective, ManualExtra: tc.extra, Remaining: max(tc.used, tc.effective) - tc.used}
			if got != want || disk.Budget != want {
				t.Errorf("重启改变了预算，输入 %+v，预期 %+v，句柄 %+v，磁盘 %+v", tc, want, got, disk.Budget)
				break
			}
		}
	}
}

func TestBudgetGrantsConserveTotal(t *testing.T) {
	for _, online := range []bool{false, true} {
		for _, n := range []int{1, 4, 12} {
			s, h, scope := jobFixture(t, "budget-grant", nil)
			if err := h.Ctx.store.UpdateManifest(func(m *agent.Manifest) { m.Attempts.Limit = 64; m.State = agent.JobStatePaused }); err != nil {
				t.Fatal(err)
			}
			if !online {
				s.removeHandle(scope.JobID)
			}
			start := make(chan struct{})
			results := make(chan error, n)
			for i := range n {
				go func() {
					<-start
					_, err := s.GrantBudget(t.Context(), scope.JobID, uint32(i+1))
					results <- err
				}()
			}
			close(start)
			for range n {
				if err := <-results; err != nil {
					t.Error(err)
				}
			}
			want := uint32(n * (n + 1) / 2)
			m, err := h.Ctx.readManifest()
			if err != nil {
				t.Fatal(err)
			}
			if m.Attempts.ManualExtra != want || online && h.Ctx.budget.Snapshot().ManualExtra != want {
				t.Errorf("活动 %v，并发 %d，手动追加应为 %d，磁盘为 %d", online, n, want, m.Attempts.ManualExtra)
			}
		}
	}
}

func TestBudgetCommitFailureAndCheckpoint(t *testing.T) {
	s, h, scope := jobFixture(t, "budget-commit", nil)
	for _, state := range []agent.JobState{agent.JobStatePaused, agent.JobStateNeedsAttention, agent.JobStateInterrupted} {
		h.Ctx.budget.TryConsumeCall()
		s.transition(h, state, "stop", nil)
		m, err := h.Ctx.readManifest()
		if err != nil {
			t.Fatal(err)
		}
		if m.Attempts.ModelCalls != h.Ctx.budget.Snapshot().Used {
			t.Errorf("%v 丢失了主任务调用", state)
		}
	}
	before := h.Ctx.budget.Snapshot()
	if err := h.Ctx.store.RemoveTree(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GrantBudget(t.Context(), scope.JobID, 10); err == nil || h.Ctx.budget.Snapshot() != before {
		t.Fatal("无法持久化的追加不应生效")
	}
}

// 并发抢占许可时，每块的成功次数恰好等于该块限额，不相互挤占。快照不可回写。
func TestConcurrentReworkQuotas(t *testing.T) {
	for limit := range uint32(6) {
		c := NewControl()
		for range 2 {
			var wg sync.WaitGroup
			ids := []string{"c0001", "c0002", "c0003"}
			var granted [3]atomic.Uint32
			for i, id := range ids {
				for range 16 {
					wg.Go(func() {
						if c.TryReserveRework(id, limit) {
							granted[i].Add(1)
						}
					})
				}
			}
			wg.Wait()
			snapshot := c.ReworkMap()
			for i, id := range ids {
				if granted[i].Load() != limit || snapshot[id] != limit {
					t.Fatalf("%s 限额 %d，实际 %d", id, limit, granted[i].Load())
				}
				delete(snapshot, id)
			}
			if c.MaxReworkRounds() != limit {
				t.Fatal("外部修改快照改变了返工次数")
			}
			c.ClearRework()
		}
	}
}

func FuzzDispatchIDs(f *testing.F) {
	f.Add([]byte{1, 2, 1, 3, 2})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 2048 {
			t.Skip()
		}
		ids := make([]string, len(raw))
		var want []string
		for i, v := range raw {
			ids[i] = string(rune('a' + v%26))
			if !slices.Contains(want, ids[i]) {
				want = append(want, ids[i])
			}
		}
		got := dedupStrings(ids)
		if !slices.Equal(got, want) || !slices.Equal(got, dedupStrings(got)) {
			t.Fatal("重复派发或顺序改变")
		}
	})
}

// 重置若无法生成并保存全新的版本，必须失败，旧版本与原文件都不变。
func TestPhasePersistenceFailures(t *testing.T) {
	for _, mode := range []string{"broken", "zero", "max", "directory"} {
		t.Run(mode, func(t *testing.T) {
			ctx := newToolFixture(t)
			path := filepath.Join(ctx.store.Root(), phasesPath)
			versions := DefaultPhaseVersions()
			switch mode {
			case "broken":
				if err := ctx.store.WriteAtomic(phasesPath, []byte("{")); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				versions.GlobalReview = ^uint64(0)
				if mode == "zero" {
					versions.Review = 0
					versions.GlobalReview = 1
				}
				if err := writeJSONAt(ctx.store, phasesPath, versions); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := ctx.store.Read(phasesPath)
			_, err := toolRun(t, resetPhaseTool(ctx), map[string]any{"phase": "translate"})
			if err == nil {
				t.Error("不可靠的阶段重置被报告为成功")
			}
			after, _ := ctx.store.Read(phasesPath)
			if string(before) != string(after) {
				t.Error("失败重置改写了原始元数据")
			}
			if mode != "max" && phaseVersions(ctx).Translate != 0 {
				t.Error("不可读的版本不能回退到旧版本 1")
			}
		})
	}
}

func TestZeroStampNeverAccepted(t *testing.T) {
	store := newMemBlobStore()
	if err := store.WriteAtomic(MetaPath("draft", "c0001"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if stampedAt(store, "draft", "c0001", 0) {
		t.Fatal("无效的阶段与空戳不能匹配")
	}
}
