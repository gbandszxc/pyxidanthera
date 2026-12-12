// 服务状态机、控制方法与提示词的行为测试（迁移自 Rust `service.rs` 的模块内
// 单测中与「服务方法 / 驱动」相关、且不依赖模型网络的部分）。
//
// 覆盖：状态转移写入磁盘与事件、终态驱逐与磁盘回落、可恢复状态保留、
// `resume` 清空按块额度、`skip_chunks` / `grant_budget` 的前置错误文案、
// `recover_interrupted` 的归类、续跑门禁与通知文案、`progress_snapshot` 与
// `record_usage` 的形状。
package translation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// seedPlanForContext 写入两块计划与产物（c0001 待返工、c0002 已通过审查），并
// 冻结约束——与 Rust 夹具 `seed_rework_job` 同形。
func seedPlanForContext(t *testing.T, ctx *JobContext) {
	t.Helper()
	seedForTests(ctx, []seedEntry{
		{chunkID: "c0001", order: 1, source: "こんにちは", translated: "你好", verdict: translate.ReviewVerdictNeedsFix, severity: translate.SeverityMajor},
		{chunkID: "c0002", order: 2, source: "さようなら", translated: "再见", verdict: translate.ReviewVerdictPass},
	})
}

// seedEntry 是单块夹具输入。
type seedEntry struct {
	chunkID    string
	order      uint32
	source     string
	translated string
	verdict    translate.ReviewVerdict
	severity   translate.Severity
}

// seedForTests 写入块原文、草稿、审查结论、扫描戳与分块计划。
func seedForTests(ctx *JobContext, entries []seedEntry) {
	artifacts := ctx.artifacts
	plan := ChunkPlan{Version: phaseVersions(ctx).PrepareSource}
	versions := phaseVersions(ctx)
	for _, entry := range entries {
		chunk := testChunk(entry.chunkID, entry.order, "p001-l00"+string(rune('0'+entry.order))+"-s0", entry.source)
		_ = artifacts.WriteChunk(&chunk)
		plan.Entries = append(plan.Entries, PlanEntry{ID: entry.chunkID, Order: entry.order})
		note := translate.ScanNote{ChunkID: entry.chunkID, Confidence: translate.ConfidenceHigh}
		_ = artifacts.WriteScan(&note)
		stamp(ctx, "scan", entry.chunkID, versions.PrepareConstraints)
		if entry.translated == "" {
			continue
		}
		draft := translate.Draft{
			ChunkID: entry.chunkID,
			Version: 1,
			Segments: []translate.TranslatedSegment{
				{ID: chunk.Segments[0].ID, Text: entry.translated},
			},
			Reviewed:    true,
			NeedsRepair: entry.verdict == translate.ReviewVerdictNeedsFix,
		}
		_ = artifacts.WriteDraft(&draft)
		stamp(ctx, "draft", entry.chunkID, versions.Translate)
		if entry.verdict == "" {
			continue
		}
		review := translate.Review{
			ChunkID:      entry.chunkID,
			DraftVersion: 1,
			Verdict:      entry.verdict,
		}
		if entry.severity != "" {
			review.Issues = []translate.Issue{{
				SegmentID: chunk.Segments[0].ID,
				Kind:      "mistranslation",
				Severity:  entry.severity,
				Detail:    "人称错误",
			}}
		}
		_ = artifacts.WriteReview(&review)
		stamp(ctx, "review", entry.chunkID, versions.Review)
	}
	_ = writePlan(ctx, plan)
	_ = artifacts.WriteConstraints(&translate.Constraints{Version: 1, Frozen: true})
}

// jobFixture 装配「服务 + 已注册句柄 + 磁盘 Job」夹具（与 Rust `job_fixture` 同形）。
func jobFixture(t *testing.T, tag string, settings *config.Settings) (*TranslationService, *JobHandle, agent.JobScope) {
	t.Helper()
	appPaths := testPaths(t)
	if settings == nil {
		settings = testSettings()
	}
	generation := agent.NewCacheGeneration(0)
	service := testService(t, appPaths, settings, generation)
	scope := agent.JobScope{NovelID: 1, JobID: "20260101000000-" + tag, Generation: generation.Get()}
	store := testFixedStore(t, appPaths, scope)
	input := []byte(`{"title":"t","tags":[],"description":"","content":"本文"}`)
	if err := store.WriteAtomic("source/input.json", input); err != nil {
		t.Fatalf("写入原文: %v", err)
	}
	ctx := testJobContext(t, appPaths, settings, scope, store)
	handle := testHandle(t, ctx, agent.JobStatePaused)
	service.insertHandle(handle)
	return service, handle, scope
}

