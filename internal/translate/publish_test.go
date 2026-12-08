package translate

import (
	"strings"
	"testing"
)

// publishLine 构造一行：行号 + 文本 + 片段类型（ID 由 SegmentID 生成）。
func publishLine(page, number uint32, text string, kind SegmentKind) SourceLine {
	return SourceLine{
		Line: number,
		Text: text,
		Segments: []SourceSegment{{
			ID:   SegmentID(page, number, 0),
			Text: text,
			Kind: kind,
		}},
	}
}

// publishDoc 构造两页示例文档：第 1 页含章节 / ruby / 跳转 / 图片，第 2 页一行正文。
func publishDoc() SourceDoc {
	return SourceDoc{
		Pages: []SourcePage{
			{
				Page: 1,
				Text: "[chapter:第一话]\n[rb:漢字>かんじ]です\n[jump:1]\n[pixivimage:9]",
				Lines: []SourceLine{
					publishLine(1, 0, "[chapter:第一话]", SegmentKindChapter),
					publishLine(1, 1, "[rb:漢字>かんじ]です", SegmentKindRuby),
					publishLine(1, 2, "[jump:1]", SegmentKindMarkup),
					publishLine(1, 3, "[pixivimage:9]", SegmentKindMarkup),
				},
			},
			{
				Page: 2,
				Text: "尾巴",
				Lines: []SourceLine{
					publishLine(2, 0, "尾巴", SegmentKindText),
				},
			},
		},
		InputHash:      "hash",
		TargetLanguage: "zh-CN",
	}
}

// publishTranslations 是示例文档的全量译文。
func publishTranslations() map[uint32][]TranslatedLine {
	return map[uint32][]TranslatedLine{
		1: {
			{Line: 0, Text: "[chapter:第一章]"},
			{Line: 1, Text: "[rb:汉字>kanji]呀"},
		},
		2: {{Line: 0, Text: "尾巴译文"}},
	}
}

func TestRenderMarkdownFollowsExporterRules(t *testing.T) {
	markdown := RenderMarkdown(&SourceDoc{}, nil)
	_ = markdown // 空文档渲染空串，不 panic

	doc := publishDoc()
	out := RenderMarkdown(&doc, publishTranslations())
	for _, want := range []string{"## 第一章", "汉字(kanji)呀", "<!-- 图片占位 -->", "\n---\n", "尾巴译文"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Markdown 应包含 %q，得到：\n%s", want, out)
		}
	}
	if strings.Contains(out, "[jump:1]") {
		t.Fatalf("跳转标记行应删除，得到：\n%s", out)
	}
}

func TestRenderMarkdownFallsBackToSource(t *testing.T) {
	doc := publishDoc()
	out := RenderMarkdown(&doc, nil)
	for _, want := range []string{"## 第一话", "漢字(かんじ)です", "尾巴"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺译文应回退原文，缺少 %q，得到：\n%s", want, out)
		}
	}
}

func TestRenderTxtUsesPlainRules(t *testing.T) {
	doc := publishDoc()
	out := RenderTxt(&doc, publishTranslations())
	if !strings.Contains(out, "\n第一章\n") {
		t.Fatalf("纯文本章节标题应独占一行，得到：\n%s", out)
	}
	if strings.Contains(out, "## ") {
		t.Fatalf("纯文本不得含 Markdown 标题，得到：\n%s", out)
	}
	if !strings.Contains(out, "汉字(kanji)呀") || !strings.Contains(out, "（图片占位）") {
		t.Fatalf("ruby 转换与图片占位应保留，得到：\n%s", out)
	}
	if strings.Contains(out, "[jump:1]") {
		t.Fatal("跳转标记行应删除")
	}
	// 页分隔是空行：图片占位行与下一页之间至少两个换行。
	if !strings.Contains(out, "\n\n\n尾巴译文") {
		t.Fatalf("页间应以空行分隔，得到：\n%s", out)
	}
}

