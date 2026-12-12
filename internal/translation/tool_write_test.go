// 写类工具的行为测试：扫描提交、约束冻结、合并、发布、状态与阶段重置。
//
// 夹具用真实临时目录 + `agent.CreateJobStore`，与生产同一条路径（原子写、版本
// 戳、manifest 读改写）；断言只看工具可观察到的产物与结构化错误，不镜像内部
// 实现。
package translation

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// newToolFixture 构造一个指向临时 Job 的最小上下文（不触网、不碰真实数据目录）。
func newToolFixture(t *testing.T) *JobContext {
	t.Helper()
	appPaths := testPaths(t)
	scope := testJobScope("toolswrite")
	store := testFixedStore(t, appPaths, scope)
	return testJobContext(t, appPaths, testSettings(), scope, store)
}

// seedChunk 写入一个块并登记进计划；返回块 ID。
func seedChunk(t *testing.T, ctx *JobContext, chunkID string, order uint32, segments ...translate.SourceSegment) {
	t.Helper()
	chars := 0
	for _, segment := range segments {
		chars += len([]rune(segment.Text))
	}
	chunk := translate.Chunk{
		ID:       chunkID,
		Order:    order,
		Segments: segments,
		Chars:    uint32(chars),
	}
	if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块失败：%v", err)
	}
	plan, _ := readPlan(ctx)
	plan.Entries = append(plan.Entries, PlanEntry{ID: chunkID, Order: order, Depth: 0})
	if err := writePlan(ctx, plan); err != nil {
		t.Fatalf("写入计划失败：%v", err)
	}
}

func TestConstraintResetAllowsRescanAndKeepsTerms(t *testing.T) {
	for _, phase := range []agent.Phase{agent.PhasePrepareSource, agent.PhasePrepareConstraints, agent.PhaseTranslate, agent.PhaseReview, agent.PhaseGlobalReview} {
		ctx := newToolFixture(t)
		const id = "c0001"
		seedForTests(ctx, []seedEntry{{chunkID: id, order: 1, source: "東京"}})
		locked := translate.AgentTerm{SourceTerm: "東京", LockedTranslation: "东京", TermType: "place"}
		if err := ctx.artifacts.WriteConstraints(&translate.Constraints{Frozen: true, Version: 1, Terms: []translate.AgentTerm{locked}}); err != nil {
			t.Fatal(err)
		}
		before := phaseVersions(ctx)
		if !pendingState(ctx).ConstraintsFrozen {
			t.Fatal("初始冻结值不可用")
		}
		for _, alternatives := range []int{1, 3, 7} {
			v, err := resetPhaseVersions(ctx, phase)
			if err != nil {
				t.Fatal(err)
			}
			if phase == agent.PhasePrepareSource {
				plan, ok := readPlan(ctx)
				if !ok {
					t.Fatal("计划缺失")
				}
				plan.Version = v.PrepareSource
				if err := writePlan(ctx, plan); err != nil {
					t.Fatal(err)
				}
			}
			shouldRescan := v.PrepareConstraints != before.PrepareConstraints
			state := pendingState(ctx)
			if state.ConstraintsFrozen == shouldRescan || (len(state.PendingScan) > 0) != shouldRescan || (activeConstraints(ctx) == nil) != shouldRescan {
				t.Fatalf("重置 %s 后扫描和冻结状态不一致，%+v", phase, state)
			}
			// 空派发只经过阶段检查，绝不请求模型。
			_, scanErr := dispatchImpl(t.Context(), ctx, DispatchScan, nil)
			_, translateErr := dispatchImpl(t.Context(), ctx, DispatchTranslate, nil)
			if (scanErr == nil) != shouldRescan || (translateErr != nil) != shouldRescan {
				t.Fatalf("重置 %s，扫描 %v，翻译 %v", phase, scanErr, translateErr)
			}
			if !shouldRescan {
				continue
			}
			note := translate.ScanNote{ChunkID: id, Confidence: translate.ConfidenceHigh}
			for i := range alternatives {
				candidate := locked
				candidate.LockedTranslation += "市" + string(rune('甲'+i))
				note.Terms = append(note.Terms, candidate)
			}
			if err := writeStamped(ctx, "scan", id, v.PrepareConstraints, ctx.artifacts.WriteScan, &note); err != nil {
				t.Fatal(err)
			}
			if _, err := freezeConstraintsImpl(ctx); err != nil {
				t.Fatal(err)
			}
			got, found, err := ctx.artifacts.ReadConstraints()
			if err != nil || !found || !pendingState(ctx).ConstraintsFrozen || len(got.Terms) != 1 || got.Terms[0].LockedTranslation != locked.LockedTranslation || len(got.Conflicts) != alternatives {
				t.Fatalf("重置 %s，%d 个冲突后锁定译名或冻结状态改变", phase, alternatives)
			}
		}
	}
}