// TestTransitionWritesFreshCountsIntoManifest：收尾计数以磁盘产物为准，manifest
// 与内存同口径（子 Agent 直接写产物时内存 counts 会落后）。
func TestTransitionWritesFreshCountsIntoManifest(t *testing.T) {
	service, handle, _ := jobFixture(t, "transition-counts", nil)
	seedPlanForContext(t, handle.Ctx)

	service.transition(handle, agent.JobStatePaused, "paused", nil)

	runtime := handle.RuntimeSnapshot()
	if runtime.Counts.Chunks != 2 || runtime.Counts.Translated != 2 ||
		runtime.Counts.Reviewed != 1 || runtime.Counts.NeedsRepair != 1 {
		t.Fatalf("收尾计数应按磁盘产物重算，得到 %+v", runtime.Counts)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.Counts != runtime.Counts {
		t.Fatalf("manifest 计数应与内存一致：%+v vs %+v", manifest.Counts, runtime.Counts)
	}
	if manifest.State != agent.JobStatePaused {
		t.Fatalf("manifest 状态应为 paused，得到 %s", manifest.State)
	}
}

// TestTerminalTransitionFlushesBufferedJournal：终态 transition 必须把间隔内的
// 缓冲记录落盘（e2e 等终态后直接读文件的断言依赖该语义）。
func TestTerminalTransitionFlushesBufferedJournal(t *testing.T) {
	service, handle, _ := jobFixture(t, "journal-flush", nil)
	handle.Ctx.appendSession(map[string]any{"kind": "before_terminal", "n": 1})
	if handle.Ctx.store.Exists(JournalPath) {
		t.Fatal("间隔内不应已落盘")
	}

	service.transition(handle, agent.JobStateCompleted, "completed", nil)

	data, err := handle.Ctx.store.Read(JournalPath)
	if err != nil || len(data) == 0 {
		t.Fatalf("终态 transition 必须把缓冲落盘：err=%v len=%d", err, len(data))
	}
	if !strings.Contains(string(data), `"kind":"before_terminal"`) {
		t.Fatalf("缓冲记录应已写入文件：%s", data)
	}
}

// TestCompletedJobLeavesRegistryButStaysQueryable：终态驱逐后仍可经磁盘查询，
// 快照与任务列表内容一致（块 ID 来自计划文件）。
func TestCompletedJobLeavesRegistryButStaysQueryable(t *testing.T) {
	service, handle, scope := jobFixture(t, "evict-completed", nil)
	seedPlanForContext(t, handle.Ctx)

	service.transition(handle, agent.JobStateCompleted, "completed", nil)
	service.evictTerminalJob(handle)

	if _, ok := service.handle(scope.JobID); ok {
		t.Fatal("终态 Job 必须离开注册表")
	}
	snapshot, err := service.Snapshot(context.Background(), scope.JobID)
	if err != nil {
		t.Fatalf("磁盘回落快照: %v", err)
	}
	if snapshot.State != agent.JobStateCompleted.ToContract() {
		t.Fatalf("快照状态应为 completed，得到 %s", snapshot.State)
	}
	if strings.Join(snapshot.ChunkIDs, ",") != "c0001,c0002" {
		t.Fatalf("块 ID 应来自计划文件，得到 %v", snapshot.ChunkIDs)
	}
	list := service.Jobs(context.Background())
	found := false
	for _, job := range list.Jobs {
		if job.JobID == scope.JobID {
			found = true
			if job.State != agent.JobStateCompleted.ToContract() {
				t.Fatalf("任务列表状态应为 completed，得到 %s", job.State)
			}
		}
	}
	if !found {
		t.Fatal("任务列表仍应包含已完成 Job")
	}
}

// TestResumableStatesStayInRegistry：NeedsAttention / Paused / Interrupted 保留
// 内存态（控制位与 confirm / resume 依赖它）。
func TestResumableStatesStayInRegistry(t *testing.T) {
	service, handle, scope := jobFixture(t, "evict-negative", nil)
	seedPlanForContext(t, handle.Ctx)

	for _, state := range []agent.JobState{agent.JobStatePaused, agent.JobStateNeedsAttention, agent.JobStateInterrupted} {
		service.transition(handle, state, state.String(), nil)
		service.evictTerminalJob(handle)
		if _, ok := service.handle(scope.JobID); !ok {
			t.Fatalf("%s 不应被驱逐", state)
		}
	}
}

// TestResumePrepareClearsPerChunkQuotas：手动恢复清空按块返工 / 修订额度与
// 未知结果标记（自动续跑不清空）。
func TestResumePrepareClearsPerChunkQuotas(t *testing.T) {
	service, handle, _ := jobFixture(t, "resume-rework", nil)
	handle.Ctx.control.BumpRework("c0001")
	handle.Ctx.control.BumpRework("c0001")
	handle.Ctx.control.BumpRevise("c0002")
	handle.Ctx.blockUnknown("c0002")

	if err := service.resumePrepare(handle, "resumed"); err != nil {
		t.Fatalf("可恢复的任务应通过校验: %v", err)
	}
	if len(handle.Ctx.control.ReworkMap()) != 0 {
		t.Fatal("手动恢复应清空按块返工计数")
	}
	if handle.Ctx.control.ReviseRounds("c0002") != 0 {
		t.Fatal("定点修订额度一并清空")
	}
	if handle.Ctx.isUnknownBlocked("c0002") {
		t.Fatal("未知结果标记一并清空")
	}
	if state := handle.RuntimeSnapshot().State; state != agent.JobStateQueued {
		t.Fatalf("恢复后应转 queued，得到 %s", state)
	}
}

// TestResumePrepareRejectsAwaitingConfirmationAndRunning：前置错误文案与 Rust 逐字一致。
func TestResumePrepareRejectsAwaitingConfirmationAndRunning(t *testing.T) {
	service, handle, _ := jobFixture(t, "resume-guards", nil)

	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateAwaitingConfirmation })
	if err := service.resumePrepare(handle, "resumed"); err == nil || err.Error() != "任务正在等待确认，请先确认术语与风格" {
		t.Fatalf("等待确认应拒绝恢复，得到 %v", err)
	}

	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStatePaused })
	handle.Running.Store(true)
	defer handle.Running.Store(false)
	if err := service.resumePrepare(handle, "resumed"); err == nil || err.Error() != "任务正在运行" {
		t.Fatalf("running 应拒绝恢复，得到 %v", err)
	}
}

