package translation

import (
	"encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// TestSnapshotFromManifest 迁移自 Rust 快照构造（`snapshot_from_manifest`）：
// 字段必须逐字段对应 serde 输出，余额包含手动追加，消息取状态字符串，错误码取
// manifest 的安全错误码，块 ID 原样携带。
func TestSnapshotFromManifest(t *testing.T) {
	created := time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano)
	manifest := &agent.Manifest{
		Schema:            agent.ManifestSchema,
		JobID:             "20260101000000-abcdef",
		NovelID:           42,
		State:             agent.JobStatePaused,
		Phase:             agent.PhaseReview,
		Counts:            agent.JobCounts{Pages: 3, Chunks: 5, Translated: 3, Reviewed: 2, NeedsRepair: 1, Terms: 7, Skipped: 1},
		Usage:             agent.TokenUsage{Input: 10, Output: 20, Total: 30},
		Attempts:          agent.AttemptBudget{ModelCalls: 4, Limit: 10, ManualExtra: 2},
		CreatedAt:         created,
		ConstraintVersion: 3,
		LastError:         &agent.SafeError{Code: "provider_error", Message: "x", Step: "translate"},
		TargetLanguage:    "zh-CN",
		RefusedChunks:     map[string]string{"c0003": "policy"},
		SkippedChunks:     []string{"c0005"},
	}
	snapshot := SnapshotFromManifest(manifest, []string{"c0001", "c0002", "c0003"})

	if snapshot.JobID != manifest.JobID || snapshot.NovelID != 42 {
		t.Fatalf("身份不符：%+v", snapshot)
	}
	if snapshot.State != contract.JobStatePaused || snapshot.Phase != contract.PhaseReview {
		t.Fatalf("状态 / 阶段不符：%v / %v", snapshot.State, snapshot.Phase)
	}
	if snapshot.Counts != manifest.Counts.ToContract() {
		t.Fatalf("计数不符：%+v", snapshot.Counts)
	}
	if snapshot.Usage != manifest.Usage.ToContract() {
		t.Fatalf("用量不符：%+v", snapshot.Usage)
	}
	if snapshot.ConstraintVersion != 3 {
		t.Fatalf("约束版本不符：%d", snapshot.ConstraintVersion)
	}
	if snapshot.ErrorCode == nil || *snapshot.ErrorCode != "provider_error" {
		t.Fatalf("错误码不符：%v", snapshot.ErrorCode)
	}
	if snapshot.Message != "paused" {
		t.Fatalf("消息应取状态字符串，实际 %q", snapshot.Message)
	}
	if snapshot.Seq != 0 || snapshot.Current != nil {
		t.Fatal("磁盘快照不得携带 seq 或 current")
	}
	if snapshot.Budget.Used != 4 || snapshot.Budget.Limit != 12 ||
		snapshot.Budget.Remaining != 8 || snapshot.Budget.ManualExtra != 2 {
		t.Fatalf("预算不符：%+v", snapshot.Budget)
	}
	if snapshot.ElapsedMS < 1900 {
		t.Fatalf("elapsed 应约为 2000ms，实际 %d", snapshot.ElapsedMS)
	}
	if len(snapshot.ChunkIDs) != 3 || snapshot.ChunkIDs[0] != "c0001" {
		t.Fatalf("块 ID 应原样携带：%v", snapshot.ChunkIDs)
	}
	if len(snapshot.RefusedChunks) != 1 || snapshot.RefusedChunks[0] != "c0003" {
		t.Fatalf("被拒块不符：%v", snapshot.RefusedChunks)
	}
	if len(snapshot.SkippedChunks) != 1 || snapshot.SkippedChunks[0] != "c0005" {
		t.Fatalf("跳过块不符：%v", snapshot.SkippedChunks)
	}
	// 预算余量饱和：用量超过上限时为 0，不能下溢。
	overflow := &agent.Manifest{Attempts: agent.AttemptBudget{ModelCalls: 12, Limit: 10}}
	if got := SnapshotFromManifest(overflow, nil).Budget.Remaining; got != 0 {
		t.Fatalf("超限预算余量应为 0，实际 %d", got)
	}
}