func TestRenderTxtFallsBackToSource(t *testing.T) {
	doc := publishDoc()
	out := RenderTxt(&doc, nil)
	for _, want := range []string{"\n第一话\n", "漢字(かんじ)です", "尾巴"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺译文应回退原文，缺少 %q，得到：\n%s", want, out)
		}
	}
}

func TestRenderMarkupKeepsMarkersForEPUB(t *testing.T) {
	doc := publishDoc()
	out := RenderMarkup(&doc, publishTranslations())
	if !strings.Contains(out, "[chapter:第一章]") {
		t.Fatalf("章节标记应保留，得到：\n%s", out)
	}
	if !strings.Contains(out, "[rb:汉字>kanji]呀") {
		t.Fatalf("ruby 标记应原样保留，得到：\n%s", out)
	}
	if strings.Contains(out, "汉字(kanji)") {
		t.Fatal("Markup 风格不得做 rb 括注转换")
	}
	if !strings.Contains(out, "[pixivimage:9]") {
		t.Fatalf("图片标记行应原样保留，得到：\n%s", out)
	}
	if strings.Contains(out, "[jump:1]") {
		t.Fatal("跳转标记行仍应删除")
	}
	if !strings.Contains(out, "\n[newpage]\n") {
		t.Fatalf("页间应插入整行 [newpage]，得到：\n%s", out)
	}
	if !strings.Contains(out, "尾巴译文") {
		t.Fatal("正文译文应保留")
	}
}

func TestRenderMarkupFallsBackToSource(t *testing.T) {
	doc := publishDoc()
	out := RenderMarkup(&doc, nil)
	for _, want := range []string{"[chapter:第一话]", "[rb:漢字>かんじ]です", "尾巴"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺译文应回退原文，缺少 %q，得到：\n%s", want, out)
		}
	}
}

func TestApplyRBKeepsUnmatchedMarkers(t *testing.T) {
	cases := map[string]string{
		"漢字に[rb:漢字>かんじ]ルビ":    "漢字に漢字(かんじ)ルビ",
		"[rb:戦>いく]もの":         "戦(いく)もの",
		"[rb:青>あお]と[rb:赤>あか]": "青(あお)と赤(あか)",
		"a[rb:x":              "a[rb:x",
		"a[rb:x>]b":           "a[rb:x>]b",
		"前[rb:漢字>かんじ]后":       "前漢字(かんじ)后",
	}
	for input, want := range cases {
		if got := applyRB(input); got != want {
			t.Fatalf("applyRB(%q) = %q，期望 %q", input, got, want)
		}
	}
}

func TestTranslationFilenameSuffix(t *testing.T) {
	cases := map[string]string{
		"zh-CN":   "CN",
		"zh-TW":   "TW",
		"zh-HK":   "CN",
		"en":      "EN",
		"ja":      "JA",
		"ru":      "RU",
		" zh-cn ": "CN",
		"":        "CN",
		"zh_TW":   "TW",
		"en-US":   "EN",
	}
	for input, want := range cases {
		if got := TranslationFilenameSuffix(input); got != want {
			t.Fatalf("TranslationFilenameSuffix(%q) = %q，期望 %q", input, got, want)
		}
	}
}

// publishChunk 构造单片段文本块。
func publishChunk(id string, order uint32, segmentID, text string) Chunk {
	return Chunk{
		ID:       id,
		Order:    order,
		Segments: []SourceSegment{{ID: segmentID, Text: text, Kind: SegmentKindText}},
	}
}

// publishDraft 构造已审查的合法草稿（version 1）。
func publishDraft(chunkID, segmentID, text string) Draft {
	return Draft{
		ChunkID:  chunkID,
		Version:  1,
		Segments: []TranslatedSegment{{ID: segmentID, Text: text}},
		Reviewed: true,
	}
}

// passReview 构造通过的审查结论。
func passReview(chunkID string) Review {
	return Review{ChunkID: chunkID, DraftVersion: 1, Verdict: ReviewVerdictPass, Issues: []Issue{}, Notes: ""}
}

// passingGlobalReview 构造通过的整体复核。
func passingGlobalReview() *GlobalReview {
	return &GlobalReview{Passed: true, SampleChunkIDs: []string{"c0001"}, Notes: ""}
}