// TestSkipChunksRejectsNonRefusedAndRunning：跳过只接受「计划内且在被拒清单」的块；
// 运行中不允许改清单。
func TestSkipChunksRejectsNonRefusedAndRunning(t *testing.T) {
	ctxService, handle, scope := jobFixture(t, "skip-chunks", nil)
	seedTranslatePendingJob(handle.Ctx)
	handle.Ctx.blockRefused("c0001", "policy_refusal")

	if err := ctxService.SkipChunks(context.Background(), scope.JobID, []string{"c9999"}); err == nil ||
		!strings.Contains(err.Error(), "不在当前计划中") {
		t.Fatalf("计划外的块应拒绝，得到 %v", err)
	}
	if err := ctxService.SkipChunks(context.Background(), scope.JobID, []string{"c0002"}); err == nil ||
		!strings.Contains(err.Error(), "不在被拒清单中") {
		t.Fatalf("未被拒的块应拒绝，得到 %v", err)
	}
	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.State = agent.JobStateRunning })
	if err := ctxService.SkipChunks(context.Background(), scope.JobID, []string{"c0001"}); err == nil ||
		!strings.Contains(err.Error(), "暂停或需人工处理") {
		t.Fatalf("运行中应拒绝，得到 %v", err)
	}
}

// seedTranslatePendingJob 写入两块：c0001 未翻译、c0002 已译且审查通过，约束已冻结。
func seedTranslatePendingJob(ctx *JobContext) {
	seedForTests(ctx, []seedEntry{
		{chunkID: "c0001", order: 1, source: "こんにちは"},
		{chunkID: "c0002", order: 2, source: "さようなら", translated: "再见", verdict: translate.ReviewVerdictPass},
	})
}

// TestGrantBudgetRejectsOutOfRange：追加额度区间 1 ~ 10000 次。
func TestGrantBudgetRejectsOutOfRange(t *testing.T) {
	service, _, scope := jobFixture(t, "grant-range", nil)
	if _, err := service.GrantBudget(context.Background(), scope.JobID, 0); err == nil ||
		!strings.Contains(err.Error(), "1 ~ 10000") {
		t.Fatalf("下限应拒绝，得到 %v", err)
	}
	if _, err := service.GrantBudget(context.Background(), scope.JobID, 10_001); err == nil ||
		!strings.Contains(err.Error(), "1 ~ 10000") {
		t.Fatalf("上限应拒绝，得到 %v", err)
	}
}