// TestSnapshotFromManifestKeepsEmptySlicesNonNull 保护前端 iterate 语义：块 ID
// 列表必须序列化为 `[]` 而不是 `null`。
func TestSnapshotFromManifestKeepsEmptySlicesNonNull(t *testing.T) {
	snapshot := SnapshotFromManifest(&agent.Manifest{JobID: "j", State: agent.JobStateQueued}, nil)
	for name, value := range map[string][]string{
		"chunk_ids":      snapshot.ChunkIDs,
		"refused_chunks": snapshot.RefusedChunks,
		"skipped_chunks": snapshot.SkippedChunks,
	} {
		if value == nil {
			t.Errorf("%s 必须是空切片而不是 nil", name)
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("快照应可序列化: %v", err)
	}
	for _, field := range []string{`"chunk_ids":[]`, `"refused_chunks":[]`, `"skipped_chunks":[]`} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("序列化应含 %s：%s", field, encoded)
		}
	}
}

// TestPreviewFromIOProjectsChunkDraftAndReview 迁移自 Rust 浮层预览构造：
// 片段页码 / 行号来自片段 ID，草稿与审查结论映射为预览字段，缺失产物时为空值。
func TestPreviewFromIOProjectsChunkDraftAndReview(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("preview")
	store := testFixedStore(t, appPaths, scope)
	io := NewStoreIo(store)
	seedChunkArtifacts(t, io, "c0001", 2, true, false, string(translate.ReviewVerdictPass))

	preview, err := PreviewFromIO(io, "c0001")
	if err != nil {
		t.Fatalf("构造预览: %v", err)
	}
	if preview.ChunkID != "c0001" || preview.Order != 1 {
		t.Fatalf("块身份不符：%+v", preview)
	}
	if len(preview.Segments) != 1 {
		t.Fatalf("应投影 1 个片段，实际 %d", len(preview.Segments))
	}
	segment := preview.Segments[0]
	if segment.ID != "p001-l001-s0" || segment.Page != 1 || segment.Line != 1 || segment.Kind != "text" {
		t.Fatalf("片段投影不符：%+v", segment)
	}
	if len(preview.Translated) != 1 || preview.Translated[0].Text != "你好" {
		t.Fatalf("译文投影不符：%+v", preview.Translated)
	}
	if preview.DraftVersion != 2 || !preview.Reviewed || preview.NeedsRepair {
		t.Fatalf("草稿标记不符：%+v", preview)
	}
	if preview.Review == nil || preview.Review.Verdict != translate.ReviewVerdictPass {
		t.Fatalf("审查结论不符：%+v", preview.Review)
	}

	// 只有原文、没有草稿 / 审查：预览仍是合法结构。
	seedSilentChunk(t, io, "c0002")
	empty, err := PreviewFromIO(io, "c0002")
	if err != nil {
		t.Fatalf("无草稿块也应能预览: %v", err)
	}
	if empty.DraftVersion != 0 || empty.Reviewed || empty.NeedsRepair || empty.Review != nil {
		t.Fatalf("无草稿时扩展字段应为零值：%+v", empty)
	}
	if len(empty.Translated) != 0 {
		t.Fatalf("无草稿时译文应为空：%+v", empty.Translated)
	}

	// 非法块 ID 与不存在的块必须是可识别错误。
	if _, err := PreviewFromIO(io, "../evil"); err == nil {
		t.Fatal("非法块 ID 必须被拒绝")
	}
	if _, err := PreviewFromIO(io, "c9999"); err == nil {
		t.Fatal("不存在的块必须报错")
	} else if err.Error() != "分块不存在：c9999" {
		t.Fatalf("错误文案不符：%v", err)
	}
}