func TestPublishStatusRequiresEveryReviewAndGlobalPass(t *testing.T) {
	chunks := []Chunk{publishChunk("c0001", 1, "p001-l000-s0", "正文")}
	drafts := []Draft{publishDraft("c0001", "p001-l000-s0", "译文")}
	reviews := []Review{passReview("c0001")}

	if got := ComputePublishStatus(chunks, drafts, reviews, passingGlobalReview()); got != PublishStatusComplete {
		t.Fatalf("全部通过应为 complete，得到 %s", got)
	}
	if got := ComputePublishStatus(chunks, drafts, reviews, nil); got != PublishStatusPartial {
		t.Fatalf("缺整体复核应为 partial，得到 %s", got)
	}
	failed := passingGlobalReview()
	failed.Passed = false
	if got := ComputePublishStatus(chunks, drafts, reviews, failed); got != PublishStatusNeedsAttention {
		t.Fatalf("整体复核失败应为 needs_attention，得到 %s", got)
	}
	if got := ComputePublishStatus(nil, nil, nil, passingGlobalReview()); got != PublishStatusNeedsAttention {
		t.Fatalf("空块列表应为 needs_attention，得到 %s", got)
	}
}

func TestPublishStatusSeverityGating(t *testing.T) {
	chunks := []Chunk{publishChunk("c0001", 1, "p001-l000-s0", "正文")}
	drafts := []Draft{publishDraft("c0001", "p001-l000-s0", "译文")}

	// pass + minor：minor 只展示，不阻塞发布。
	minor := passReview("c0001")
	minor.Issues = []Issue{{SegmentID: "p001-l000-s0", Kind: "style", Severity: SeverityMinor, Detail: "语序可更自然"}}
	if got := ComputePublishStatus(chunks, drafts, []Review{minor}, passingGlobalReview()); got != PublishStatusComplete {
		t.Fatalf("pass + minor 应可发布，得到 %s", got)
	}
	if pages := ComputeReviewedPages(chunks, drafts, []Review{minor}); !equalUint32(pages.Ready, []uint32{1}) {
		t.Fatalf("pass + minor 的页应就绪，得到 %+v", pages)
	}

	// pass + blocking（submit_review 已拒绝，这里是确定性兜底）。
	for _, severity := range []Severity{SeverityMajor, SeverityCritical} {
		review := passReview("c0001")
		review.Issues = []Issue{{SegmentID: "p001-l000-s0", Kind: "mistranslation", Severity: severity, Detail: "情节错误"}}
		if got := ComputePublishStatus(chunks, drafts, []Review{review}, passingGlobalReview()); got != PublishStatusNeedsAttention {
			t.Fatalf("pass + %s 必须阻断发布，得到 %s", severity, got)
		}
		if pages := ComputeReviewedPages(chunks, drafts, []Review{review}); len(pages.Ready) != 0 {
			t.Fatalf("pass + %s 的页不得就绪，得到 %+v", severity, pages)
		}
	}

	// needs_fix + critical：需要处理。
	fix := Review{
		ChunkID: "c0001", DraftVersion: 1, Verdict: ReviewVerdictNeedsFix,
		Issues: []Issue{{SegmentID: "p001-l000-s0", Kind: "mistranslation", Severity: SeverityCritical, Detail: "关键情节错误"}},
		Notes:  "",
	}
	if got := ComputePublishStatus(chunks, drafts, []Review{fix}, nil); got != PublishStatusNeedsAttention {
		t.Fatalf("needs_fix + critical 应为 needs_attention，得到 %s", got)
	}
}