// TestGrantBudgetPersistsManualExtraInMemoryAndOnDisk：内存路径记入 BudgetTracker
// 并持久化 manual_extra；无句柄时直接读改 manifest。
func TestGrantBudgetPersistsManualExtraInMemoryAndOnDisk(t *testing.T) {
	service, handle, scope := jobFixture(t, "grant-memory", nil)
	snapshot, err := service.GrantBudget(context.Background(), scope.JobID, 10)
	if err != nil {
		t.Fatalf("追加成功: %v", err)
	}
	if snapshot.ManualExtra != 10 || snapshot.Limit != 74 {
		t.Fatalf("生效上限应为 64 + 10，得到 %+v", snapshot)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.Attempts.ManualExtra != 10 {
		t.Fatalf("追加要落盘，得到 %d", manifest.Attempts.ManualExtra)
	}

	// 磁盘路径：全新夹具、句柄不在注册表（模拟应用重启后）仍可追加。
	diskService, diskHandle, diskScope := jobFixture(t, "grant-disk", nil)
	diskService.removeHandle(diskScope.JobID)
	before, err := diskHandle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	baseLimit := before.Attempts.Limit
	snapshot, err = diskService.GrantBudget(context.Background(), diskScope.JobID, 5)
	if err != nil {
		t.Fatalf("磁盘路径追加: %v", err)
	}
	if snapshot.ManualExtra != 5 || snapshot.Limit != saturatingAdd32(baseLimit, 5) {
		t.Fatalf("磁盘路径上限应为 base+5，得到 %+v（base=%d）", snapshot, baseLimit)
	}
	persisted, err := diskHandle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if persisted.Attempts.ManualExtra != 5 {
		t.Fatalf("磁盘路径也要落盘，得到 %d", persisted.Attempts.ManualExtra)
	}
	_ = scope
}

// TestCancelOnUnknownJobReturnsError：未知 Job 取消返回错误而不是 panic。
func TestCancelOnUnknownJobReturnsError(t *testing.T) {
	service, _, _ := jobFixture(t, "cancel-unknown", nil)
	if err := service.Cancel(context.Background(), "20260101000000-abcdef"); err == nil {
		t.Fatal("未知 Job 应返回错误")
	}
}

// TestRecoverInterruptedClassifiesUnfinishedStates：排队 / 运行 / 暂停中 / 取消中
// → interrupted 并写入 last_error；终态不动；`.deleting` 目录被清掉。
func TestRecoverInterruptedClassifiesUnfinishedStates(t *testing.T) {
	appPaths := testPaths(t)
	generation := agent.NewCacheGeneration(0)
	service := testService(t, appPaths, testSettings(), generation)
	v2 := filepath.Join(appPaths.DataDir, "translations", "v2", "7")

	type jobSeed struct {
		jobID string
		state agent.JobState
	}
	seeds := []jobSeed{
		{"20260101000000-aaa111", agent.JobStateRunning},
		{"20260101000000-bbb222", agent.JobStatePaused},
	}
	for _, seed := range seeds {
		scope := agent.JobScope{NovelID: 7, JobID: seed.jobID, Generation: generation.Get()}
		store := testFixedStore(t, appPaths, scope)
		if err := store.UpdateManifest(func(manifest *agent.Manifest) { manifest.State = seed.state }); err != nil {
			t.Fatalf("写 manifest: %v", err)
		}
	}
	deletingDir := filepath.Join(v2, "20260101000000-ccc333")
	if err := os.MkdirAll(deletingDir, 0o755); err != nil {
		t.Fatalf("建删除目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(deletingDir, ".deleting"), []byte("1"), 0o644); err != nil {
		t.Fatalf("写删除标记: %v", err)
	}

	recovered, err := service.RecoverInterrupted(context.Background())
	if err != nil {
		t.Fatalf("启动恢复: %v", err)
	}
	if len(recovered) != 1 || recovered[0] != "20260101000000-aaa111" {
		t.Fatalf("只有未结束状态应记为 interrupted，得到 %v", recovered)
	}
	manifest, ok := ReadManifestAt(filepath.Join(v2, "20260101000000-aaa111"))
	if !ok || manifest.State != agent.JobStateInterrupted {
		t.Fatalf("运行中的任务应转 interrupted，得到 %+v", manifest)
	}
	if manifest.LastError == nil || manifest.LastError.Code != "interrupted" {
		t.Fatalf("应写入 interrupted 错误码，得到 %+v", manifest.LastError)
	}
	paused, ok := ReadManifestAt(filepath.Join(v2, "20260101000000-bbb222"))
	if !ok || paused.State != agent.JobStatePaused {
		t.Fatalf("暂停态不应被改动，得到 %+v", paused)
	}
	if _, err := os.Stat(deletingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".deleting 目录应被清掉，err=%v", err)
	}
}

// TestInvalidateCacheBumpsGenerationAndClearsIndex：每次清理递增世代并清空索引。
func TestInvalidateCacheBumpsGenerationAndClearsIndex(t *testing.T) {
	service, _, _ := jobFixture(t, "invalidate", nil)
	start := service.generationRef().Get()
	service.InvalidateCache()
	if got := service.generationRef().Get(); got != start+1 {
		t.Fatalf("世代应 +1，得到 %d", got)
	}
	service.InvalidateCache()
	if got := service.generationRef().Get(); got != start+2 {
		t.Fatalf("世代应再 +1，得到 %d", got)
	}
	if len(service.handles()) != 0 {
		t.Fatal("清理后索引应为空")
	}
}

// TestAwaitingNotificationTextsFollowLanguage：通知文案跟随界面语言，缺标题时
// 回落 `小说 #<id>`，超长标题截断到 80 字符。
func TestAwaitingNotificationTextsFollowLanguage(t *testing.T) {
	title := "测试小说"
	zhTitle, zhBody := awaitingNotificationTexts("zh-CN", &title, 42)
	if zhTitle != "术语与风格待确认" || !strings.Contains(zhBody, "《测试小说》") {
		t.Fatalf("中文文案不符：%q / %q", zhTitle, zhBody)
	}
	enTitle, enBody := awaitingNotificationTexts("en-US", nil, 42)
	if enTitle != "Terminology and style need confirmation" || !strings.Contains(enBody, "novel #42") {
		t.Fatalf("英文回落文案不符：%q / %q", enTitle, enBody)
	}
	jaTitle, jaBody := awaitingNotificationTexts("ja-JP", nil, 42)
	if jaTitle != "用語と文体の確認待ち" || !strings.Contains(jaBody, "小説 #42") {
		t.Fatalf("日文回落文案不符：%q / %q", jaTitle, jaBody)
	}
	long := strings.Repeat("あ", 200)
	_, body := awaitingNotificationTexts("zh-CN", &long, 1)
	if !strings.Contains(body, strings.Repeat("あ", 80)) || strings.Contains(body, strings.Repeat("あ", 81)) {
		t.Fatalf("标题应截断到 80 字符：%d", utf8.RuneCountInString(body))
	}
}

// TestTurnLimitContinuationGateAndMessage：续跑门禁最多 2 次，错误文案带出实际
// 单轮上限与「已落盘」结论。
func TestTurnLimitContinuationGateAndMessage(t *testing.T) {
	if MaxTurnContinuations != 2 {
		t.Fatalf("续跑上限应为 2，得到 %d", MaxTurnContinuations)
	}
	for _, used := range []uint32{0, 1, 2, 3, 127, 128, ^uint32(0)} {
		if CanContinueAfterMaxTurns(used) != (used < 2) {
			t.Errorf("已续跑 %d 次，判定错误", used)
		}
	}
	for _, requested := range []int64{0, 4, 47, 48, 49, 127, 128, 129, 1000} {
		ctx := &JobContext{}
		ctx.settings.TranslationAgentMaxTurns = requested
		if got := ctx.coordinatorRunLimits().MaxTurns; got != uint32(min(128, max(48, requested))) {
			t.Errorf("配置 %d 时主 Agent 轮次 %d", requested, got)
		}
		if got := ctx.runLimits().MaxTurns; got != uint32(min(128, max(4, requested))) {
			t.Errorf("配置 %d 时子 Agent 轮次 %d", requested, got)
		}
	}
	message := turnLimitExhaustedMessage(48, MaxTurnContinuations)
	for _, want := range []string{"已自动续跑 2 次", "48 轮", "落盘"} {
		if !strings.Contains(message, want) {
			t.Fatalf("文案缺少 %q：%s", want, message)
		}
	}
	safe := agent.SafeText(message, 200)
	if !strings.Contains(safe, "已自动续跑 2 次") {
		t.Fatalf("截断后关键信息应保留：%s", safe)
	}
}

// TestContinuationNudgePointsAtNextAction：续跑提示指向磁盘产物推导出的动作，
// 返工优先 revise_draft，额度用尽时追加「不要重复调用」。
func TestContinuationNudgePointsAtNextAction(t *testing.T) {
	settings := testSettings()
	settings.TranslationAgentReworkRounds = 2
	_, handle, _ := jobFixture(t, "nudge-rework", settings)
	seedPlanForContext(t, handle.Ctx)

	nudge := pendingState(handle.Ctx).continuationNudge(handle.Ctx, "上一轮没有推进", false)
	for _, want := range []string{"revise_draft", "dispatch_review", "c0001", "本轮回复必须包含工具调用"} {
		if !strings.Contains(nudge, want) {
			t.Fatalf("提示缺少 %q：%s", want, nudge)
		}
	}
	if strings.Contains(nudge, "额度已用尽") {
		t.Fatalf("额度未用尽时不应提返工上限：%s", nudge)
	}

	handle.Ctx.control.BumpRework("c0001")
	handle.Ctx.control.BumpRework("c0001")
	nudge = pendingState(handle.Ctx).continuationNudge(handle.Ctx, "上一轮没有推进", false)
	if !strings.Contains(nudge, "额度已用尽") || !strings.Contains(nudge, "不要重复调用") {
		t.Fatalf("额度用尽后应给出引导：%s", nudge)
	}
}

// seedUnscannedJob 写入两块计划与块原文，但不写扫描记录（续跑提示应指向
// dispatch_scan）。
func seedUnscannedJob(t *testing.T, ctx *JobContext) {
	t.Helper()
	artifacts := ctx.artifacts
	plan := ChunkPlan{Version: phaseVersions(ctx).PrepareSource}
	for index, chunkID := range []string{"c0001", "c0002"} {
		chunk := testChunk(chunkID, uint32(index+1), "p001-l00"+string(rune('1'+index))+"-s0", "こんにちは")
		if err := artifacts.WriteChunk(&chunk); err != nil {
			t.Fatalf("写入分块: %v", err)
		}
		plan.Entries = append(plan.Entries, PlanEntry{ID: chunkID, Order: uint32(index + 1)})
	}
	if err := writePlan(ctx, plan); err != nil {
		t.Fatalf("写入分块计划: %v", err)
	}
}

// TestContinuationNudgeEmptyTurnRequiresToolCalls：零工具调用轮追加更强要求。
func TestContinuationNudgeEmptyTurnRequiresToolCalls(t *testing.T) {
	_, handle, _ := jobFixture(t, "nudge-empty", nil)
	seedUnscannedJob(t, handle.Ctx)
	nudge := pendingState(handle.Ctx).continuationNudge(handle.Ctx, "上一轮没有产生任何新的磁盘产物", true)
	if !strings.Contains(nudge, "本次回复只允许是工具调用本身") {
		t.Fatalf("空转轮应要求只输出工具调用：%s", nudge)
	}
	if !strings.Contains(nudge, "dispatch_scan") {
		t.Fatalf("未扫描时应指向 dispatch_scan：%s", nudge)
	}
}

// TestMainPromptExposesSnapshotWithoutContent：主提示只含摘要，不携带原文。
func TestMainPromptExposesSnapshotWithoutContent(t *testing.T) {
	_, handle, _ := jobFixture(t, "main-prompt", nil)
	seedPlanForContext(t, handle.Ctx)
	pending, counts := scanPendingAndCounts(handle.Ctx)
	prompt := mainPrompt(handle.Ctx, pending, counts)
	for _, want := range []string{"任务：整篇小说翻译", "目标语言：zh-CN（简体中文）", "已冻结版本 1", "job_status"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("主提示缺少 %q：%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "こんにちは") || strings.Contains(prompt, "さようなら") {
		t.Fatalf("主提示不得携带原文：%s", prompt)
	}
}

// TestProgressSnapshotCountsArtifacts：进度快照按磁盘产物加权（扫描 +1、草稿 +4、
// 审查 +2、冻结 +8、发布 +16），跳过块不计。
func TestProgressSnapshotCountsArtifacts(t *testing.T) {
	_, handle, _ := jobFixture(t, "progress", nil)
	seedPlanForContext(t, handle.Ctx)

	// 两块：扫描 2、草稿 8、审查 4、冻结 8 = 22。
	if got := pendingState(handle.Ctx).progress; got != 22 {
		t.Fatalf("进度快照应为 22，得到 %d", got)
	}
	_ = handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.SkippedChunks = []string{"c0001"}
	})
	// 跳过 c0001：扫描 1、草稿 4、审查 2、冻结 8 = 15。
	if got := pendingState(handle.Ctx).progress; got != 15 {
		t.Fatalf("跳过块不应计入进度，得到 %d", got)
	}
	for _, tc := range []struct {
		phase agent.Phase
		score uint64
	}{
		{agent.PhaseReview, 13}, {agent.PhaseTranslate, 9}, {agent.PhasePrepareConstraints, 0},
	} {
		if _, err := resetPhaseVersions(handle.Ctx, tc.phase); err != nil {
			t.Fatal(err)
		}
		if got := pendingState(handle.Ctx).progress; got != tc.score {
			t.Errorf("阶段 %s 失效后进度 %d，预期 %d", tc.phase, got, tc.score)
		}
	}
}