// TestConstraintsViewGroupsConflictsByTermAndType 迁移自 Rust `constraints_view`：
// 冲突按「术语 + 类型」分组、候选值去重、既有锁定译名来源块为空串、未登记类型
// 回落 `other`。
func TestConstraintsViewGroupsConflictsByTermAndType(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("constraints")
	store := testFixedStore(t, appPaths, scope)
	io := NewStoreIo(store)
	artifacts := translate.NewJobArtifacts(io)
	constraints := translate.Constraints{
		Version: 4,
		Terms: []contract.AgentTerm{
			{SourceTerm: "魔法", LockedTranslation: "魔法", TermType: "concept"},
		},
		Style: "冷峻",
		Conflicts: []translate.Conflict{
			{SourceTerm: "魔法", ExistingTranslation: "法术", CandidateTranslation: "魔法", ChunkID: "c0001"},
			{SourceTerm: "魔法", ExistingTranslation: "法术", CandidateTranslation: "魔道", ChunkID: "c0002"},
			{SourceTerm: "未知", ExistingTranslation: "甲", CandidateTranslation: "乙", ChunkID: "c0003"},
		},
		Unresolved: []string{"未知"},
		Frozen:     true,
	}
	if err := artifacts.WriteConstraints(&constraints); err != nil {
		t.Fatalf("写入约束: %v", err)
	}

	view, found, err := ConstraintsViewOf(io, true)
	if err != nil || !found {
		t.Fatalf("读取约束视图: found=%v err=%v", found, err)
	}
	if view.Version != 4 || view.Style != "冷峻" || !view.Frozen || !view.AwaitingConfirmation {
		t.Fatalf("视图标量字段不符：%+v", view)
	}
	if len(view.Terms) != 1 || len(view.Unresolved) != 1 {
		t.Fatalf("术语 / 未解决不符：%+v", view)
	}
	if len(view.Conflicts) != 2 {
		t.Fatalf("应按术语 + 类型分 2 组，实际 %d: %+v", len(view.Conflicts), view.Conflicts)
	}
	first := view.Conflicts[0]
	if first.SourceTerm != "魔法" || first.TermType != "concept" {
		t.Fatalf("第一组身份不符：%+v", first)
	}
	if len(first.Values) != 3 {
		t.Fatalf("第一组应有 3 个去重候选值，实际 %d: %+v", len(first.Values), first.Values)
	}
	if first.Values[0].Value != "法术" || first.Values[0].ChunkID != "" {
		t.Fatalf("既有锁定译名来源块应为空串：%+v", first.Values[0])
	}
	second := view.Conflicts[1]
	if second.TermType != "other" {
		t.Fatalf("未登记类型应回落 other，实际 %q", second.TermType)
	}

	// 约束不存在：返回 found=false（不是错误）。
	missing, foundMissing, err := ConstraintsViewOf(translate.NewMemoryIO(), false)
	if err != nil || foundMissing {
		t.Fatalf("缺失约束应返回 found=false：%+v", missing)
	}
}

