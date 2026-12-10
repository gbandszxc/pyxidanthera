// 派发规划与块级判定的行为测试。
//
// 覆盖 Rust `translation/tools.rs` 中属于本单元、保护关键行为的用例：
//   - `chunk_gate_shares_one_completion_rule`（完成度判定的四种组合）；
//   - `rework_quota_is_per_chunk_and_does_not_block_other_chunks`（返工额度按块
//     计费、块级隔离，额度用尽只拒该块）；
//   - `review_dispatch_never_consumes_rework_quota`；
//   - `plan_dispatch_short_circuits_skipped_and_refused_chunks`；
//   - `list_args_deduplicate_ids_preserving_order` 的规划去重部分；
//   - `failure_summary_parser_extracts_reason_and_detail`；
//   - `refusal_reason_markers_are_recognized_case_insensitively`；
//   - `classify_run_error_maps_refusal_to_content_refused`。
//
// 夹具一律使用临时目录与临时数据库，不读写用户真实数据。
package translation

import (
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// seedGatedChunk 写入块原文，并按需写入草稿 / 审查结论与当前版本戳。
//
// draftVersion=0 表示没有草稿；verdict 为空串表示没有审查结论。写入成功后
// 计划缓存与磁盘一致（seedChunk 落盘计划）。
func seedGatedChunk(t *testing.T, ctx *JobContext, chunkID string, draftVersion uint64, needsRepair bool, verdict string) {
	t.Helper()
	chunk := testChunk(chunkID, 1, "p001-l001-s0", "こんにちは")
	if err := ctx.artifacts().WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	versions := phaseVersions(ctx)
	if draftVersion == 0 {
		return
	}
	draft := testDraft(chunkID, draftVersion, false, needsRepair)
	if err := ctx.artifacts().WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿: %v", err)
	}
	stamp(ctx, "draft", chunkID, versions.Translate)
	if verdict == "" {
		return
	}
	review := testReview(chunkID, draftVersion, verdict)
	if err := ctx.artifacts().WriteReview(&review); err != nil {
		t.Fatalf("写入审查: %v", err)
	}
	stamp(ctx, "review", chunkID, versions.Review)
}

// newDispatchFixture 构造带计划缓存的 JobContext（派发规划只读产物与设置）。
func newDispatchFixture(t *testing.T) *JobContext {
	t.Helper()
	ctx := newToolFixture(t)
	ctx.planCache = &planCache{}
	// 派发会真正调用 agent.Run：调度器、调用预算与上下文预算都要求非空依赖
	// （生产由服务装配；零值 BudgetConfig 会让压缩器阈值退化为 0）。
	ctx.scheduler = agent.NewScheduler(agent.DefaultRuntimeConfig())
	ctx.budget = agent.NewBudgetTracker(64)
	// 派发测试只聚焦块语义：把上下文窗口放大到不会触发自动压缩，避免假模型
	// 的脚本被摘要请求提前消耗（压缩本身由 compaction 单测覆盖）。
	ctx.budgetConfig = agent.DefaultBudgetConfig()
	ctx.budgetConfig.ContextWindow = 1_000_000
	ctx.budgetConfig.CompactPct = 90
	return ctx
}

// writePlanFor 把块 ID 写入分块计划并同步缓存。
func writePlanFor(t *testing.T, ctx *JobContext, chunkIDs ...string) {
	t.Helper()
	versions := phaseVersions(ctx)
	plan := ChunkPlan{Version: versions.PrepareSource}
	for index, id := range chunkIDs {
		order := uint32(index + 1)
		plan.Entries = append(plan.Entries, PlanEntry{ID: id, Order: order, Depth: 0})
	}
	if err := writePlan(ctx, plan); err != nil {
		t.Fatalf("写入计划: %v", err)
	}
}