// TestRecordUsageAccumulatesRuntimeAndManifest：用量同时累计到 runtime 与 manifest。
func TestRecordUsageAccumulatesRuntimeAndManifest(t *testing.T) {
	service, handle, _ := jobFixture(t, "usage", nil)
	service.recordUsage(handle, agent.TokenUsage{Input: 10, Output: 5, Total: 15})
	service.recordUsage(handle, agent.TokenUsage{Input: 1, Output: 1, Total: 2})

	runtime := handle.RuntimeSnapshot()
	if runtime.Usage.Input != 11 || runtime.Usage.Output != 6 || runtime.Usage.Total != 17 {
		t.Fatalf("runtime 用量累计不符：%+v", runtime.Usage)
	}
	manifest, err := handle.Ctx.readManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.Usage.Input != 11 || manifest.Usage.Total != 17 {
		t.Fatalf("manifest 用量累计不符：%+v", manifest.Usage)
	}
}

// TestIncompleteStageLocalizesStuckPhase：按磁盘产物定位卡住阶段（未扫描 / 未冻结 /
// 未翻译 / 未审查）。
func TestIncompleteStageLocalizesStuckPhase(t *testing.T) {
	_, handle, _ := jobFixture(t, "incomplete", nil)
	ctx := handle.Ctx
	entries := []seedEntry{
		{chunkID: "c0001", order: 1, source: "甲"},
		{chunkID: "c0002", order: 2, source: "乙"},
		{chunkID: "c0003", order: 3, source: "丙", translated: "丙译"},
	}
	seedForTests(ctx, entries)
	for mask := range 8 {
		refused := make(map[string]string)
		for i, entry := range entries {
			if mask&(1<<i) != 0 {
				refused[entry.chunkID] = "policy_refusal"
			}
		}
		ctx.restoreRefused(refused)
		code, phase, message := incompleteStage(ctx)
		want := "incomplete_translate"
		// 两个待译块都被拒才需要人工介入。已译块的旧标记不能干扰判定。
		if mask&3 == 3 {
			want = "content_refused"
			if !strings.Contains(message, "c0001") || !strings.Contains(message, "c0002") || !strings.Contains(message, "跳过") {
				t.Fatalf("未列明待处理块和处理方式：%s", message)
			}
		}
		if code != want || phase != agent.PhaseTranslate {
			t.Errorf("拒绝集合 %03b，得到 %s / %s，期望 %s", mask, code, phase, want)
		}
	}
}