// TestIssuesViewSortsBySeverityThenChunkOrder 迁移自 Rust `issues_view`：
// 问题按严重度 + 块顺序 + 片段 + 类型稳定排序，`reviewed` 只统计 pass，
// 未解决块包含 needs_fix 或有阻断问题的块。
func TestIssuesViewSortsBySeverityThenChunkOrder(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("issues")
	store := testFixedStore(t, appPaths, scope)
	io := NewStoreIo(store)
	artifacts := translate.NewJobArtifacts(io)
	seedChunkSource(t, artifacts, "c0001", 1)
	seedChunkSource(t, artifacts, "c0002", 2)
	seedChunkSource(t, artifacts, "c0010", 10)

	// c0001：pass + minor 建议（展示但不计入未解决）。
	if err := artifacts.WriteDraft(&translate.Draft{ChunkID: "c0001", Version: 1}); err != nil {
		t.Fatalf("写入草稿: %v", err)
	}
	if err := artifacts.WriteReview(&translate.Review{
		ChunkID: "c0001", DraftVersion: 1, Verdict: translate.ReviewVerdictPass,
		Issues: []translate.Issue{{SegmentID: "p001-l001-s0", Kind: "wording", Severity: translate.SeverityMinor, Detail: "建议"}},
	}); err != nil {
		t.Fatalf("写入审查: %v", err)
	}
	// c0002：needs_fix + major。
	if err := artifacts.WriteDraft(&translate.Draft{ChunkID: "c0002", Version: 1, NeedsRepair: true}); err != nil {
		t.Fatalf("写入草稿: %v", err)
	}
	if err := artifacts.WriteReview(&translate.Review{
		ChunkID: "c0002", DraftVersion: 1, Verdict: translate.ReviewVerdictNeedsFix,
		Issues: []translate.Issue{{SegmentID: "p001-l001-s0", Kind: "omission", Severity: translate.SeverityMajor, Detail: "漏译"}},
	}); err != nil {
		t.Fatalf("写入审查: %v", err)
	}
	// c0010：needs_fix + critical（控制字符必须被压平）。
	if err := artifacts.WriteReview(&translate.Review{
		ChunkID: "c0010", DraftVersion: 1, Verdict: translate.ReviewVerdictNeedsFix,
		Issues: []translate.Issue{{SegmentID: "p002-l001-s0", Kind: "structure", Severity: translate.SeverityCritical, Detail: "坏\r\n结构"}},
	}); err != nil {
		t.Fatalf("写入审查: %v", err)
	}

	view, err := IssuesViewOf(io, []string{"c0001", "c0002", "c0010"})
	if err != nil {
		t.Fatalf("汇总问题: %v", err)
	}
	if len(view.Issues) != 3 {
		t.Fatalf("应有 3 条问题，实际 %d", len(view.Issues))
	}
	if view.Issues[0].Severity != translate.SeverityCritical || view.Issues[0].ChunkID != "c0010" {
		t.Fatalf("critical 应排最前：%+v", view.Issues[0])
	}
	if view.Issues[1].Severity != translate.SeverityMajor || view.Issues[2].Severity != translate.SeverityMinor {
		t.Fatalf("严重度排序不符：%+v", view.Issues)
	}
	if view.Reviewed != 1 {
		t.Fatalf("只有 pass 计入已审，实际 %d", view.Reviewed)
	}
	if view.Total != 3 {
		t.Fatalf("总数应取计划块数，实际 %d", view.Total)
	}
	if len(view.AffectedChunks) != 3 {
		t.Fatalf("受影响块应有 3 个，实际 %v", view.AffectedChunks)
	}
	if len(view.UnresolvedChunks) != 2 ||
		view.UnresolvedChunks[0] != "c0002" || view.UnresolvedChunks[1] != "c0010" {
		t.Fatalf("未解决块应按块顺序：%v", view.UnresolvedChunks)
	}
	// 块顺序必须按数值（c0010 在 c0002 之后），不能按字符串序。
	if view.AffectedChunks[len(view.AffectedChunks)-1] != "c0010" {
		t.Fatalf("块排序应按数值：%v", view.AffectedChunks)
	}
	// 控制字符被压平，且不含原文 / 译文。
	if got := view.Issues[0].Detail; got != "坏  结构" {
		t.Fatalf("detail 应压平控制字符，实际 %q", got)
	}

	// 其余五种计划排列与直接枚举磁盘的诊断、排序和计数完全一致。
	for _, plan := range [][]string{
		nil, {"c0001", "c0010", "c0002"}, {"c0002", "c0001", "c0010"},
		{"c0002", "c0010", "c0001"}, {"c0010", "c0001", "c0002"}, {"c0010", "c0002", "c0001"},
	} {
		got, err := IssuesViewOf(io, plan)
		if err != nil || !reflect.DeepEqual(got, view) {
			t.Fatalf("问题汇总随计划顺序改变：%v，错误 %v", plan, err)
		}
	}
}

// TestChunkRankParsesNumericSuffix 迁移自 Rust `chunk_rank`：非法 ID 排最后。
func TestChunkRankParsesNumericSuffix(t *testing.T) {
	cases := []struct {
		chunkID string
		want    uint32
	}{
		{"c0001", 1},
		{"c0010", 10},
		{"c9999", 9999},
		{"c", ^uint32(0)},
		{"chunk", ^uint32(0)},
		{"", ^uint32(0)},
		{"c12x", ^uint32(0)},
	}
	for _, tc := range cases {
		if got := ChunkRank(tc.chunkID); got != tc.want {
			t.Errorf("ChunkRank(%q) = %d，期望 %d", tc.chunkID, got, tc.want)
		}
	}
}

// TestPlanIDsFromStoreAndPlanChunkIDsAt 保护计划读取：计划缺失返回空，落盘计划
// 保持顺序，细分派生块不会被排序打乱。
func TestPlanIDsFromStoreAndPlanChunkIDsAt(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("plan-ids")
	store := testFixedStore(t, appPaths, scope)
	if ids := PlanIDsFromStore(store); ids != nil {
		t.Fatalf("计划缺失应返回 nil，实际 %v", ids)
	}
	plan := ChunkPlan{Version: 1, Entries: []PlanEntry{
		{ID: "c0001", Order: 1},
		{ID: "c0002", Order: 2},
		{ID: "c0003", Order: 2},
	}}
	if err := writeJSONAt(store, planPath, plan); err != nil {
		t.Fatalf("写入计划: %v", err)
	}
	want := []string{"c0001", "c0002", "c0003"}
	got := PlanIDsFromStore(store)
	if len(got) != len(want) {
		t.Fatalf("块 ID 数不符：%v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("第 %d 个块 ID 不符：%q vs %q", index, got[index], want[index])
		}
	}
	jobDir := V2JobDir(appPaths.DataDir, scope.NovelID, scope.JobID)
	atDir := PlanChunkIDsAt(jobDir)
	if len(atDir) != len(want) || atDir[2] != "c0003" {
		t.Fatalf("按目录读取计划不符：%v（目录 %s）", atDir, jobDir)
	}
	if ids := PlanChunkIDsAt(""); ids != nil {
		t.Fatalf("空目录应返回 nil，实际 %v", ids)
	}
}