func TestArtifactVersionsCannotWrap(t *testing.T) {
	ctx := newToolFixture(t)
	seedForTests(ctx, []seedEntry{{chunkID: "c0001", order: 1, source: "本"}})
	full := ^uint64(0)
	if err := ctx.artifacts.WriteConstraints(&translate.Constraints{Frozen: true, Version: full}); err != nil {
		t.Fatal(err)
	}
	if _, err := freezeConstraintsImpl(ctx); err == nil {
		t.Error("冻结不应回绕到版本 0")
	}
	draft := patchedDraft()
	draft.Version = full
	if _, err := applyDraftPatches(draft, draft.Segments[:1]); err == nil {
		t.Error("修订不能回绕到版本 0")
	}
	if got, _, err := ctx.artifacts.ReadConstraints(); err != nil || got.Version != full {
		t.Fatal("不能覆盖最后一个有效版本")
	}
}

// simpleChunk 是单片段块（原样可译文）。
func simpleChunk(chunkID string, order uint32, segmentID, text string) (string, uint32, []translate.SourceSegment) {
	return chunkID, order, []translate.SourceSegment{
		{ID: segmentID, Text: text, Kind: translate.SegmentKindText},
	}
}

// toolRun 调用工具并返回文本结果 / 错误。
func toolRun(t *testing.T, tool agent.Tool, args map[string]any) (string, error) {
	t.Helper()
	raw, err := marshalCompact(args)
	if err != nil {
		t.Fatalf("序列化参数失败：%v", err)
	}
	return tool.Run(t.Context(), raw)
}

// decodeToolResult 把工具文本结果解码为对象。
func decodeToolResult(t *testing.T, text string) map[string]any {
	t.Helper()
	result := map[string]any{}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("工具结果不是 JSON 对象：%v（%s）", err, text)
	}
	return result
}

func TestSubmitScanWritesNoteAndRejectsPolicyConflict(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "アリスは森へ向かった。")
	seedChunk(t, ctx, chunkID, order, segments...)

	tool := submitScanTool(ctx)
	result, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"terms": []any{
			map[string]any{"source_term": "アリス", "locked_translation": "爱丽丝", "term_type": "character"},
			map[string]any{"source_term": "   ", "locked_translation": "忽略"},
		},
		"style":      `{"语体":"书面"}`,
		"notes":      "首块扫描",
		"confidence": "high",
	})
	if err != nil {
		t.Fatalf("扫描提交应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	if payload["committed"] != true || payload["terms"] != float64(1) {
		t.Fatalf("返回值不符：%v", payload)
	}
	note, found, err := ctx.artifacts.ReadScan(chunkID)
	if err != nil || !found {
		t.Fatalf("扫描记录应落盘：found=%v err=%v", found, err)
	}
	if note.Confidence != translate.ConfidenceHigh {
		t.Fatalf("置信度不符：%q", note.Confidence)
	}
	if len(note.Terms) != 1 || note.Terms[0].LockedTranslation != "爱丽丝" {
		t.Fatalf("术语清洗不符：%+v", note.Terms)
	}
	// 对象形态的 style 归一为 JSON 文本。
	if note.Style != `{"语体":"书面"}` {
		t.Fatalf("style 应为 JSON 文本：%q", note.Style)
	}

	// 假名锁定译名触发语言策略冲突，且不得覆盖已落盘记录。
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id":   chunkID,
		"terms":      []any{map[string]any{"source_term": "ボブ", "locked_translation": "ボブ"}},
		"style":      "书面",
		"notes":      "",
		"confidence": "low",
	})
	if code := toolErrorCode(t, err); code != "constraint_policy_conflict" {
		t.Fatalf("期望 constraint_policy_conflict，实际 %q", code)
	}
	unchanged, _, _ := ctx.artifacts.ReadScan(chunkID)
	if unchanged.Confidence != translate.ConfidenceHigh {
		t.Fatalf("失败提交不得覆盖既有扫描记录：%q", unchanged.Confidence)
	}

	// 拒绝空锁定译名与非法置信度。
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id":   chunkID,
		"terms":      []any{map[string]any{"source_term": "ボブ", "locked_translation": " "}},
		"style":      "书面",
		"notes":      "",
		"confidence": "high",
	})
	if code := toolErrorCode(t, err); code != "empty_translation" {
		t.Fatalf("期望 empty_translation，实际 %q", code)
	}
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id": chunkID, "terms": []any{}, "style": "书面", "notes": "", "confidence": "certain",
	})
	if code := toolErrorCode(t, err); code != "invalid_args" {
		t.Fatalf("期望 invalid_args，实际 %q", code)
	}
}

