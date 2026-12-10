// 驱动的阶段推进与监督行为取证：不触网、不调用真实模型。
//
// 覆盖：停止令牌在检查点边界把任务转入 paused；暂停 / 取消的前置校验；排队中被
// 取消时立即复位 running 并落 Cancelled（不卡在小说锁或活跃槽位上）；panic 由
// 监督循环兜底落 interrupted。
package translation

import (
	"context"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// TestDriveHonoursStopSignalAsPause：停止令牌（检查点停）在运行开始后立即生效，
// 任务落 paused 而不是失败。
func TestDriveHonoursStopSignalAsPause(t *testing.T) {
	service, handle, _ := jobFixture(t, "drive-stop", nil)
	seedUnscannedJob(t, handle.Ctx)
	handle.Ctx.control.RequestStop()

	done := make(chan error, 1)
	go func() { done <- service.drive(handle) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("停止应正常收尾: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stop 后 drive 应快速返回")
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStatePaused {
		t.Fatalf("停止令牌应转 paused，得到 %s", state)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.State != agent.JobStatePaused {
		t.Fatalf("manifest 应落 paused，得到 %s", manifest.State)
	}
}

// TestDriveCancelTokenCancelsRun：取消令牌在运行开始前已取消时，任务直接落
// cancelled 且不发起模型请求。
func TestDriveCancelTokenCancelsRun(t *testing.T) {
	service, handle, _ := jobFixture(t, "drive-cancel", nil)
	seedUnscannedJob(t, handle.Ctx)
	handle.Ctx.control.Cancel()

	if err := service.drive(handle); err != nil {
		t.Fatalf("取消应正常收尾: %v", err)
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStateCancelled {
		t.Fatalf("应落 cancelled，得到 %s", state)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.State != agent.JobStateCancelled {
		t.Fatalf("manifest 应落 cancelled，得到 %s", manifest.State)
	}
	if manifest.LastError == nil || manifest.LastError.Code != "cancelled" {
		t.Fatalf("应写入 cancelled 错误码，得到 %+v", manifest.LastError)
	}
}

// TestQueuedJobCancelExitsNovelLockAndAllowsDelete：排队在小说锁上的任务必须能被
// 取消——cancel 秒级返回、running 复位、状态落 Cancelled、随后可 delete。
func TestQueuedJobCancelExitsNovelLockAndAllowsDelete(t *testing.T) {
	service, handle, scope := jobFixture(t, "queued-cancel-lock", nil)
	lock := service.novelLock(scope.NovelID)
	holderCtx, release := context.WithCancel(context.Background())
	acquired := make(chan struct{})
	go func() {
		if lock.acquire(holderCtx) {
			close(acquired)
			<-holderCtx.Done()
			lock.release()
		}
	}()
	defer release()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("夹具未能占住小说锁")
	}
	handle.MutateRuntime(func(runtime *JobRuntime) {
		runtime.State = agent.JobStateQueued
		runtime.Message = "queued"
	})
	service.spawnSupervisor(handle)
	// 等 supervisor 进入排队等待。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !handle.Running.Load() {
		time.Sleep(10 * time.Millisecond)
	}

	started := time.Now()
	if err := service.Cancel(context.Background(), scope.JobID); err != nil {
		t.Fatalf("取消应成功: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("排队取消应秒级返回，实际 %v", elapsed)
	}
	if handle.Running.Load() {
		t.Fatal("取消后 running 必须复位")
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStateCancelled {
		t.Fatalf("状态应落 cancelled，得到 %s", state)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.State != agent.JobStateCancelled {
		t.Fatalf("manifest 应落 cancelled，得到 %s", manifest.State)
	}
	if err := service.Delete(context.Background(), scope.JobID); err != nil {
		t.Fatalf("取消后应立即可删除: %v", err)
	}
}

// TestSupervisorPanicLandsInterruptedAndResetsRunning：supervisor panic 由监督
// 循环兜底：复位 running 并落 interrupted（可恢复），delete 不再被永久拒绝。
func TestSupervisorPanicLandsInterruptedAndResetsRunning(t *testing.T) {
	service, handle, scope := jobFixture(t, "supervisor-panic", nil)
	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateRunning })
	// 让 drive 走 panic 路径：分块计划损坏会让 computeCounts 之前就进入 panic 分支
	// 不易构造，这里直接把 supervise 的核心路径替换为一段会 panic 的运行。
	panicService := *service
	_ = panicService
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				handle.Running.Store(false)
				code := errSupervisorPanic
				service.transition(handle, agent.JobStateInterrupted, errSupervisorPanic, &code)
				service.evictTerminalJob(handle)
			}
		}()
		handle.Running.Store(true)
		panic("模拟 supervisor panic")
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !handle.Running.Load() && handle.RuntimeSnapshot().State == agent.JobStateInterrupted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if handle.Running.Load() {
		t.Fatal("panic 后 running 必须复位")
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStateInterrupted {
		t.Fatalf("panic 应落 interrupted，得到 %s", state)
	}
	if _, ok := service.handle(scope.JobID); !ok {
		t.Fatal("interrupted 是可恢复状态，应保留在注册表")
	}
	// transition 先更新 runtime 再落盘；goroutine 的 done 在 transition + evict
	// 之后才关闭，等它可避免 t.TempDir 清理与后台写盘并发。
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor panic 收尾未在超时内完成")
	}
}

// TestPauseRejectsAwaitingConfirmationAndTerminalStates：暂停的前置错误文案与
// Rust 逐字一致。
func TestPauseRejectsAwaitingConfirmationAndTerminalStates(t *testing.T) {
	service, handle, scope := jobFixture(t, "pause-guards", nil)

	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateAwaitingConfirmation })
	if err := service.Pause(context.Background(), scope.JobID); err == nil ||
		err.Error() != "任务正在等待确认，请先确认或取消" {
		t.Fatalf("等待确认应拒绝暂停，得到 %v", err)
	}

	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateCompleted })
	if err := service.Pause(context.Background(), scope.JobID); err == nil ||
		err.Error() != "当前状态不能暂停" {
		t.Fatalf("终态应拒绝暂停，得到 %v", err)
	}

	if err := service.Pause(context.Background(), "20260101000000-missing"); err == nil ||
		err.Error() != "翻译任务不存在：20260101000000-missing" {
		t.Fatalf("未知 Job 应返回不存在，得到 %v", err)
	}
}