// TestReadManifestAtRequiresMatchingSchema 保护磁盘索引：schema 不符或损坏的清单
// 视为不可读，避免用旧格式数据构造快照。
func TestReadManifestAtRequiresMatchingSchema(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("manifest-at")
	store := testFixedStore(t, appPaths, scope)
	manifest, err := store.ReadManifest()
	if err != nil {
		t.Fatalf("读取 manifest: %v", err)
	}
	// 落盘后按目录读取必须还原相同身份。
	jobDir := V2JobDir(appPaths.DataDir, scope.NovelID, scope.JobID)
	loaded, ok := ReadManifestAt(jobDir)
	if !ok {
		t.Fatal("同目录 manifest 应可读")
	}
	if loaded.JobID != manifest.JobID || loaded.NovelID != manifest.NovelID {
		t.Fatalf("身份不符：%+v", loaded)
	}
	// schema 不符：拒绝。
	otherScope := testJobScope("manifest-at-other")
	otherStore := testFixedStore(t, appPaths, otherScope)
	if err := otherStore.WriteAtomic("manifest.json", []byte(`{"schema":1,"job_id":"x","novel_id":1}`)); err != nil {
		t.Fatalf("写入旧 schema: %v", err)
	}
	otherDir := V2JobDir(appPaths.DataDir, otherScope.NovelID, otherScope.JobID)
	if _, ok := ReadManifestAt(otherDir); ok {
		t.Fatal("schema 不符必须拒绝")
	}
	if _, ok := ReadManifestAt(""); ok {
		t.Fatal("空目录必须返回 false")
	}
}

// TestReadJobInputParsesLegacyRecord 迁移自 Rust `read_input`：title / content 缺失
// 视为失败，tags 非字符串项被跳过，description 可选。
func TestReadJobInputParsesLegacyRecord(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("input")
	store := testFixedStore(t, appPaths, scope)
	body := `{"title":"标题","tags":["a",1,"b"],"description":"简介","content":"正文"}`
	if err := store.WriteAtomic("source/input.json", []byte(body)); err != nil {
		t.Fatalf("写入原文: %v", err)
	}
	input, ok := ReadJobInput(store, 7)
	if !ok {
		t.Fatal("合法原文记录应可读")
	}
	if input.NovelID != 7 || input.Title != "标题" || input.Content != "正文" || input.Description != "简介" {
		t.Fatalf("字段不符：%+v", input)
	}
	if len(input.Tags) != 2 || input.Tags[0] != "a" || input.Tags[1] != "b" {
		t.Fatalf("tags 应过滤非字符串项：%v", input.Tags)
	}
	content, found, err := ReadJobInputContent(store)
	if err != nil || !found || content != "正文" {
		t.Fatalf("正文读取不符：%q found=%v err=%v", content, found, err)
	}

	// content 缺失：整体失败（Rust `?` 语义）。
	if err := store.WriteAtomic("source/input.json", []byte(`{"title":"标题"}`)); err != nil {
		t.Fatalf("写入缺字段原文: %v", err)
	}
	if _, ok := ReadJobInput(store, 7); ok {
		t.Fatal("content 缺失必须整体失败")
	}
	// 文件缺失：found=false 且无错误。
	empty := testFixedStore(t, appPaths, testJobScope("input-empty"))
	if _, found, err := ReadJobInputContent(empty); err != nil || found {
		t.Fatalf("缺失原文应返回 found=false：found=%v err=%v", found, err)
	}
}