func TestSubmitScanLockedToolRejectsOutOfScope(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "本文")
	seedChunk(t, ctx, chunkID, order, segments...)

	tool := submitScanToolLocked(ctx, "c0002")
	_, err := toolRun(t, tool, map[string]any{
		"chunk_id":   "c0001",
		"terms":      []any{},
		"style":      "书面",
		"notes":      "",
		"confidence": "high",
	})
	if code := toolErrorCode(t, err); code != "out_of_scope" {
		t.Fatalf("期望 out_of_scope，实际 %q", code)
	}
}

func TestSubmitScanNormalizesConflictingAnnotationPolicy(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "本文")
	seedChunk(t, ctx, chunkID, order, segments...)

	tool := submitScanTool(ctx)
	style, err := marshalCompact(map[string]any{"注释策略": "去除ruby标记", "语体": "原文语体"})
	if err != nil {
		t.Fatalf("构造 style 失败：%v", err)
	}
	if _, err := toolRun(t, tool, map[string]any{
		"chunk_id":   chunkID,
		"terms":      []any{},
		"style":      style,
		"notes":      "",
		"confidence": "high",
	}); err != nil {
		t.Fatalf("扫描提交应成功：%v", err)
	}
	note, found, _ := ctx.artifacts.ReadScan(chunkID)
	if !found {
		t.Fatal("扫描记录缺失")
	}
	if !contains(note.Style, translate.CanonicalAnnotationPolicy) {
		t.Fatalf("注释策略应归一为规范值：%q", note.Style)
	}
	if !contains(note.Style, "语体") {
		t.Fatalf("其余维度应原样保留：%q", note.Style)
	}
}

// contains 是 strings.Contains 的本地别名（保持测试文件导入精简）。
func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

// indexOf 返回子串首次出现位置；不存在返回 -1。
func indexOf(haystack, needle string) int {
	limit := len(haystack) - len(needle)
	for index := 0; index <= limit; index++ {
		if haystack[index:index+len(needle)] == needle {
			return index
		}
	}
	return -1
}

func TestFreezeConstraintsRequiresCompleteScansAndKeepsExistingTerms(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "アリスとボブ")
	seedChunk(t, ctx, chunkID, order, segments...)

	tool := freezeConstraintsTool(ctx)
	_, err := toolRun(t, tool, map[string]any{})
	if code := toolErrorCode(t, err); code != "scans_incomplete" {
		t.Fatalf("缺扫描时必须拒绝冻结，实际 %q", code)
	}

	// 写入两条互不冲突的扫描记录。
	for _, note := range []translate.ScanNote{
		{ChunkID: chunkID, Terms: []translate.AgentTerm{
			{SourceTerm: "アリス", LockedTranslation: "爱丽丝", TermType: "character"},
			{SourceTerm: "ボブ", LockedTranslation: "鲍勃", TermType: "character"},
		}, Style: "第一人称", Confidence: translate.ConfidenceHigh},
	} {
		copied := note
		if err := ctx.artifacts.WriteScan(&copied); err != nil {
			t.Fatalf("写入扫描失败：%v", err)
		}
		versions := phaseVersions(ctx)
		stamp(ctx, "scan", note.ChunkID, versions.PrepareConstraints)
	}

	result, err := toolRun(t, tool, map[string]any{})
	if err != nil {
		t.Fatalf("冻结应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	if payload["version"] != float64(1) || payload["terms"] == nil {
		t.Fatalf("返回值不符：%v", payload)
	}
	constraints, found, err := ctx.artifacts.ReadConstraints()
	if err != nil || !found {
		t.Fatalf("约束应落盘：found=%v err=%v", found, err)
	}
	if !constraints.Frozen || constraints.Version != 1 || len(constraints.Terms) != 2 {
		t.Fatalf("约束内容不符：%+v", constraints)
	}
	manifest, err := ctx.readManifest()
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	if manifest.ConstraintVersion != 1 {
		t.Fatalf("manifest 约束版本未同步：%d", manifest.ConstraintVersion)
	}

	// 再次冻结：既有值优先，冲突只记录不覆盖，版本 +1。
	if err := ctx.artifacts.WriteScan(&translate.ScanNote{
		ChunkID: chunkID,
		Terms: []translate.AgentTerm{
			{SourceTerm: "アリス", LockedTranslation: "艾莉丝", TermType: "character"},
			{SourceTerm: "キャロル", LockedTranslation: "卡罗尔", TermType: "character"},
		},
		Style:      "第一人称",
		Confidence: translate.ConfidenceHigh,
	}); err != nil {
		t.Fatalf("写入扫描失败：%v", err)
	}
	versions := phaseVersions(ctx)
	stamp(ctx, "scan", chunkID, versions.PrepareConstraints)
	if _, err := toolRun(t, tool, map[string]any{}); err != nil {
		t.Fatalf("二次冻结应成功：%v", err)
	}
	second, _, _ := ctx.artifacts.ReadConstraints()
	if second.Version != 2 {
		t.Fatalf("版本应递增：%d", second.Version)
	}
	if len(second.Terms) != 3 {
		t.Fatalf("新术语应补充、旧术语保留：%+v", second.Terms)
	}
	if second.Terms[0].LockedTranslation != "爱丽丝" {
		t.Fatalf("既有锁定译名不得被覆盖：%q", second.Terms[0].LockedTranslation)
	}
	if len(second.Conflicts) != 1 || second.Conflicts[0].CandidateTranslation != "艾莉丝" {
		t.Fatalf("冲突记录不符：%+v", second.Conflicts)
	}
}

