package translation

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// newReadFixture 构造一个单测用 JobContext（真实 Job 目录、无 supervisor、
// 不触网）。读类工具只经产物访问器与计划缓存访问上下文。
func newReadFixture(t *testing.T) *JobContext {
	t.Helper()
	return testJobContext(t, testPaths(t), testSettings(), testJobScope("read-tools"), nil)
}

// toolErrorPayload 解析结构化工具错误的 JSON 载荷。
func toolErrorPayload(t *testing.T, err error) map[string]any {
	t.Helper()
	toolErr, ok := err.(*agent.ToolError)
	if !ok {
		t.Fatalf("期望结构化工具错误，实际 %T: %v", err, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(toolErr.Payload()), &payload); err != nil {
		t.Fatalf("错误载荷应是 JSON: %v", err)
	}
	return payload
}

// quoteJSON 把字符串编码为 JSON 字面量（构造工具参数文本）。
func quoteJSON(value string) string {
	encoded, err := marshalCompact(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

// TestEstimateChunkReadTokensCountsContextAndConstraints 保护超限判定的口径：
// 上下文与约束载荷必须计入，否则子 Agent 会拿到看似可读、实际被截断的块。
func TestEstimateChunkReadTokensCountsContextAndConstraints(t *testing.T) {
	chunk := translate.Chunk{
		ID:          "c0001",
		Order:       1,
		Segments:    []translate.SourceSegment{{ID: "p001-l000-s0", Text: "アリスは森へ向かった。", Kind: translate.SegmentKindText}},
		PrevContext: strings.Repeat("前", 100),
		NextContext: strings.Repeat("後", 100),
		Chars:       12,
	}
	withoutContext := estimateChunkReadTokens(&chunk, false, nil)
	withContext := estimateChunkReadTokens(&chunk, true, nil)
	if withContext <= withoutContext {
		t.Fatalf("邻接上下文必须计入估算: %d vs %d", withoutContext, withContext)
	}
	// 结构外壳固定 +128；按块字符数（Chars）与上下文字符数统一加 10% 余量。
	if want := chunk.Chars*11/10 + 128; withoutContext != want {
		t.Fatalf("无上下文估算不符: got %d want %d", withoutContext, want)
	}
	if want := (chunk.Chars+200)*11/10 + 128; withContext != want {
		t.Fatalf("带上下文估算不符: got %d want %d", withContext, want)
	}

	constraints := &translate.Constraints{
		Version: 1,
		Terms: []translate.AgentTerm{
			{SourceTerm: "アリス", LockedTranslation: "爱丽丝", TermType: "character"},
			{SourceTerm: "ボブ", LockedTranslation: "鲍勃", TermType: "character"},
		},
		Style:  "第三人称、口语化",
		Frozen: true,
	}
	withConstraints := estimateChunkReadTokens(&chunk, false, constraints)
	if withConstraints <= withoutContext {
		t.Fatalf("约束载荷必须计入估算: %d vs %d", withConstraints, withoutContext)
	}
	// 无关术语不进载荷：只锁一个不相关的术语时增量应更小。
	unrelated := &translate.Constraints{
		Version: 1,
		Terms: []translate.AgentTerm{
			{SourceTerm: "ボブ", LockedTranslation: "鲍勃", TermType: "character"},
		},
		Style:  "第三人称、口语化",
		Frozen: true,
	}
	if estimateChunkReadTokens(&chunk, false, unrelated) >= withConstraints {
		t.Fatal("无关术语不应计入载荷，估算应更小")
	}
}

// TestRelevantTermsFiltersBySourceTextAndCaps 保护载荷只带本块相关术语：
// 无关术语会放大体积并误导模型。
func TestRelevantTermsFiltersBySourceTextAndCaps(t *testing.T) {
	chunk := translate.Chunk{
		ID:       "c0001",
		Segments: []translate.SourceSegment{{ID: "p001-l000-s0", Text: "アリスは森へ向かった。", Kind: translate.SegmentKindText}},
	}
	constraints := &translate.Constraints{
		Terms: []translate.AgentTerm{
			{SourceTerm: "アリス", LockedTranslation: "爱丽丝", TermType: "character"},
			{SourceTerm: "ボブ", LockedTranslation: "鲍勃", TermType: "character"},
			{SourceTerm: "森", LockedTranslation: "森林", TermType: "place", Aliases: []string{"森の中"}},
		},
	}
	terms := relevantTerms(&chunk, constraints)
	if len(terms) != 2 {
		t.Fatalf("只应返回本块出现的术语: %v", terms)
	}
	if terms[0]["source_term"] != "アリス" || terms[0]["locked_translation"] != "爱丽丝" {
		t.Fatalf("术语字段不符: %v", terms[0])
	}
	if _, exists := terms[0]["aliases"]; exists {
		t.Fatal("载荷不得回传别名（放大体积）")
	}

	// 别名命中同样视为相关（模型给出的别名也是同一实体）。
	aliasChunk := translate.Chunk{
		ID:       "c0002",
		Segments: []translate.SourceSegment{{ID: "p002-l000-s0", Text: "森の中を歩いた。", Kind: translate.SegmentKindText}},
	}
	aliasTerms := relevantTerms(&aliasChunk, constraints)
	if len(aliasTerms) != 1 || aliasTerms[0]["source_term"] != "森" {
		t.Fatalf("别名命中应返回对应术语: %v", aliasTerms)
	}

	// 最多 80 条：超出部分不再回传。
	many := &translate.Constraints{Terms: make([]translate.AgentTerm, 0, 200)}
	for i := 0; i < 200; i++ {
		many.Terms = append(many.Terms, translate.AgentTerm{
			SourceTerm:        "アリス",
			LockedTranslation: "爱丽丝",
			TermType:          "character",
		})
	}
	if got := len(relevantTerms(&chunk, many)); got != 80 {
		t.Fatalf("术语上限应为 80: %d", got)
	}
}

// TestChunkSummaryReportsArtifactState 保护摘要工具的返回形状：
// 协调者靠它判断哪块还缺扫描 / 翻译 / 审查，字段缺失会让决策失真。
func TestChunkSummaryReportsArtifactState(t *testing.T) {
	ctx := newReadFixture(t)
	artifacts := ctx.artifacts

	chunk := translate.Chunk{
		ID:    "c0001",
		Order: 1,
		Segments: []translate.SourceSegment{
			{ID: "p001-l000-s0", Text: "こんにちは", Kind: translate.SegmentKindText},
			{ID: "p001-l001-s0", Text: "[pixivimage:1]", Kind: translate.SegmentKindMarkup},
			{ID: "p002-l000-s0", Text: "さようなら", Kind: translate.SegmentKindText},
		},
		Chars: 18,
	}
	if err := artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写分块: %v", err)
	}
	summary := chunkSummary(ctx, &chunk)
	if summary["chunk_id"] != "c0001" || summary["order"] != uint32(1) {
		t.Fatalf("摘要基本字段不符: %v", summary)
	}
	if summary["segments"] != 3 || summary["translatable"] != 2 {
		t.Fatalf("片段计数不符: %v", summary)
	}
	if pages, ok := summary["pages"].([]uint32); !ok || len(pages) != 2 || pages[0] != 1 || pages[1] != 2 {
		t.Fatalf("页号应去重升序: %v", summary["pages"])
	}
	if summary["scanned"] != false || summary["reviewed"] != false {
		t.Fatalf("未扫描 / 未审查时标记应为 false: %v", summary)
	}
	if summary["style"] != "" || summary["review_verdict"] != "" {
		t.Fatalf("缺产物时空字段: %v", summary)
	}
	if terms, ok := summary["terms"].([]map[string]any); !ok || len(terms) != 0 {
		t.Fatalf("缺扫描时 terms 应为空数组: %v", summary["terms"])
	}

	// 写入扫描 + 草稿 + 审查后，摘要反映真实状态。
	note := translate.ScanNote{
		ChunkID:    "c0001",
		Terms:      []translate.AgentTerm{{SourceTerm: "こんにちは", LockedTranslation: "你好", TermType: "phrase"}},
		Style:      "口语化",
		Confidence: translate.ConfidenceHigh,
	}
	if err := artifacts.WriteScan(&note); err != nil {
		t.Fatalf("写扫描: %v", err)
	}
	draft := translate.Draft{
		ChunkID:     "c0001",
		Version:     2,
		Segments:    []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "你好"}},
		Reviewed:    true,
		NeedsRepair: true,
	}
	if err := artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写草稿: %v", err)
	}
	review := translate.Review{
		ChunkID:      "c0001",
		DraftVersion: 2,
		Verdict:      translate.ReviewVerdictNeedsFix,
		Issues: []translate.Issue{
			{SegmentID: "p001-l000-s0", Kind: "fluency", Severity: translate.SeverityMajor, Detail: "不顺"},
		},
	}
	if err := artifacts.WriteReview(&review); err != nil {
		t.Fatalf("写审查: %v", err)
	}
	summary = chunkSummary(ctx, &chunk)
	if summary["scanned"] != true || summary["confidence"] != "high" || summary["style"] != "口语化" {
		t.Fatalf("扫描状态不符: %v", summary)
	}
	if summary["draft_version"] != uint64(2) || summary["reviewed"] != true || summary["needs_repair"] != true {
		t.Fatalf("草稿状态不符: %v", summary)
	}
	if summary["review_verdict"] != "needs_fix" || summary["issues"] != 1 {
		t.Fatalf("审查状态不符: %v", summary)
	}
}