// TestMergeReportOKRequiresEveryCheck 迁移自 Rust `merge_report_ok`：任何一项不过
// 都算失败。
func TestMergeReportRejectsEveryFailure(t *testing.T) {
	passing := translate.MergeReport{CoverageOK: true, OrderOK: true}
	if !MergeReportOK(passing) {
		t.Fatal("全过应返回 true")
	}
	cases := map[string]translate.MergeReport{
		"覆盖缺失":  {CoverageOK: false, OrderOK: true},
		"顺序错误":  {CoverageOK: true, OrderOK: false},
		"重复 ID": {CoverageOK: true, OrderOK: true, DuplicateIDs: []string{"x"}},
		"缺失 ID": {CoverageOK: true, OrderOK: true, MissingIDs: []string{"y"}},
		"标记问题":  {CoverageOK: true, OrderOK: true, MarkupIssues: []translate.Issue{{Kind: "markup"}}},
	}
	for name, report := range cases {
		if MergeReportOK(report) {
			t.Errorf("%s 应返回 false", name)
		}
	}
}

// TestModelConfigKeepsKeyOutOfStrings 迁移自 Rust `model_config_never_debugs_the_key`：
// 任何字符串化路径都不得包含 API Key。
func TestModelConfigKeepsKeyOutOfStrings(t *testing.T) {
	model := ModelConfig{
		Format:             "chat_completions",
		BaseURL:            "https://example.com/v1",
		Model:              "m",
		TimeoutSeconds:     60,
		IdleTimeoutSeconds: 10,
		SessionSeed:        "pixiv-tool-novel-1",
	}
	model.SetAPIKey("super-secret-key")
	for _, text := range []string{model.String(), model.GoString()} {
		if strings.Contains(text, "super-secret-key") {
			t.Fatalf("字符串化泄露 Key：%s", text)
		}
	}
	// 校验顺序与文案：空基址 → URL 无效；零超时 → 超时必须大于 0。
	empty := ModelConfig{Format: "chat_completions", Model: "m", TimeoutSeconds: 1}
	if _, err := empty.NewClient(); err == nil || err.Error() != "翻译 API URL 无效" {
		t.Fatalf("空基址文案不符：%v", err)
	}
	noTimeout := ModelConfig{Format: "chat_completions", BaseURL: "https://example.com/v1", Model: "m"}
	if _, err := noTimeout.NewClient(); err == nil || err.Error() != "翻译超时时间必须大于 0" {
		t.Fatalf("零超时文案不符：%v", err)
	}
}

// TestModelConfigRequestParamsMoveChatCap 保护请求参数归一化：Chat 把等值上限
// 从 `max_completion_tokens` 取出，避免两个上限字段同时下发。
func TestModelConfigRequestParamsMoveChatCap(t *testing.T) {
	chat := ModelConfig{Format: "chat_completions", Extra: map[string]any{"max_completion_tokens": float64(4096)}}
	cap, params, err := chat.RequestParams(100)
	if err != nil {
		t.Fatalf("Chat 参数: %v", err)
	}
	if cap == nil || *cap != 4096 {
		t.Fatalf("Chat 上限应取 4096，实际 %v", cap)
	}
	if _, present := params["max_completion_tokens"]; present {
		t.Fatal("Chat 上限字段应被移除")
	}
	responses := ModelConfig{Format: "responses", Extra: map[string]any{}}
	cap, params, err = responses.RequestParams(100)
	if err != nil {
		t.Fatalf("Responses 参数: %v", err)
	}
	if cap == nil || *cap == 0 {
		t.Fatalf("Responses 应有 typed 上限，实际 %v", cap)
	}
	if _, present := params["max_output_tokens"]; present {
		t.Fatal("Responses 上限应走 typed 字段")
	}
}

// seedChunkSource 写入单块原文（视图测试辅助；与 prepare_source 落盘同形）。
func seedChunkSource(t *testing.T, artifacts *translate.JobArtifacts, chunkID string, order uint32) {
	t.Helper()
	chunk := translate.Chunk{
		ID:       chunkID,
		Order:    order,
		Segments: []translate.SourceSegment{{ID: "p001-l001-s0", Text: "原文", Kind: translate.SegmentKindText}},
	}
	if err := artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块 %s: %v", chunkID, err)
	}
}

// seedSilentChunk 只写块原文（无草稿 / 审查）。
func seedSilentChunk(t *testing.T, io *StoreIo, chunkID string) {
	t.Helper()
	seedChunkSource(t, translate.NewJobArtifacts(io), chunkID, 2)
}