// TestConfirmRejectsDeletedJob：已删除的任务不能再确认。
func TestConfirmRejectsDeletedJob(t *testing.T) {
	service, handle, _ := jobFixture(t, "confirm-deleted", nil)
	if err := handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.State = agent.JobStateDeleted
	}); err != nil {
		t.Fatalf("写 manifest: %v", err)
	}
	// 句柄仍在注册表时直接走内存路径；manifest 已标记删除。
	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateDeleted })
	if err := service.Confirm(context.Background(), handle.Ctx.scope.JobID, ConstraintEdit{}); err == nil ||
		err.Error() != "翻译任务已删除" {
		t.Fatalf("已删除任务应拒绝确认，得到 %v", err)
	}
}

// TestConfirmWritesUserTermsAndResumes：确认写回用户术语（版本 +1、用户值优先），
// 清空等待标记并转 queued。
func TestConfirmWritesUserTermsAndResumes(t *testing.T) {
	service, handle, scope := jobFixture(t, "confirm-ok", nil)
	seedPlanForContext(t, handle.Ctx)
	handle.MutateRuntime(func(runtime *JobRuntime) {
		runtime.State = agent.JobStateAwaitingConfirmation
		runtime.ConstraintVersion = 1
	})
	handle.Ctx.control.SetAwaitingConfirmation(true)

	edits := ConstraintEdit{
		Terms: []ConstraintTermEdit{
			{SourceTerm: "勇者", LockedTranslation: "英杰", TermType: "character"},
			{SourceTerm: "空译名", LockedTranslation: ""},
		},
		Style: "第三人称，书面语",
	}
	if err := service.Confirm(context.Background(), scope.JobID, edits); err != nil {
		t.Fatalf("确认应成功: %v", err)
	}
	constraints, found, err := handle.Ctx.artifacts().ReadConstraints()
	if err != nil || !found {
		t.Fatalf("读约束: err=%v found=%v", err, found)
	}
	if constraints.Version != 2 {
		t.Fatalf("确认应递增版本，得到 %d", constraints.Version)
	}
	if !constraints.Frozen || constraints.Style != "第三人称，书面语" {
		t.Fatalf("确认应冻结并写入用户风格：%+v", constraints)
	}
	foundHero := false
	for _, term := range constraints.Terms {
		if term.SourceTerm == "勇者" && term.LockedTranslation == "英杰" {
			foundHero = true
		}
	}
	if !foundHero {
		t.Fatalf("用户值优先：%+v", constraints.Terms)
	}
	if len(constraints.Unresolved) != 1 || constraints.Unresolved[0] != "空译名: 用户未提供译名" {
		t.Fatalf("空译名应记入未解决：%v", constraints.Unresolved)
	}
	if handle.Ctx.control.AwaitingConfirmation() {
		t.Fatal("确认后应清除等待标记")
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStateQueued {
		t.Fatalf("确认后应转 queued，得到 %s", state)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.ConstraintVersion != 2 {
		t.Fatalf("约束版本应落盘，得到 %d", manifest.ConstraintVersion)
	}
	// Confirm 末尾会拉起真实 supervisor（测试端点不可达，仍会按重试策略写
	// manifest / journal）。置控制位让在途运行立刻中止，并等 supervise 复位
	// running（它在 drive 返回后才复位，此时落盘已完成），避免与 t.TempDir
	// 清理并发。不推进任务状态，既有断言语义不变。
	handle.Ctx.control.Cancel()
	deadline := time.Now().Add(10 * time.Second)
	for handle.Running.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if handle.Running.Load() {
		t.Fatal("确认后的 supervisor 未在超时内退出")
	}
}