// TestIncompleteStageReportsReworkExhausted：返工额度用尽时错误码与阶段反映真实
// 卡点（rework_exhausted → review）。
func TestIncompleteStageReportsReworkExhausted(t *testing.T) {
	settings := testSettings()
	settings.TranslationAgentReworkRounds = 0
	_, handle, _ := jobFixture(t, "incomplete-rw", settings)
	seedPlanForContext(t, handle.Ctx)

	code, phase, message := incompleteStage(handle.Ctx)
	if code != "rework_exhausted" || phase != agent.PhaseReview {
		t.Fatalf("应返回 rework_exhausted / review，得到 %s / %s", code, phase)
	}
	if !strings.Contains(message, "返工额度已用尽") {
		t.Fatalf("文案应说明额度用尽：%s", message)
	}
}

// TestIncompleteStagePrefersIncompleteReviewWhileQuotaRemains：额度仍在时返回笼统的
// incomplete_review，不误报额度耗尽。
func TestIncompleteStagePrefersIncompleteReviewWhileQuotaRemains(t *testing.T) {
	settings := testSettings()
	settings.TranslationAgentReworkRounds = 2
	_, handle, _ := jobFixture(t, "incomplete-review", settings)
	seedPlanForContext(t, handle.Ctx)

	code, phase, message := incompleteStage(handle.Ctx)
	if code != "incomplete_review" || phase != agent.PhaseReview {
		t.Fatalf("应返回 incomplete_review，得到 %s / %s", code, phase)
	}
	if !strings.Contains(message, "未通过审查") {
		t.Fatalf("文案应说明审查未通过：%s", message)
	}
}