// TestChunkGateSharesOneCompletionRule 迁移自 Rust
// `chunk_gate_shares_one_completion_rule`：四种组合分别判定完成、需返工与失效，
// 防止「工具认为已完成、收尾却判未完成」的口径漂移。
func TestChunkGateSharesOneCompletionRule(t *testing.T) {
	chunk := testChunk("c0001", 1, "p001-l001-s0", "こんにちは")
	pass := testReview("c0001", 1, "pass")
	needsFix := testReview("c0001", 1, "needs_fix")

	t.Run("通过", func(t *testing.T) {
		draft := testDraft("c0001", 1, true, false)
		gate := translate.GateFrom(&chunk, &draft, true, &pass, true, new("zh-CN"), nil)
		if !gate.DraftValid || !gate.ReviewPass || gate.NeedsRework {
			t.Fatalf("完成判定错误: %+v", gate)
		}
	})
	t.Run("审查 needs_fix 触发返工但草稿仍有效", func(t *testing.T) {
		draft := testDraft("c0001", 1, true, false)
		gate := translate.GateFrom(&chunk, &draft, true, &needsFix, true, new("zh-CN"), nil)
		if !gate.DraftValid || gate.ReviewPass || !gate.NeedsRework {
			t.Fatalf("needs_fix 判定错误: %+v", gate)
		}
	})
	t.Run("草稿 needs_repair 仍是有效草稿", func(t *testing.T) {
		draft := testDraft("c0001", 1, false, true)
		gate := translate.GateFrom(&chunk, &draft, true, &pass, true, new("zh-CN"), nil)
		if !gate.DraftValid || !gate.NeedsRework {
			t.Fatalf("needs_repair 判定错误: %+v", gate)
		}
	})
	t.Run("版本戳失效则既不通过也不返工", func(t *testing.T) {
		draft := testDraft("c0001", 1, true, false)
		gate := translate.GateFrom(&chunk, &draft, false, &needsFix, false, new("zh-CN"), nil)
		if gate.DraftValid || gate.ReviewPass || gate.NeedsRework {
			t.Fatalf("失效戳判定错误: %+v", gate)
		}
	})
	t.Run("旧审查结论不阻塞新草稿", func(t *testing.T) {
		revised := testDraft("c0001", 2, false, false)
		gate := translate.GateFrom(&chunk, &revised, true, &needsFix, true, new("zh-CN"), nil)
		if !gate.DraftValid || gate.NeedsRework || gate.ReviewPass {
			t.Fatalf("旧结论干扰了新草稿: %+v", gate)
		}
	})
}

// TestChunkGateReadsPhaseVersionsAndTargetLanguage 用真实产物验证 chunkGate 的
// 磁盘读取与版本戳口径：草稿 / 审查齐全时通过，戳被 reset 后失效。
func TestChunkGateReadsPhaseVersionsAndTargetLanguage(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	seedGatedChunk(t, ctx, "c0001", 1, false, "pass")

	versions := phaseVersions(ctx)
	gate := chunkGate(ctx, "c0001", &versions)
	if !gate.DraftValid || !gate.ReviewPass {
		t.Fatalf("齐全产物应判定完成: %+v", gate)
	}

	// translate 阶段版本递增：草稿戳失效，完成判定随之失效。
	resetPhaseVersions(ctx, agent.PhaseTranslate)
	stale := phaseVersions(ctx)
	gate = chunkGate(ctx, "c0001", &stale)
	if gate.DraftValid {
		t.Fatalf("版本递增后草稿不应有效: %+v", gate)
	}
}