func TestMergeDraftsAndPublishWriteResultAndMergedMarkdown(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	seedChunk(t, ctx, chunkID, order, segments...)
	// 原文映射是合并稿渲染的输入。
	doc := translate.SourceDoc{
		Pages: []translate.SourcePage{{
			Page: 1,
			Text: "こんにちは",
			Lines: []translate.SourceLine{{
				Line:     0,
				Text:     "こんにちは",
				Segments: []translate.SourceSegment{{ID: "p001-l000-s0", Text: "こんにちは", Kind: translate.SegmentKindText}},
			}},
		}},
	}
	if err := ctx.artifacts.WriteSource(&doc); err != nil {
		t.Fatalf("写入原文失败：%v", err)
	}

	// 先落草稿与审查：合并只认带当前版本戳的产物。
	draft := translate.Draft{
		ChunkID:  chunkID,
		Version:  1,
		Segments: []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
	}
	if err := ctx.artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}
	versions := phaseVersions(ctx)
	stamp(ctx, "draft", chunkID, versions.Translate)
	review := translate.Review{
		ChunkID:      chunkID,
		DraftVersion: 1,
		Verdict:      translate.ReviewVerdictPass,
	}
	if err := ctx.artifacts.WriteReview(&review); err != nil {
		t.Fatalf("写入审查失败：%v", err)
	}
	stamp(ctx, "review", chunkID, versions.Review)

	// 未记录整体复核时是 Partial：publish 不写合并稿。
	report, err := toolRun(t, mergeDraftsTool(ctx), map[string]any{})
	if err != nil {
		t.Fatalf("合并应成功：%v", err)
	}
	merged := decodeToolResult(t, report)
	if merged["all_ok"] != true || merged["status"] != "partial" {
		t.Fatalf("合并结果不符：%v", merged)
	}
	published, err := toolRun(t, publishTool(ctx), map[string]any{})
	if err != nil {
		t.Fatalf("发布应成功（部分完成）：%v", err)
	}
	publishedPayload := decodeToolResult(t, published)
	if publishedPayload["published"] != false || publishedPayload["status"] != "partial" {
		t.Fatalf("部分完成时不得发布：%v", publishedPayload)
	}
	if _, err := os.Stat(filepath.Join(ctx.store.Root(), "output/merged.md")); err == nil {
		t.Fatal("未完成时不得写合并稿")
	}

	// 记录通过的整体复核后，发布应写入合并稿并推进到 completed。
	globalPayload, err := toolRun(t, recordGlobalReviewTool(ctx), map[string]any{
		"sample_chunk_ids": []any{chunkID},
		"notes":            "整体通过",
		"passed":           true,
	})
	if err != nil {
		t.Fatalf("整体复核应成功：%v", err)
	}
	if decodeToolResult(t, globalPayload)["recorded"] != true {
		t.Fatal("整体复核未记录")
	}
	published, err = toolRun(t, publishTool(ctx), map[string]any{})
	if err != nil {
		t.Fatalf("发布应成功：%v", err)
	}
	publishedPayload = decodeToolResult(t, published)
	if publishedPayload["published"] != true || publishedPayload["status"] != "complete" {
		t.Fatalf("应发布成功：%v", publishedPayload)
	}
	markdown, err := os.ReadFile(filepath.Join(ctx.store.Root(), "output/merged.md"))
	if err != nil {
		t.Fatalf("合并稿未写入：%v", err)
	}
	if !contains(string(markdown), "你好") {
		t.Fatalf("合并稿应含译文：%s", markdown)
	}
	manifest, err := ctx.readManifest()
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	if manifest.State != agent.JobStateCompleted || manifest.Phase != agent.PhasePublish {
		t.Fatalf("发布后状态不符：%s / %s", manifest.State, manifest.Phase)
	}
}