// TestReadChunkPayloadSeparatesTooLargeCases 迁移自 Rust
// `oversized_chunk_reports_chunk_too_large_and_classifies_input_too_large`：
// 连全文都读不下与只有带上下文才读不下必须给出不同提示，前者交给派发层细分。
func TestReadChunkPayloadSeparatesTooLargeCases(t *testing.T) {
	ctx := newReadFixture(t)
	artifacts := ctx.artifacts

	oversized := translate.Chunk{
		ID:    "c0001",
		Order: 1,
		Segments: []translate.SourceSegment{
			{ID: "p001-l000-s0", Text: strings.Repeat("あ", 9_000), Kind: translate.SegmentKindText},
		},
		PrevContext: strings.Repeat("前", 200),
		Chars:       9_000,
	}
	if err := artifacts.WriteChunk(&oversized); err != nil {
		t.Fatalf("写超限块: %v", err)
	}

	// 不带上下文也超限：结构化错误 + 提示等待细分。
	_, err := readChunkPayload(ctx, "c0001", false)
	payload := toolErrorPayload(t, err)
	inner := payload["error"].(map[string]any)
	if inner["code"] != "chunk_too_large" {
		t.Fatalf("超限块应报 chunk_too_large: %v", payload)
	}
	if !strings.Contains(inner["message"].(string), "细分") {
		t.Fatalf("全文超限应提示等待细分: %v", inner["message"])
	}
	if payload["limit"] != float64(toolResultTokenLimit) {
		t.Fatalf("错误应带 limit: %v", payload["limit"])
	}
	if estimate, ok := payload["token_estimate"].(float64); !ok || estimate <= 8_192 {
		t.Fatalf("错误应带超限估算: %v", payload["token_estimate"])
	}
	if payload["chunk_id"] != "c0001" {
		t.Fatalf("错误应点名块: %v", payload["chunk_id"])
	}

	// 派发预检：超限块必须映射为 input_too_large，派发层据此细分。
	if err := ensureChunkReadable(ctx, &oversized); err == nil {
		t.Fatal("超限块应被预检拦截")
	} else if runErr, ok := err.(*agent.RunError); !ok || runErr.Kind != agent.RunErrorKindInputTooLarge {
		t.Fatalf("预检错误应是 input_too_large: %v", err)
	}

	// 只有带上下文才超限的块：提示去掉上下文即可。
	text := strings.Repeat("あ", 7_000)
	contextOnly := translate.Chunk{
		ID:    "c0002",
		Order: 2,
		Segments: []translate.SourceSegment{
			{ID: "p002-l000-s0", Text: text, Kind: translate.SegmentKindText},
		},
		PrevContext: strings.Repeat("前", 600),
		NextContext: strings.Repeat("後", 600),
		Chars:       uint32(len([]rune(text))),
	}
	if err := artifacts.WriteChunk(&contextOnly); err != nil {
		t.Fatalf("写上下文超限块: %v", err)
	}
	if _, err := readChunkPayload(ctx, "c0002", false); err != nil {
		t.Fatalf("不带上下文应可读: %v", err)
	}
	_, err = readChunkPayload(ctx, "c0002", true)
	payload = toolErrorPayload(t, err)
	if message, _ := payload["error"].(map[string]any)["message"].(string); !strings.Contains(message, "include_context=false") {
		t.Fatalf("应提示去掉上下文: %v", message)
	}

	// 未知块与正常块的分支。
	if _, err := readChunkPayload(ctx, "c9999", false); err == nil {
		t.Fatal("未知块应报错")
	} else if code := toolErrorPayload(t, err)["error"].(map[string]any)["code"]; code != "unknown_chunk" {
		t.Fatalf("未知块错误码不符: %v", code)
	}
	small := translate.Chunk{
		ID:       "c0003",
		Order:    3,
		Segments: []translate.SourceSegment{{ID: "p003-l000-s0", Text: "こんにちは", Kind: translate.SegmentKindText}},
		Chars:    5,
	}
	if err := artifacts.WriteChunk(&small); err != nil {
		t.Fatalf("写普通块: %v", err)
	}
	if err := ensureChunkReadable(ctx, &small); err != nil {
		t.Fatalf("普通块应放行: %v", err)
	}
}