// TestReworkQuotaIsPerChunkAndDoesNotBlockOtherChunks 迁移自 Rust
// `rework_quota_is_per_chunk_and_does_not_block_other_chunks`：额度 1 时 c0001
// 第一次返工可派发、第二次用尽；首次翻译的 c0002 不受限；拒绝时不再记账。
func TestReworkQuotaIsPerChunkAndDoesNotBlockOtherChunks(t *testing.T) {
	ctx := newDispatchFixture(t)
	ctx.settings.TranslationAgentReworkRounds = 1
	writePlanFor(t, ctx, "c0001", "c0002")
	// c0001 需返工（needs_fix）；c0002 是首次翻译（无草稿）。
	seedGatedChunk(t, ctx, "c0001", 1, false, "needs_fix")
	other := testChunk("c0002", 2, "p002-l000-s0", "さようなら")
	if err := ctx.artifacts().WriteChunk(&other); err != nil {
		t.Fatalf("写入 c0002: %v", err)
	}
	versions := phaseVersions(ctx)

	planned, _, used, cap, exhausted, err := planDispatch(ctx, DispatchTranslate, []string{"c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if cap != 1 {
		t.Fatalf("额度应为 1，实际 %d", cap)
	}
	if len(planned) != 1 || planned[0] != "c0001" {
		t.Fatalf("首轮返工应派发 c0001: %+v", planned)
	}
	if len(used) != 1 || used[0] != "c0001" {
		t.Fatalf("首轮应消耗 c0001 的额度: %+v", used)
	}
	if len(exhausted) != 0 {
		t.Fatalf("首轮不应有耗尽块: %+v", exhausted)
	}
	if rounds := ctx.control.ReworkRounds("c0001"); rounds != 1 {
		t.Fatalf("c0001 已用轮次应为 1，实际 %d", rounds)
	}

	planned, outcomes, _, _, exhausted, err := planDispatch(ctx, DispatchTranslate, []string{"c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 0 {
		t.Fatalf("额度用尽不应再请求模型: %+v", planned)
	}
	if len(exhausted) != 1 || exhausted[0] != "c0001" {
		t.Fatalf("应报 c0001 额度用尽: %+v", exhausted)
	}
	if outcomeStatus(outcomes, "c0001") != "rework_limit" {
		t.Fatalf("块结果应为 rework_limit: %+v", outcomes)
	}

	// 同批 B 块（首次翻译）仍可派发：块级隔离，且拒绝时不增加 A 的记账。
	planned, outcomes, _, _, exhausted, err = planDispatch(ctx, DispatchTranslate, []string{"c0001", "c0002"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 1 || planned[0] != "c0002" {
		t.Fatalf("只有 c0002 应派发: %+v", planned)
	}
	if len(exhausted) != 1 || exhausted[0] != "c0001" {
		t.Fatalf("只有 c0001 应报额度用尽: %+v", exhausted)
	}
	if rounds := ctx.control.ReworkRounds("c0001"); rounds != 1 {
		t.Fatalf("拒绝时不再记账: %d", rounds)
	}
	if rounds := ctx.control.ReworkRounds("c0002"); rounds != 0 {
		t.Fatalf("首次翻译不消耗额度: %d", rounds)
	}
	_ = outcomes
}

// outcomeStatus 返回某块在规划结果中的状态；不存在返回空串（测试辅助）。
func outcomeStatus(outcomes []ChunkOutcome, chunkID string) string {
	for _, outcome := range outcomes {
		if outcome.ChunkID == chunkID {
			return outcome.Status
		}
	}
	return ""
}

// TestReviewDispatchNeverConsumesReworkQuota 迁移自 Rust
// `review_dispatch_never_consumes_rework_quota`：只有草稿、没有审查结论时审查
// 需要派发，但不消耗返工额度。
func TestReviewDispatchNeverConsumesReworkQuota(t *testing.T) {
	ctx := newDispatchFixture(t)
	ctx.settings.TranslationAgentReworkRounds = 0
	writePlanFor(t, ctx, "c0001")
	seedGatedChunk(t, ctx, "c0001", 1, false, "")
	versions := phaseVersions(ctx)

	planned, _, used, _, _, err := planDispatch(ctx, DispatchReview, []string{"c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 1 || planned[0] != "c0001" {
		t.Fatalf("缺审查结论应派发: %+v", planned)
	}
	if len(used) != 0 {
		t.Fatalf("审查不消耗返工额度: %+v", used)
	}
	if rounds := ctx.control.ReworkRounds("c0001"); rounds != 0 {
		t.Fatalf("审查不应记返工轮次: %d", rounds)
	}
}

// TestPlanDispatchShortCircuitsSkippedAndRefusedChunks 迁移自 Rust
// `plan_dispatch_short_circuits_skipped_and_refused_chunks`：跳过 / 被拒块在
// 请求模型之前短路，翻译与审查派发一致。
func TestPlanDispatchShortCircuitsSkippedAndRefusedChunks(t *testing.T) {
	ctx := newDispatchFixture(t)
	ctx.settings.TranslationAgentReworkRounds = 5
	writePlanFor(t, ctx, "c0001", "c0002")
	seedGatedChunk(t, ctx, "c0001", 1, false, "pass")
	second := testChunk("c0002", 2, "p002-l000-s0", "さようなら")
	if err := ctx.artifacts().WriteChunk(&second); err != nil {
		t.Fatalf("写入 c0002: %v", err)
	}
	ctx.blockRefused("c0001", "policy_refusal")
	_ = ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.SkippedChunks = append(manifest.SkippedChunks, "c0002")
	})
	versions := phaseVersions(ctx)

	for _, kind := range []DispatchKind{DispatchTranslate, DispatchReview} {
		planned, outcomes, _, _, _, err := planDispatch(ctx, kind, []string{"c0001", "c0002"}, &versions)
		if err != nil {
			t.Fatalf("派发 %v 规划失败: %v", kind, err)
		}
		if len(planned) != 0 {
			t.Fatalf("跳过 / 被拒块不请求模型（kind=%v）: %+v", kind, planned)
		}
		if status := outcomeStatus(outcomes, "c0001"); status != "content_refused" {
			t.Fatalf("c0001 应为 content_refused，实际 %q", status)
		}
		if status := outcomeStatus(outcomes, "c0002"); status != "skipped" {
			t.Fatalf("c0002 应为 skipped，实际 %q", status)
		}
	}
}

// TestPlanDispatchDeduplicatesIDs 迁移自 Rust
// `list_args_deduplicate_ids_preserving_order` 的规划部分：同一批里同一块只规划
// 一次，避免双倍 token 与草稿版本读改写竞争。
func TestPlanDispatchDeduplicatesIDs(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	// 无草稿与审查结论：翻译派发必须请求模型；重复 ID 不应规划两次。
	chunk := testChunk("c0001", 1, "p001-l001-s0", "こんにちは")
	if err := ctx.artifacts().WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	frozenConstraints(t, ctx)
	versions := phaseVersions(ctx)
	planned, _, _, _, _, err := planDispatch(ctx, DispatchTranslate, []string{"c0001", "c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 1 {
		t.Fatalf("重复 ID 只规划一次: %+v", planned)
	}
}

// TestFailureSummaryParserExtractsReasonAndDetail 迁移自 Rust
// `failure_summary_parser_extracts_reason_and_detail`：键前缀边界、detail 截断
// 与缺 reason 行的处理都必须逐字一致（ADR 0043 依赖它识别拒绝）。
func TestFailureSummaryParserExtractsReasonAndDetail(t *testing.T) {
	reason, detail, ok := parseFailureSummary("chunk_id=c0001 status=failed reason=policy_refusal detail=无法处理该块")
	if !ok || reason != "policy_refusal" || detail != "无法处理该块" {
		t.Fatalf("标准行解析错误: %q %q %v", reason, detail, ok)
	}

	reason, detail, ok = parseFailureSummary("status=failed reason=violates_policy detail=内容 与 政策 冲突")
	if !ok || reason != "violates_policy" || detail != "内容 与 政策 冲突" {
		t.Fatalf("detail 含空白应到行尾: %q %q %v", reason, detail, ok)
	}

	_, detail, ok = parseFailureSummary("status=failed reason=x detail=说明 chunk_id=c0002")
	if !ok || detail != "说明" {
		t.Fatalf("detail 应在下一个键 token 处截断: %q", detail)
	}

	reason, _, ok = parseFailureSummary("status=failed sub_reason=ignored reason=real")
	if !ok || reason != "real" {
		t.Fatalf("sub_reason= 不得冒充 reason=: %q", reason)
	}

	if _, _, ok := parseFailureSummary("status=failed detail=无原因"); ok {
		t.Fatal("缺 reason 键的行不是失败摘要")
	}
	if _, _, ok := parseFailureSummary("一切正常 chunk_id=c0001"); ok {
		t.Fatal("没有摘要行应返回 false")
	}

	long := testRepeatRune('长', 260)
	_, detail, ok = parseFailureSummary("status=failed reason=x detail=" + long)
	if !ok {
		t.Fatal("超长 detail 仍应解析")
	}
	if count := len([]rune(detail)); count != 201 {
		t.Fatalf("detail 应截断到 200 字 + 省略号，实际 %d", count)
	}
}

// testRepeatRune 重复构造字符（避免引入 strings 只为一处）。
func testRepeatRune(ch rune, count int) string {
	buffer := make([]rune, count)
	for index := range buffer {
		buffer[index] = ch
	}
	return string(buffer)
}

// TestRefusalReasonMarkersAreRecognizedCaseInsensitively 迁移自 Rust
// `refusal_reason_markers_are_recognized_case_insensitively`。
func TestRefusalReasonMarkersAreRecognizedCaseInsensitively(t *testing.T) {
	for _, reason := range []string{
		"policy_refusal", "PROHIBITED_CONTENT", "content_policy", "safety_block",
		"refused_by_model", "违规内容", "内容政策",
	} {
		if !reasonIndicatesRefusal(reason) {
			t.Errorf("应识别 %s", reason)
		}
	}
	for _, reason := range []string{"constraint_conflict", "unknown_segment", "内部错误"} {
		if reasonIndicatesRefusal(reason) {
			t.Errorf("不应识别 %s", reason)
		}
	}
}

// TestClassifyRunErrorMapsRefusalToContentRefused 迁移自 Rust
// `classify_run_error_maps_refusal_to_content_refused`，并补齐其余种类的映射。
func TestClassifyRunErrorMapsRefusalToContentRefused(t *testing.T) {
	refused := &agent.RunError{Kind: agent.RunErrorKindRefused, Reason: "policy_refusal", Message: "无法处理"}
	if class := classifyRunError(refused); class != llm.FailureContentRefused {
		t.Fatalf("拒绝应映射为 content_refused，实际 %s", class)
	}
	if code := refused.Code(); code != "content_refused" {
		t.Fatalf("错误码应为 content_refused，实际 %s", code)
	}
	reason, message, ok := refused.Refusal()
	if !ok || reason != "policy_refusal" || message != "无法处理" {
		t.Fatalf("拒绝详情错误: %q %q %v", reason, message, ok)
	}

	cases := []struct {
		kind  agent.RunErrorKind
		class llm.FailureClass
	}{
		{agent.RunErrorKindCancelled, llm.FailurePermanent},
		{agent.RunErrorKindBudgetExceeded, llm.FailurePermanent},
		{agent.RunErrorKindInternal, llm.FailurePermanent},
		{agent.RunErrorKindNoProgress, llm.FailureInvalidToolArgs},
		{agent.RunErrorKindMaxTurns, llm.FailureInvalidToolArgs},
		{agent.RunErrorKindInvalidToolArgs, llm.FailureInvalidToolArgs},
		{agent.RunErrorKindInputTooLarge, llm.FailureInputTooLarge},
		{agent.RunErrorKindCompactionFailed, llm.FailureRetryable},
	}
	for _, testCase := range cases {
		err := &agent.RunError{Kind: testCase.kind}
		if class := classifyRunError(err); class != testCase.class {
			t.Errorf("%s 应映射为 %s，实际 %s", testCase.kind, testCase.class, class)
		}
	}
	provider := &agent.RunError{Kind: agent.RunErrorKindProvider, Class: llm.FailureRetryable}
	if class := classifyRunError(provider); class != llm.FailureRetryable {
		t.Fatalf("provider 应透传分类，实际 %s", class)
	}
}

// TestRetryPolicyAndTerminalStatusFollowSettings 覆盖重试策略的设置收敛与终态
// 判定：设置越界钳制、取消优先于暂停。
func TestRetryPolicyAndTerminalStatusFollowSettings(t *testing.T) {
	ctx := newDispatchFixture(t)
	ctx.settings.TranslationAgentRetryLimit = 99
	ctx.settings.TranslationAgentBackoffBaseMS = 0
	ctx.settings.TranslationAgentBackoffMaxSeconds = 1
	policy := retryPolicy(ctx)
	if policy.Retries != 5 {
		t.Fatalf("重试次数应收敛到 5，实际 %d", policy.Retries)
	}
	if policy.BaseMS != 1 {
		t.Fatalf("退避基线应收敛到 1ms，实际 %d", policy.BaseMS)
	}
	if policy.MaxMS != 10_000 {
		t.Fatalf("退避上限应收敛到 10s，实际 %d", policy.MaxMS)
	}
	if policy.Allows(4) != true || policy.Allows(5) != false {
		t.Fatal("Allows 边界错误")
	}

	if status := terminalStatus(ctx); status != "paused" {
		t.Fatalf("未取消时应为 paused，实际 %s", status)
	}
	ctx.control.Cancel()
	if status := terminalStatus(ctx); status != "cancelled" {
		t.Fatalf("取消后应为 cancelled，实际 %s", status)
	}
}

// TestReworkLimitClampsSettings 确认返工额度收敛到 0~5。
func TestReworkLimitClampsSettings(t *testing.T) {
	ctx := newDispatchFixture(t)
	for _, testCase := range []struct{ setting, want int64 }{
		{-3, 0}, {0, 0}, {3, 3}, {9, 5},
	} {
		ctx.settings.TranslationAgentReworkRounds = testCase.setting
		if got := reworkLimit(ctx); got != uint32(testCase.want) {
			t.Errorf("设置 %d 应得到额度 %d，实际 %d", testCase.setting, testCase.want, got)
		}
	}
}

// TestPlanDispatchReusesValidArtifacts 覆盖三种派发的复用短路：有效草稿 + 通过
// 审查时翻译与审查都不请求模型，有效扫描 + 版本戳时扫描也不请求模型。
func TestPlanDispatchReusesValidArtifacts(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	seedGatedChunk(t, ctx, "c0001", 1, false, "pass")
	versions := phaseVersions(ctx)

	var scanOutcomes []ChunkOutcome
	for _, kind := range []DispatchKind{DispatchTranslate, DispatchReview} {
		planned, outcomes, _, _, _, err := planDispatch(ctx, kind, []string{"c0001"}, &versions)
		if err != nil {
			t.Fatalf("规划失败: %v", err)
		}
		if len(planned) != 0 {
			t.Fatalf("有效产物应复用而不派发（kind=%v）: %+v", kind, planned)
		}
		if len(outcomes) != 1 || !outcomes[0].Reused || outcomes[0].Status != "ok" {
			t.Fatalf("复用结果形状错误（kind=%v）: %+v", kind, outcomes)
		}
		scanOutcomes = outcomes
	}

	// 扫描：没有扫描产物时派发；写入扫描记录并打戳后复用。
	planned, _, _, _, _, err := planDispatch(ctx, DispatchScan, []string{"c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 1 {
		t.Fatalf("缺扫描产物应派发: %+v", planned)
	}
	note := translate.ScanNote{ChunkID: "c0001", Confidence: translate.ConfidenceHigh, Terms: []translate.AgentTerm{}, Style: "", Notes: ""}
	if err := writeScan(ctx, &note); err != nil {
		t.Fatalf("写入扫描: %v", err)
	}
	stamp(ctx, "scan", "c0001", versions.PrepareConstraints)
	planned, scanOutcomes, _, _, _, err = planDispatch(ctx, DispatchScan, []string{"c0001"}, &versions)
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	if len(planned) != 0 || len(scanOutcomes) != 1 || !scanOutcomes[0].Reused {
		t.Fatalf("有效扫描应复用: planned=%+v outcomes=%+v", planned, scanOutcomes)
	}
}

// TestDispatchImplRejectsUnknownChunkAndUnfrozenTranslate 覆盖派发入口的前置
// 校验：未知块整批拒绝、翻译必须在冻结之后。
func TestDispatchImplRejectsUnknownChunkAndUnfrozenTranslate(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	seedGatedChunk(t, ctx, "c0001", 1, false, "pass")

	if _, err := dispatchImpl(t.Context(), ctx, DispatchTranslate, []string{"c9999"}); err == nil {
		t.Fatal("未知块应报错")
	} else if code := toolErrorCodeForTest(t, err); code != "unknown_chunk" {
		t.Fatalf("错误码应为 unknown_chunk，实际 %s", code)
	}

	// 未冻结约束：翻译派发被拒绝（扫描不受此限）。
	if _, err := dispatchImpl(t.Context(), ctx, DispatchTranslate, []string{"c0001"}); err == nil {
		t.Fatal("未冻结时翻译派发应被拒绝")
	} else if code := toolErrorCodeForTest(t, err); code != "constraints_not_frozen" {
		t.Fatalf("错误码应为 constraints_not_frozen，实际 %s", code)
	}
}

// toolErrorCodeForTest 返回结构化工具错误的错误码（测试辅助）。
func toolErrorCodeForTest(t *testing.T, err error) string {
	t.Helper()
	payload := toolErrorPayload(t, err)
	inner, _ := payload["error"].(map[string]any)
	code, _ := inner["code"].(string)
	return code
}

// TestDispatchImplSkipsWhenCancelledOrAwaitingConfirmation 覆盖派发前不产生副
// 作用的短路：取消与等待确认。
func TestDispatchImplSkipsWhenCancelledOrAwaitingConfirmation(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	seedGatedChunk(t, ctx, "c0001", 0, false, "")

	ctx.control.SetAwaitingConfirmation(true)
	text, err := dispatchImpl(t.Context(), ctx, DispatchScan, []string{"c0001"})
	if err != nil {
		t.Fatalf("等待确认不应报错: %v", err)
	}
	payload := decodeToolResult(t, text)
	if payload["status"] != "awaiting_confirmation" {
		t.Fatalf("状态应为 awaiting_confirmation: %v", payload["status"])
	}

	ctx.control.SetAwaitingConfirmation(false)
	ctx.control.Cancel()
	text, err = dispatchImpl(t.Context(), ctx, DispatchScan, []string{"c0001"})
	if err != nil {
		t.Fatalf("取消不应报错: %v", err)
	}
	payload = decodeToolResult(t, text)
	if payload["status"] != "cancelled" {
		t.Fatalf("状态应为 cancelled: %v", payload["status"])
	}
}

// TestChunkCurrentWorkUsesFirstSegmentPage 覆盖预览归属：页码取本块首个片段的
// 页号，块 ID 直接使用。
func TestChunkCurrentWorkUsesFirstSegmentPage(t *testing.T) {
	chunk := testChunk("c0007", 7, "p012-l003-s1", "テスト")
	current := chunkCurrentWork(&chunk, agent.RoleTranslator)
	if current.Page == nil || *current.Page != 12 {
		t.Fatalf("页码应为 12: %+v", current.Page)
	}
	if current.ChunkID == nil || *current.ChunkID != "c0007" {
		t.Fatalf("块 ID 应为 c0007: %+v", current.ChunkID)
	}
	if current.Role != agent.RoleTranslator {
		t.Fatalf("角色错误: %s", current.Role)
	}
}