func TestMergeTreatsSkippedChunksAsFallbackToSource(t *testing.T) {
	ctx := newToolFixture(t)
	firstID, firstOrder, firstSegments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	secondID, secondOrder, secondSegments := simpleChunk("c0002", 2, "p002-l000-s0", "さようなら")
	seedChunk(t, ctx, firstID, firstOrder, firstSegments...)
	seedChunk(t, ctx, secondID, secondOrder, secondSegments...)

	draft := translate.Draft{
		ChunkID:  firstID,
		Version:  1,
		Segments: []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
	}
	if err := ctx.artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}
	versions := phaseVersions(ctx)
	stamp(ctx, "draft", firstID, versions.Translate)
	review := translate.Review{ChunkID: firstID, DraftVersion: 1, Verdict: translate.ReviewVerdictPass}
	if err := ctx.artifacts.WriteReview(&review); err != nil {
		t.Fatalf("写入审查失败：%v", err)
	}
	stamp(ctx, "review", firstID, versions.Review)
	if err := ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.SkippedChunks = []string{secondID}
	}); err != nil {
		t.Fatalf("更新 manifest 失败：%v", err)
	}

	outcome, err := computeMerge(ctx)
	if err != nil {
		t.Fatalf("合并应成功：%v", err)
	}
	if !outcome.report.CoverageOK || len(outcome.report.MissingIDs) != 0 {
		t.Fatalf("跳过块不进校验范围：%+v", outcome.report)
	}
	// 产物回退原文：被跳过块的片段以原文进入页行。
	fallback := false
	for _, lines := range outcome.pages {
		for _, line := range lines {
			if line.Text == "さようなら" {
				fallback = true
			}
		}
	}
	if !fallback {
		t.Fatalf("被跳过块的行应回退原文：%+v", outcome.pages)
	}
}

func TestJobStatusReportsPendingBucketsAndCounts(t *testing.T) {
	ctx := newToolFixture(t)
	firstID, firstOrder, firstSegments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	secondID, secondOrder, secondSegments := simpleChunk("c0002", 2, "p002-l000-s0", "さようなら")
	seedChunk(t, ctx, firstID, firstOrder, firstSegments...)
	seedChunk(t, ctx, secondID, secondOrder, secondSegments...)

	// c0001：已扫描、已译、审查 needs_fix（待返工）。
	if err := ctx.artifacts.WriteScan(&translate.ScanNote{ChunkID: firstID, Confidence: translate.ConfidenceHigh}); err != nil {
		t.Fatalf("写入扫描失败：%v", err)
	}
	versions := phaseVersions(ctx)
	stamp(ctx, "scan", firstID, versions.PrepareConstraints)
	draft := translate.Draft{
		ChunkID:  firstID,
		Version:  1,
		Segments: []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
	}
	if err := ctx.artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}
	stamp(ctx, "draft", firstID, versions.Translate)
	review := translate.Review{
		ChunkID:      firstID,
		DraftVersion: 1,
		Verdict:      translate.ReviewVerdictNeedsFix,
		Issues: []translate.Issue{
			{SegmentID: "p001-l000-s0", Kind: "accuracy", Severity: translate.SeverityMajor, Detail: "错译"},
		},
	}
	if err := ctx.artifacts.WriteReview(&review); err != nil {
		t.Fatalf("写入审查失败：%v", err)
	}
	stamp(ctx, "review", firstID, versions.Review)

	result, err := toolRun(t, jobStatusTool(ctx), map[string]any{})
	if err != nil {
		t.Fatalf("job_status 应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	if payload["state"] != string(agent.JobStateQueued) {
		t.Fatalf("状态不符：%v", payload["state"])
	}
	chunkIDs, _ := payload["chunk_ids"].([]any)
	if len(chunkIDs) != 2 {
		t.Fatalf("块 ID 数量不符：%v", chunkIDs)
	}
	assertStringList(t, payload["pending_scan"], []string{secondID})
	assertStringList(t, payload["pending_translate"], []string{secondID})
	assertStringList(t, payload["pending_rework"], []string{firstID})
	assertStringList(t, payload["pending_review"], nil)

	counts, _ := payload["counts"].(map[string]any)
	if counts["translated"] != float64(1) || counts["reviewed"] != float64(0) || counts["needs_repair"] != float64(1) {
		t.Fatalf("计数不符：%v", counts)
	}
}