// TestReadChunkPayloadCarriesConstraintsAndHidesContext 迁移自 Rust
// `read_chunk_carries_constraints_and_prompt_stays_clean` 的工具侧断言：
// 约束经工具结果进入会话，include_context=false 时不带邻接上下文。
func TestReadChunkPayloadCarriesConstraintsAndHidesContext(t *testing.T) {
	ctx := newReadFixture(t)
	artifacts := ctx.artifacts
	chunk := translate.Chunk{
		ID:          "c0001",
		Order:       1,
		Segments:    []translate.SourceSegment{{ID: "p001-l000-s0", Text: "アリスは森へ向かった。", Kind: translate.SegmentKindText}},
		PrevContext: "前文",
		NextContext: "后文",
		Chars:       12,
	}
	if err := artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写分块: %v", err)
	}

	// 冻结前：terms 为空数组、style 为空串。
	text, err := readChunkPayload(ctx, "c0001", false)
	if err != nil {
		t.Fatalf("读取成功: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("载荷应是 JSON: %v", err)
	}
	if terms, ok := payload["terms"].([]any); !ok || len(terms) != 0 {
		t.Fatalf("冻结前 terms 应为空数组: %v", payload["terms"])
	}
	if payload["style"] != "" {
		t.Fatalf("冻结前 style 应为空串: %v", payload["style"])
	}
	contextPayload, _ := payload["context"].(map[string]any)
	if contextPayload["prev"] != "" || contextPayload["next"] != "" {
		t.Fatalf("不含上下文时 prev/next 应为空串: %v", contextPayload)
	}
	segments, _ := payload["segments"].([]any)
	if len(segments) != 1 {
		t.Fatalf("片段数不符: %v", segments)
	}
	segment := segments[0].(map[string]any)
	if segment["page"] != float64(1) || segment["line"] != float64(0) || segment["kind"] != "text" {
		t.Fatalf("片段字段不符: %v", segment)
	}

	// 带上下文时返回邻接窗口。
	text, err = readChunkPayload(ctx, "c0001", true)
	if err != nil {
		t.Fatalf("读取成功: %v", err)
	}
	payload = map[string]any{}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("载荷应是 JSON: %v", err)
	}
	contextPayload, _ = payload["context"].(map[string]any)
	if contextPayload["prev"] != "前文" || contextPayload["next"] != "后文" {
		t.Fatalf("邻接上下文不符: %v", contextPayload)
	}

	// 冻结后：只返回源词出现在本块的术语，风格随载荷返回。
	constraints := translate.Constraints{
		Version: 1,
		Terms: []translate.AgentTerm{
			{SourceTerm: "アリス", LockedTranslation: "爱丽丝", TermType: "character"},
			{SourceTerm: "ボブ", LockedTranslation: "鲍勃", TermType: "character"},
		},
		Style:  "第三人称、口语化",
		Frozen: true,
	}
	if err := artifacts.WriteConstraints(&constraints); err != nil {
		t.Fatalf("写约束: %v", err)
	}
	text, err = readChunkPayload(ctx, "c0001", false)
	if err != nil {
		t.Fatalf("读取成功: %v", err)
	}
	payload = map[string]any{}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("载荷应是 JSON: %v", err)
	}
	terms, _ := payload["terms"].([]any)
	if len(terms) != 1 {
		t.Fatalf("无关术语不进入载荷: %v", terms)
	}
	first := terms[0].(map[string]any)
	if first["source_term"] != "アリス" || first["locked_translation"] != "爱丽丝" {
		t.Fatalf("术语字段不符: %v", first)
	}
	if payload["style"] != "第三人称、口语化" {
		t.Fatalf("风格应随载荷返回: %v", payload["style"])
	}
}