// TestSkippedChunksLeavePendingListsAndCountAsSkipped：跳过块不进待办分类，单列计数。
func TestSkippedChunksLeavePendingListsAndCountAsSkipped(t *testing.T) {
	_, handle, _ := jobFixture(t, "skipped-pending", nil)
	seedTranslatePendingJob(handle.Ctx)
	_ = handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.SkippedChunks = []string{"c0001"}
	})

	pending := pendingState(handle.Ctx)
	if len(pending.PendingTranslate) != 0 || len(pending.PendingScan) != 0 {
		t.Fatalf("跳过块不应进入待办：%+v", pending)
	}
	counts := computeCounts(handle.Ctx)
	if counts.Skipped != 1 || counts.Translated != 1 {
		t.Fatalf("跳过块应单列计数：%+v", counts)
	}
	code, _, _ := incompleteStage(handle.Ctx)
	if code == "incomplete_translate" {
		t.Fatalf("跳过块不应让定位卡在翻译阶段：%s", code)
	}
}

// TestVerifyCompleteRequiresFullChain：完成判据要求草稿 + 审查（版本匹配且 pass）
// + 整体复核 + 合并 + 结果 Complete。
func TestVerifyCompleteRequiresFullChain(t *testing.T) {
	service, handle, _ := jobFixture(t, "verify", nil)
	seedPlanForContext(t, handle.Ctx)
	if service.verifyComplete(handle.Ctx) {
		t.Fatal("缺整体复核与结果时不得判完成")
	}
	artifacts := handle.Ctx.artifacts
	if err := artifacts.WriteGlobalReview(&translate.GlobalReview{Passed: true}); err != nil {
		t.Fatalf("写整体复核: %v", err)
	}
	if service.verifyComplete(handle.Ctx) {
		t.Fatal("缺正式结果时不得判完成")
	}
}