// assertStringList 断言 JSON 数组解出的字符串列表与期望一致（nil 期望空列表）。
func assertStringList(t *testing.T, raw any, want []string) {
	t.Helper()
	items, _ := raw.([]any)
	got := make([]string, 0, len(items))
	for _, item := range items {
		text, _ := item.(string)
		got = append(got, text)
	}
	if len(got) != len(want) {
		t.Fatalf("列表长度不符：got=%v want=%v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("列表内容不符：got=%v want=%v", got, want)
		}
	}
}

func TestResetPhaseInvalidatesDownstreamAndPreservesUpstream(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "本文")
	seedChunk(t, ctx, chunkID, order, segments...)

	before := phaseVersions(ctx)
	result, err := toolRun(t, resetPhaseTool(ctx), map[string]any{
		"phase":  "review",
		"reason": "审查结论不可用",
	})
	if err != nil {
		t.Fatalf("重置应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	versions, _ := payload["versions"].(map[string]any)
	if versions["translate"] != float64(before.Translate) {
		t.Fatalf("上游版本不得变化：%v", versions)
	}
	if versions["review"] != float64(before.Review+1) || versions["global_review"] != float64(before.GlobalReview+1) {
		t.Fatalf("目标与下游应递增：%v", versions)
	}
	if payload["budget_preserved"] != true {
		t.Fatal("预算不得被重置")
	}

	// 非法阶段名返回参数错误，不改版本。
	_, err = toolRun(t, resetPhaseTool(ctx), map[string]any{"phase": "nonsense"})
	if code := toolErrorCode(t, err); code != "invalid_args" {
		t.Fatalf("期望 invalid_args，实际 %q", code)
	}

	// 重置记录落盘（最近 50 条）。
	notesPath := filepath.Join(ctx.store.Root(), resetNotesPath)
	data, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatalf("重置记录未落盘：%v", err)
	}
	if !contains(string(data), "审查结论不可用") {
		t.Fatalf("重置记录内容不符：%s", data)
	}
}

func TestUnknownOutcomePreservesDraftAndPreviewTracksReset(t *testing.T) {
	ctx := newToolFixture(t)
	id, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	seedChunk(t, ctx, id, order, segments...)
	if _, err := toolRun(t, submitTranslationTool(ctx, id), map[string]any{
		"chunk_id": id,
		"segments": []any{map[string]any{"id": "p001-l000-s0", "text": "你好"}},
	}); err != nil {
		t.Fatal(err)
	}
	reset := resetPhaseTool(ctx)
	args := map[string]any{"phase": "translate"}
	ctx.blockUnknown("c0002")
	before := phaseVersions(ctx)
	for _, phase := range []string{"prepare_source", "prepare_constraints", "translate", "repair", "review", "global_review", "publish"} {
		if _, err := toolRun(t, reset, map[string]any{"phase": phase}); toolErrorCode(t, err) != "unknown_outcome" {
			t.Fatalf("%s 结果未知时不能舍弃整阶段草稿：%v", phase, err)
		}
		if phaseVersions(ctx) != before {
			t.Fatalf("被拒绝的重置 %s 修改了阶段版本", phase)
		}
	}
	if preview, err := previewFromStore(ctx.store, id); err != nil || len(preview.Translated) != 1 {
		t.Fatalf("其他块的草稿应仍然有效：%+v, %v", preview, err)
	}
	ctx.clearUnknownBlocks()
	if _, err := toolRun(t, reset, args); err != nil {
		t.Fatal(err)
	}
	if preview, err := previewFromStore(ctx.store, id); err != nil || len(preview.Translated) != 0 || len(preview.Segments) != 1 {
		t.Fatalf("旧版本草稿不应标为已译，仍可预览原文：%+v, %v", preview, err)
	}
	if _, found, err := ctx.artifacts.ReadDraft(id); err != nil || !found {
		t.Fatalf("旧草稿文件应保留：found=%v err=%v", found, err)
	}
}