// TestChunkResultEstimatorOnlyChargesReadChunk 保护单轮预算：
// 只有 read_chunk 参与估算，无效参数与未知块返回 0（小结果）。
func TestChunkResultEstimatorOnlyChargesReadChunk(t *testing.T) {
	ctx := newReadFixture(t)
	chunk := translate.Chunk{
		ID:          "c0001",
		Order:       1,
		Segments:    []translate.SourceSegment{{ID: "p001-l000-s0", Text: strings.Repeat("あ", 500), Kind: translate.SegmentKindText}},
		PrevContext: strings.Repeat("前", 100),
		Chars:       500,
	}
	if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写分块: %v", err)
	}
	estimator := NewChunkResultEstimator(ctx)
	if got := estimator.Estimate("read_chunk_summary", `{"chunk_ids":["c0001"]}`); got != 0 {
		t.Fatalf("其余工具不应计入预算: %d", got)
	}
	if got := estimator.Estimate("read_chunk", `{"chunk_id":"c9999"}`); got != 0 {
		t.Fatalf("未知块应返回 0: %d", got)
	}
	if got := estimator.Estimate("read_chunk", `{not json`); got != 0 {
		t.Fatalf("非法参数应返回 0: %d", got)
	}
	if got := estimator.Estimate("read_chunk", `{}`); got != 0 {
		t.Fatalf("缺 chunk_id 应返回 0: %d", got)
	}
	withoutContext := estimator.Estimate("read_chunk", `{"chunk_id":"c0001"}`)
	withContext := estimator.Estimate("read_chunk", `{"chunk_id":"c0001","include_context":true}`)
	if withoutContext == 0 {
		t.Fatal("read_chunk 应计入预算")
	}
	if withContext <= withoutContext {
		t.Fatalf("带上下文估算应更大: %d vs %d", withContext, withoutContext)
	}
}