// TestExportFormatsNormalization：导出格式归一化（大小写不敏感、md/markdown 同义、
// 去重、未知格式忽略）。
func TestExportFormatsNormalization(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"TXT", "Markdown", "md", "epub", "pdf"}, "txt,md,epub"},
		{[]string{"md", "txt", "md"}, "md,txt"},
		{[]string{"pdf"}, ""},
	}
	for _, test := range cases {
		if got := strings.Join(normalizeExportFormats(test.in), ","); got != test.want {
			t.Fatalf("%v 归一化为 %q，期望 %q", test.in, got, test.want)
		}
	}
}

// TestSameTargetLanguageMatchesScript：原文语言与目标语言的一致性判定（拉丁只匹配
// en；中文按简繁用字区分）。
func TestSameTargetLanguageMatchesScript(t *testing.T) {
	japanese := detectLanguage("これは日本語のテキストです。")
	if japanese.kind != sourceJapanese || !sameTargetLanguage(japanese, "ja") {
		t.Fatalf("假名主导应判日文：%+v", japanese)
	}
	simplified := detectLanguage("这是一个简体中文的测试文本，我们说话时会有很多汉字。")
	if simplified.kind != sourceChinese || simplified.traditional {
		t.Fatalf("简体文本不应判繁体：%+v", simplified)
	}
	if !sameTargetLanguage(simplified, "zh-CN") || sameTargetLanguage(simplified, "zh-TW") {
		t.Fatal("简体只匹配 zh-CN")
	}
	latin := detectLanguage("This is a plain English paragraph for detection.")
	if latin.kind != sourceLatin || !sameTargetLanguage(latin, "en") || sameTargetLanguage(latin, "fr") {
		t.Fatal("拉丁文字只匹配 en")
	}
	if sameTargetLanguage(detectLanguage(""), "zh-CN") {
		t.Fatal("空文本不应判为已是目标语言")
	}
}

// TestLanguageNameAndCodeRoundTrip：code ↔ 语言名往返一致；未知 code 原样返回。
func TestLanguageNameAndCodeRoundTrip(t *testing.T) {
	if languageName("zh-CN") != "简体中文" || languageName("xx") != "xx" {
		t.Fatal("语言名映射不符")
	}
	if languageCode(detectLanguage("これは日本語")) != "ja" ||
		languageCode(detectLanguage("")) != "unknown" {
		t.Fatal("语言码映射不符")
	}
}

// TestSettingsSnapshotJSONRoundTrip：设置快照保留恢复所需的模型参数与运行参数。
func TestSettingsSnapshotJSONRoundTrip(t *testing.T) {
	settings := testSettings()
	model := ModelConfig{Format: "chat_completions", Model: "mock", TimeoutSeconds: 120, IdleTimeoutSeconds: 30}
	raw := settingsSnapshotJSON(settings, "zh-CN", model)
	text := string(raw)
	for _, want := range []string{`"target_language":"zh-CN"`, `"model":"mock"`, `"timeout_seconds":120`, `"idle_timeout_seconds":30`, `"call_budget"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("设置快照缺少 %q：%s", want, text)
		}
	}
	if strings.Contains(text, "key") {
		t.Fatalf("设置快照不得包含凭据字段：%s", text)
	}
}