func TestSubmitTranslationRejectsStructureErrorsWithoutWriting(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	seedChunk(t, ctx, chunkID, order, segments...)

	tool := submitTranslationTool(ctx, chunkID)
	// 缺片段：结构校验失败，不得写草稿。
	_, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"segments": []any{},
	})
	if code := toolErrorCode(t, err); code != "draft_invalid" {
		t.Fatalf("期望 draft_invalid，实际 %q", code)
	}
	if _, found, _ := ctx.artifacts.ReadDraft(chunkID); found {
		t.Fatal("校验失败不得写草稿")
	}

	// 越界块在产生副作用之前拒绝。
	_, err = toolRun(t, submitTranslationTool(ctx, "c0002"), map[string]any{
		"chunk_id": chunkID,
		"segments": []any{map[string]any{"id": "p001-l000-s0", "text": "你好"}},
	})
	if code := toolErrorCode(t, err); code != "out_of_scope" {
		t.Fatalf("期望 out_of_scope，实际 %q", code)
	}

	// 合法提交：写入并递增版本。
	result, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"segments": []any{map[string]any{"id": "p001-l000-s0", "text": "你好"}},
	})
	if err != nil {
		t.Fatalf("合法提交应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	if payload["version"] != float64(1) || payload["committed"] != true {
		t.Fatalf("返回值不符：%v", payload)
	}
	second, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"segments": []any{map[string]any{"id": "p001-l000-s0", "text": "您好"}},
	})
	if err != nil {
		t.Fatalf("二次提交应成功：%v", err)
	}
	if decodeToolResult(t, second)["version"] != float64(2) {
		t.Fatalf("版本应递增：%v", decodeToolResult(t, second))
	}
}

func TestReviseDraftUsesFrozenConstraintsAndBoundedRounds(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	seedChunk(t, ctx, chunkID, order, segments...)

	// 未冻结约束时拒绝修订。
	_, err := toolRun(t, reviseDraftTool(ctx), map[string]any{
		"chunk_id": chunkID,
		"patches":  []any{map[string]any{"segment_id": "p001-l000-s0", "text": "你好"}},
	})
	if code := toolErrorCode(t, err); code != "constraints_not_frozen" {
		t.Fatalf("期望 constraints_not_frozen，实际 %q", code)
	}

	if err := ctx.artifacts.WriteConstraints(&translate.Constraints{Version: 1, Frozen: true}); err != nil {
		t.Fatalf("写入约束失败：%v", err)
	}
	// 缺草稿时拒绝。
	_, err = toolRun(t, reviseDraftTool(ctx), map[string]any{
		"chunk_id": chunkID,
		"patches":  []any{map[string]any{"segment_id": "p001-l000-s0", "text": "你好"}},
	})
	if code := toolErrorCode(t, err); code != "draft_missing" {
		t.Fatalf("期望 draft_missing，实际 %q", code)
	}

	if err := ctx.artifacts.WriteDraft(&translate.Draft{
		ChunkID:  chunkID,
		Version:  1,
		Segments: []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
	}); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}
	tool := reviseDraftTool(ctx)
	for round := 1; round <= 4; round++ {
		if _, err := toolRun(t, tool, map[string]any{
			"chunk_id": chunkID,
			"patches":  []any{map[string]any{"segment_id": "p001-l000-s0", "text": "你好呀"}},
		}); err != nil {
			t.Fatalf("第 %d 轮修订应成功：%v", round, err)
		}
	}
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"patches":  []any{map[string]any{"segment_id": "p001-l000-s0", "text": "你好呀"}},
	})
	if code := toolErrorCode(t, err); code != "revise_limit" {
		t.Fatalf("第 5 轮应被拒绝，实际 %q", code)
	}
	draft, _, _ := ctx.artifacts.ReadDraft(chunkID)
	if draft.Version != 5 {
		t.Fatalf("四轮修订后版本应为 5：%d", draft.Version)
	}
}