// TestLoadResourceToolRejectsUnknownIDs 保护资源白名单：模型只能用固定 ID，
// 不能读任意路径，也不能读系统提示词。
func TestLoadResourceToolRejectsUnknownIDs(t *testing.T) {
	tool := loadResourceTool()
	if tool.Name != "load_resource" {
		t.Fatalf("工具名不符: %q", tool.Name)
	}
	if _, err := tool.Run(t.Context(), `{"resource_id":"skill:smart-translator"}`); err != nil {
		t.Fatalf("已知资源应可加载: %v", err)
	}
	for _, id := range []string{"prompt:system", "../../etc/passwd", "reference:domain-unknown", ""} {
		_, err := tool.Run(t.Context(), `{"resource_id":`+quoteJSON(id)+`}`)
		if err == nil {
			t.Fatalf("资源 %q 应被拒绝", id)
		}
		toolErr, ok := err.(*agent.ToolError)
		if !ok {
			t.Fatalf("应是结构化工具错误: %v", err)
		}
		if toolErr.Code != "unknown_resource" && toolErr.Code != "invalid_args" {
			t.Fatalf("错误码不符: %s", toolErr.Code)
		}
	}
	if _, err := tool.Run(t.Context(), `{}`); err == nil {
		t.Fatal("缺参数应报错")
	}
}