func TestPublishStatusNeedsRepairOrStructureFailure(t *testing.T) {
	chunks := []Chunk{publishChunk("c0001", 1, "p001-l000-s0", "正文")}

	repair := publishDraft("c0001", "p001-l000-s0", "译文")
	repair.NeedsRepair = true
	if got := ComputePublishStatus(chunks, []Draft{repair}, nil, nil); got != PublishStatusNeedsAttention {
		t.Fatalf("needs_repair 应为 needs_attention，得到 %s", got)
	}

	broken := Draft{ChunkID: "c0001", Version: 1, Segments: []TranslatedSegment{}}
	if got := ComputePublishStatus(chunks, []Draft{broken}, nil, nil); got != PublishStatusNeedsAttention {
		t.Fatalf("结构校验失败应为 needs_attention，得到 %s", got)
	}

	// 尚未译出：partial，而不是 needs_attention。
	if got := ComputePublishStatus(chunks, nil, nil, nil); got != PublishStatusPartial {
		t.Fatalf("缺草稿应为 partial，得到 %s", got)
	}

	// 审查版本与草稿不匹配：partial。
	stale := passReview("c0001")
	stale.DraftVersion = 0
	if got := ComputePublishStatus(chunks, []Draft{publishDraft("c0001", "p001-l000-s0", "译文")}, []Review{stale}, nil); got != PublishStatusPartial {
		t.Fatalf("过期审查应为 partial，得到 %s", got)
	}
}

func TestPublishStatusHonoursExplicitTargetLanguage(t *testing.T) {
	chunks := []Chunk{publishChunk("c0001", 1, "p001-l000-s0", "これはテストです")}
	drafts := []Draft{publishDraft("c0001", "p001-l000-s0", "これはテストです")}
	reviews := []Review{passReview("c0001")}
	global := passingGlobalReview()

	// 自动判断不会把纯假名译文当作中文残留。
	if got := ComputePublishStatus(chunks, drafts, reviews, global); got != PublishStatusComplete {
		t.Fatalf("自动判断应为 complete，得到 %s", got)
	}
	// 显式中文目标时，假名残留使草稿校验失败。
	zh := "zh-CN"
	if got := PublishStatusWithLanguage(chunks, drafts, reviews, global, &zh); got != PublishStatusNeedsAttention {
		t.Fatalf("显式中文目标应为 needs_attention，得到 %s", got)
	}
}

func TestReviewedPagesRequireReviewedCleanChunks(t *testing.T) {
	chunks := []Chunk{
		publishChunk("c0001", 1, "p001-l000-s0", "正文一"),
		publishChunk("c0002", 2, "p002-l000-s0", "正文二"),
	}
	drafts := []Draft{
		publishDraft("c0001", "p001-l000-s0", "译文一"),
		publishDraft("c0002", "p002-l000-s0", "译文二"),
	}

	// 只有第一块有审查结论。
	pages := ComputeReviewedPages(chunks, drafts, []Review{passReview("c0001")})
	if !equalUint32(pages.Ready, []uint32{1}) || !equalUint32(pages.Pending, []uint32{2}) {
		t.Fatalf("只有第一块就绪，得到 %+v", pages)
	}

	// 第二块补齐后两页都就绪。
	pages = ComputeReviewedPages(chunks, drafts, []Review{passReview("c0001"), passReview("c0002")})
	if !equalUint32(pages.Ready, []uint32{1, 2}) || len(pages.Pending) != 0 {
		t.Fatalf("两块都就绪，得到 %+v", pages)
	}
}

func TestReviewedPagesSkipUnreviewedAndRepairingDrafts(t *testing.T) {
	chunks := []Chunk{publishChunk("c0001", 1, "p001-l000-s0", "正文")}

	unreviewed := publishDraft("c0001", "p001-l000-s0", "译文")
	unreviewed.Reviewed = false
	if pages := ComputeReviewedPages(chunks, []Draft{unreviewed}, []Review{passReview("c0001")}); len(pages.Ready) != 0 {
		t.Fatalf("未标记 reviewed 的草稿不得就绪，得到 %+v", pages)
	}

	repair := publishDraft("c0001", "p001-l000-s0", "译文")
	repair.NeedsRepair = true
	if pages := ComputeReviewedPages(chunks, []Draft{repair}, []Review{passReview("c0001")}); !equalUint32(pages.Pending, []uint32{1}) {
		t.Fatalf("needs_repair 的草稿应 pending，得到 %+v", pages)
	}
}

// equalUint32 按元素比较两个页号切片。
func equalUint32(left, right []uint32) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