func TestSubmitReviewGradingAndDraftMarkerSync(t *testing.T) {
	ctx := newToolFixture(t)
	chunkID, order, segments := simpleChunk("c0001", 1, "p001-l000-s0", "こんにちは")
	seedChunk(t, ctx, chunkID, order, segments...)
	if err := ctx.artifacts.WriteDraft(&translate.Draft{
		ChunkID:  chunkID,
		Version:  1,
		Segments: []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
	}); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}

	tool := submitReviewTool(ctx, chunkID)
	// pass 携带 major：拒绝。
	_, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"verdict":  "pass",
		"issues":   []any{map[string]any{"segment_id": "p001-l000-s0", "kind": "accuracy", "severity": "major", "detail": "错译"}},
		"notes":    "",
	})
	if code := toolErrorCode(t, err); code != "blocking_issues" {
		t.Fatalf("期望 blocking_issues，实际 %q", code)
	}
	// needs_fix 只有 minor：拒绝。
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"verdict":  "needs_fix",
		"issues":   []any{map[string]any{"segment_id": "p001-l000-s0", "kind": "fluency", "severity": "minor", "detail": "可更顺"}},
		"notes":    "",
	})
	if code := toolErrorCode(t, err); code != "minor_only" {
		t.Fatalf("期望 minor_only，实际 %q", code)
	}
	// 越界片段：拒绝。
	_, err = toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"verdict":  "pass",
		"issues":   []any{map[string]any{"segment_id": "p999-l000-s0", "kind": "accuracy", "severity": "minor", "detail": "x"}},
		"notes":    "",
	})
	if code := toolErrorCode(t, err); code != "unknown_segment" {
		t.Fatalf("期望 unknown_segment，实际 %q", code)
	}

	// needs_fix + major：写入并把草稿标为待返工。
	if _, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"verdict":  "needs_fix",
		"issues":   []any{map[string]any{"segment_id": "p001-l000-s0", "kind": "accuracy", "severity": "major", "detail": "错译"}},
		"notes":    "需要返工",
	}); err != nil {
		t.Fatalf("needs_fix 提交应成功：%v", err)
	}
	review, found, _ := ctx.artifacts.ReadReview(chunkID)
	if !found || review.Verdict != translate.ReviewVerdictNeedsFix || review.DraftVersion != 1 {
		t.Fatalf("审查记录不符：%+v", review)
	}
	draft, _, _ := ctx.artifacts.ReadDraft(chunkID)
	if draft.NeedsRepair != true || draft.Reviewed != false {
		t.Fatalf("草稿标记未同步：%+v", draft)
	}

	// pass 覆盖：草稿标记翻转。
	if _, err := toolRun(t, tool, map[string]any{
		"chunk_id": chunkID,
		"verdict":  "pass",
		"issues":   []any{},
		"notes":    "通过",
	}); err != nil {
		t.Fatalf("pass 提交应成功：%v", err)
	}
	draft, _, _ = ctx.artifacts.ReadDraft(chunkID)
	if draft.Reviewed != true || draft.NeedsRepair != false {
		t.Fatalf("草稿标记未随结论翻转：%+v", draft)
	}
}

func TestReadReviewSummaryCountsSeveritiesAndUnresolved(t *testing.T) {
	ctx := newToolFixture(t)
	firstID, firstOrder, firstSegments := simpleChunk("c0001", 1, "p001-l000-s0", "一")
	secondID, secondOrder, secondSegments := simpleChunk("c0002", 2, "p002-l000-s0", "二")
	seedChunk(t, ctx, firstID, firstOrder, firstSegments...)
	seedChunk(t, ctx, secondID, secondOrder, secondSegments...)

	for _, review := range []translate.Review{
		{
			ChunkID: firstID, DraftVersion: 1, Verdict: translate.ReviewVerdictNeedsFix,
			Issues: []translate.Issue{
				{SegmentID: "p001-l000-s0", Kind: "accuracy", Severity: translate.SeverityCritical, Detail: "严重"},
				{SegmentID: "p001-l000-s0", Kind: "fluency", Severity: translate.SeverityMinor, Detail: "可更顺"},
			},
			Notes: "需返工",
		},
		{
			ChunkID: secondID, DraftVersion: 1, Verdict: translate.ReviewVerdictPass,
			Issues: []translate.Issue{
				{SegmentID: "p002-l000-s0", Kind: "style", Severity: translate.SeverityMinor, Detail: "建议"},
			},
		},
	} {
		copied := review
		if err := ctx.artifacts.WriteReview(&copied); err != nil {
			t.Fatalf("写入审查失败：%v", err)
		}
	}

	result, err := toolRun(t, readReviewSummaryTool(ctx), map[string]any{})
	if err != nil {
		t.Fatalf("审查汇总应成功：%v", err)
	}
	payload := decodeToolResult(t, result)
	if payload["total"] != float64(3) || payload["critical"] != float64(1) || payload["minor"] != float64(2) {
		t.Fatalf("严重度分布不符：%v", payload)
	}
	assertStringList(t, payload["affected_chunk_ids"], []string{firstID})
	chunks, _ := payload["chunks"].([]any)
	if len(chunks) != 2 {
		t.Fatalf("每块摘要缺失：%v", chunks)
	}
}
