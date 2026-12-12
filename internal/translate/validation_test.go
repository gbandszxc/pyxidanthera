package translate

import (
	jsonv2 "encoding/json/v2"
	"reflect"
	"strings"
	"testing"
)

// validationSegment 构造单片段；ID 与文本由测试直接给出。
func validationSegment(id, text string, kind SegmentKind) SourceSegment {
	return SourceSegment{ID: id, Text: text, Kind: kind}
}

// validationChunk 构造块 `c0001`（order 1），片段按给定顺序。
func validationChunk(segments ...SourceSegment) Chunk {
	return Chunk{ID: "c0001", Order: 1, Segments: segments}
}

// validationDraft 构造草稿 `c0001`（version 1），片段按给定顺序。
func validationDraft(pairs ...string) Draft {
	segments := make([]TranslatedSegment, 0, len(pairs)/2)
	for index := 0; index+1 < len(pairs); index += 2 {
		segments = append(segments, TranslatedSegment{ID: pairs[index], Text: pairs[index+1]})
	}
	return Draft{ChunkID: "c0001", Version: 1, Segments: segments}
}

// issueKinds 汇总问题类型 → 条数，便于断言「有没有 / 有几条」。
func issueKinds(issues []Issue) map[string]int {
	counts := make(map[string]int, len(issues))
	for _, issue := range issues {
		counts[issue.Kind]++
	}
	return counts
}

// hasIssue 报告是否存在指定类型的问题。
func hasIssue(issues []Issue, kind string) bool {
	return issueKinds(issues)[kind] > 0
}

func TestValidateDraftAcceptsCompleteDraft(t *testing.T) {
	chunk := validationChunk(
		validationSegment("p001-l000-s0", "正文一", SegmentKindText),
		validationSegment("p001-l001-s0", "正文二", SegmentKindText),
	)
	draft := validationDraft("p001-l000-s0", "译文一", "p001-l001-s0", "译文二")
	if issues := ValidateDraft(&chunk, &draft); issues != nil {
		t.Fatalf("完整草稿不应有问题，得到 %+v", issues)
	}
}

func TestValidateDraftDetectsMissingDuplicateUnknownAndOrder(t *testing.T) {
	chunk := validationChunk(
		validationSegment("p001-l000-s0", "甲", SegmentKindText),
		validationSegment("p001-l001-s0", "乙", SegmentKindText),
	)

	missing := validationDraft("p001-l000-s0", "甲译")
	if issues := ValidateDraft(&chunk, &missing); !hasIssue(issues, "missing_segment") {
		t.Fatalf("缺段应报告 missing_segment，得到 %+v", issues)
	}

	duplicate := validationDraft("p001-l000-s0", "甲译", "p001-l000-s0", "甲译", "p001-l001-s0", "乙译")
	issues := ValidateDraft(&chunk, &duplicate)
	if issueKinds(issues)["duplicate_segment"] != 1 {
		t.Fatalf("重复片段只报一条 duplicate_segment，得到 %+v", issues)
	}

	unknown := validationDraft("p001-l000-s0", "甲译", "p001-l001-s0", "乙译", "p999-l999-s9", "多")
	if issues := ValidateDraft(&chunk, &unknown); !hasIssue(issues, "unknown_segment") {
		t.Fatalf("越界片段应报告 unknown_segment，得到 %+v", issues)
	}

	wrongOrder := validationDraft("p001-l001-s0", "乙译", "p001-l000-s0", "甲译")
	issues = ValidateDraft(&chunk, &wrongOrder)
	if issueKinds(issues)["order_mismatch"] != 1 {
		t.Fatalf("乱序应报告一条 order_mismatch，得到 %+v", issues)
	}
	// 锚点是首个不一致的片段 ID（此处实际顺序以「乙」开头）。
	for _, issue := range issues {
		if issue.Kind == "order_mismatch" && issue.SegmentID != "p001-l001-s0" {
			t.Fatalf("order_mismatch 锚点应为首个乱序片段，得到 %q", issue.SegmentID)
		}
	}
}

func TestValidateDraftDetectsEmptyAndOversizedTranslation(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "正文", SegmentKindText))

	empty := validationDraft("p001-l000-s0", "   ")
	if issues := ValidateDraft(&chunk, &empty); !hasIssue(issues, "empty_translation") {
		t.Fatalf("空白译文应报告 empty_translation，得到 %+v", issues)
	}

	long := strings.Repeat("字", MaxSegmentChars+1)
	oversized := validationDraft("p001-l000-s0", long)
	if issues := ValidateDraft(&chunk, &oversized); !hasIssue(issues, "translation_too_long") {
		t.Fatalf("超长译文应报告 translation_too_long")
	}

	// 恰好等于上限放行（上限是按字符数比较）。
	atLimit := validationDraft("p001-l000-s0", strings.Repeat("字", MaxSegmentChars))
	if issues := ValidateDraft(&chunk, &atLimit); issues != nil {
		t.Fatalf("上限内译文不应有问题，得到 %+v", issues)
	}
}

func TestValidateDraftRequiresMarkupChapterAndRubyStructure(t *testing.T) {
	cases := []struct {
		name     string
		segment  SourceSegment
		draft    string
		wantKind string
		ok       bool
	}{
		{
			name:     "纯标记行被改写",
			segment:  validationSegment("p001-l000-s0", "[pixivimage:123]", SegmentKindMarkup),
			draft:    "[pixivimage:456]",
			wantKind: "markup_modified",
		},
		{
			name:    "纯标记行原样返回",
			segment: validationSegment("p001-l000-s0", "[pixivimage:123]", SegmentKindMarkup),
			draft:   "[pixivimage:123]",
			ok:      true,
		},
		{
			name:     "章节标记丢失",
			segment:  validationSegment("p001-l000-s0", "[chapter:第一话]", SegmentKindChapter),
			draft:    "第一话",
			wantKind: "chapter_markup",
		},
		{
			name:     "章节标题为空",
			segment:  validationSegment("p001-l000-s0", "[chapter:第一话]", SegmentKindChapter),
			draft:    "[chapter:   ]",
			wantKind: "chapter_markup",
		},
		{
			name:    "章节标题可翻译",
			segment: validationSegment("p001-l000-s0", "[chapter:第一话]", SegmentKindChapter),
			draft:   "[chapter:第一章]",
			ok:      true,
		},
		{
			name:     "ruby 标记整体丢失",
			segment:  validationSegment("p001-l000-s0", "[rb:漢字>かんじ]です", SegmentKindRuby),
			draft:    "汉字假名呀",
			wantKind: "ruby_markup",
		},
		{
			name:     "ruby 标记结构损坏",
			segment:  validationSegment("p001-l000-s0", "[rb:漢字>かんじ]です", SegmentKindRuby),
			draft:    "[rb:汉字]呀",
			wantKind: "ruby_markup",
		},
		{
			name:    "ruby 读音可本地化",
			segment: validationSegment("p001-l000-s0", "[rb:漢字>かんじ]です", SegmentKindRuby),
			draft:   "[rb:汉字>kanji]呀",
			ok:      true,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			chunk := validationChunk(testCase.segment)
			draft := validationDraft(testCase.segment.ID, testCase.draft)
			issues := ValidateDraft(&chunk, &draft)
			if testCase.ok {
				if issues != nil {
					t.Fatalf("应通过，得到 %+v", issues)
				}
				return
			}
			if !hasIssue(issues, testCase.wantKind) {
				t.Fatalf("应报告 %s，得到 %+v", testCase.wantKind, issues)
			}
			for _, issue := range issues {
				if issue.Severity != SeverityMajor {
					t.Fatalf("%s 的严重度应为 major（ADR 0038 阻断交付），得到 %s", issue.Kind, issue.Severity)
				}
			}
		})
	}
}

func TestValidateDraftCountsNumbersURLsAndMarkers(t *testing.T) {
	source := "第123回，见 https://example.com 与[pixivimage:7]"
	chunk := validationChunk(validationSegment("p001-l000-s0", source, SegmentKindText))

	lostNumber := validationDraft("p001-l000-s0", "第回，见 https://example.com 与[pixivimage:7]")
	if issues := ValidateDraft(&chunk, &lostNumber); !hasIssue(issues, "number_mismatch") {
		t.Fatalf("丢数字应报告 number_mismatch")
	}

	lostURL := validationDraft("p001-l000-s0", "第123回，见 与[pixivimage:7]")
	if issues := ValidateDraft(&chunk, &lostURL); !hasIssue(issues, "url_mismatch") {
		t.Fatalf("丢 URL 应报告 url_mismatch")
	}

	lostMarker := validationDraft("p001-l000-s0", "第123回，见 https://example.com 与")
	if issues := ValidateDraft(&chunk, &lostMarker); !hasIssue(issues, "markup_count_mismatch") {
		t.Fatalf("丢标记应报告 markup_count_mismatch")
	}

	// jumpuri 也属于结构校验的标记集合（与原文解析的集合不同，按 Rust 原样）。
	source2 := "[jumpuri:https://x.test] 正文"
	chunk2 := validationChunk(validationSegment("p001-l000-s0", source2, SegmentKindText))
	lostJumpURI := validationDraft("p001-l000-s0", "正文")
	issues := ValidateDraft(&chunk2, &lostJumpURI)
	if !hasIssue(issues, "markup_count_mismatch") {
		t.Fatalf("丢 jumpuri 标记应报告 markup_count_mismatch，得到 %+v", issues)
	}
}

func TestValidateDraftFlagsJapaneseResidueForChineseTarget(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "これはテストです", SegmentKindText))
	zh := "zh-CN"

	residue := validationDraft("p001-l000-s0", "これはテストです")
	issues := ValidateDraftWithLanguage(&chunk, &residue, &zh)
	if issueKinds(issues)["japanese_residue"] != 1 {
		t.Fatalf("保留假名应报告一条 japanese_residue，得到 %+v", issues)
	}
	if issues[0].Severity != SeverityMajor {
		t.Fatalf("假名残留应为 major，得到 %s", issues[0].Severity)
	}

	natural := validationDraft("p001-l000-s0", "这是测试")
	if issues := ValidateDraftWithLanguage(&chunk, &natural, &zh); issues != nil {
		t.Fatalf("正常中文译文应通过，得到 %+v", issues)
	}
}

func TestValidateDraftRequiresOnomatopoeiaAndKatakanaNames(t *testing.T) {
	chunk := validationChunk(
		validationSegment("p001-l000-s0", "どぴゅどぴゅ。", SegmentKindText),
		validationSegment("p001-l001-s0", "バニーメイド装", SegmentKindText),
	)
	zh := "zh-CN"

	raw := validationDraft("p001-l000-s0", "どぴゅどぴゅ。", "p001-l001-s0", "バニーメイド装")
	issues := ValidateDraftWithLanguage(&chunk, &raw, &zh)
	if count := issueKinds(issues)["japanese_residue"]; count != 2 {
		t.Fatalf("两个片段都残留假名，应报两条，得到 %d（%+v）", count, issues)
	}

	// 专名允许英语 / 罗马字；拟声词必须转成目标语言。
	translated := validationDraft("p001-l000-s0", "噗噗。", "p001-l001-s0", "Bunny Maid 装")
	if issues := ValidateDraftWithLanguage(&chunk, &translated, &zh); issues != nil {
		t.Fatalf("翻译后的拟声词与专名应通过，得到 %+v", issues)
	}
}

func TestValidateDraftExemptsKaomojiAndLegacyLockedTerms(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "(´・ω・`) 手コキする", SegmentKindText))
	zh := "zh-CN"

	kaomoji := validationDraft("p001-l000-s0", "(´・ω・`) ♡")
	if issues := ValidateDraftWithLanguage(&chunk, &kaomoji, &zh); issues != nil {
		t.Fatalf("颜文字标点不算残留，得到 %+v", issues)
	}

	residue := validationDraft("p001-l000-s0", "(´・ω・`) まいどあり ♡")
	if issues := ValidateDraftWithLanguage(&chunk, &residue, &zh); !hasIssue(issues, "japanese_residue") {
		t.Fatalf("颜文字之外仍有假名，应报告 japanese_residue")
	}

	// 旧任务：冻结为假名的术语经 policy 豁免，其余假名仍拒绝。
	legacy := validationDraft("p001-l000-s0", "(´・ω・`) 手コキ")
	if issues := ValidateDraftWithPolicy(&chunk, &legacy, &zh, []string{"手コキ"}); issues != nil {
		t.Fatalf("锁定术语应豁免，得到 %+v", issues)
	}
	if issues := ValidateDraftWithPolicy(&chunk, &legacy, &zh, nil); !hasIssue(issues, "japanese_residue") {
		t.Fatalf("无豁免时应报告 japanese_residue")
	}
}

func TestValidateDraftLimitsResidueReportsAndSummarizesRest(t *testing.T) {
	segments := make([]SourceSegment, 0, 30)
	pairs := make([]string, 0, 60)
	for index := range 30 {
		id := SegmentID(1, uint32(index), 0)
		segments = append(segments, validationSegment(id, "これはテストです", SegmentKindText))
		pairs = append(pairs, id, "これはテストです")
	}
	chunk := validationChunk(segments...)
	draft := validationDraft(pairs...)
	zh := "zh-CN"

	issues := ValidateDraftWithLanguage(&chunk, &draft, &zh)
	if count := issueKinds(issues)["japanese_residue"]; count != kanaResidueIssueLimit+1 {
		t.Fatalf("逐片段报告上限 %d + 一条汇总，得到 %d", kanaResidueIssueLimit, count)
	}
	found := false
	for _, issue := range issues {
		if strings.Contains(issue.Detail, "另有 6 个片段残留未处理假名") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有一条汇总「另有 6 个片段…」，得到 %+v", issues)
	}
}

func TestValidateDraftFlagsChineseResidueForEnglishTarget(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "这是一个中文句子", SegmentKindText))
	en := "en"

	residue := validationDraft("p001-l000-s0", "This is 一个中文句子")
	if issues := ValidateDraftWithLanguage(&chunk, &residue, &en); !hasIssue(issues, "target_language_purity") {
		t.Fatalf("中译英汉字残留应报告 target_language_purity")
	}

	natural := validationDraft("p001-l000-s0", "This is a Chinese sentence")
	if issues := ValidateDraftWithLanguage(&chunk, &natural, &en); issues != nil {
		t.Fatalf("正常英文译文应通过，得到 %+v", issues)
	}
}

func TestAuditConstraintPolicyRejectsKanaLocksAndKeepStyle(t *testing.T) {
	terms := []AgentTerm{{
		SourceTerm:        "バニーメイド",
		LockedTranslation: "バニーメイド",
		TermType:          "term",
		Aliases:           []string{},
		Notes:             "",
	}}
	conflicts := AuditConstraintPolicy(terms, "保留颜文字与拟声词", "zh-CN")
	if len(conflicts) != 2 {
		t.Fatalf("假名锁定 + 保留拟声风格应报两条冲突，得到 %+v", conflicts)
	}
	if conflicts[0].Field != "term" || conflicts[0].SourceTerm == nil || *conflicts[0].SourceTerm != "バニーメイド" {
		t.Fatalf("术语冲突形状不对：%+v", conflicts[0])
	}
	if conflicts[1].Field != "style" || conflicts[1].SourceTerm != nil {
		t.Fatalf("风格冲突形状不对：%+v", conflicts[1])
	}
	if !strings.Contains(conflicts[0].Message, "锁定译名不得使用假名原文") {
		t.Fatalf("术语冲突文案应逐字保留，得到 %q", conflicts[0].Message)
	}
	if !strings.Contains(conflicts[1].Message, "拟声词必须翻译") {
		t.Fatalf("风格冲突文案应逐字保留，得到 %q", conflicts[1].Message)
	}

	okTerms := []AgentTerm{{
		SourceTerm:        "バニーメイド",
		LockedTranslation: "Bunny Maid",
		TermType:          "term",
		Aliases:           []string{},
		Notes:             "",
	}}
	if conflicts := AuditConstraintPolicy(okTerms, "颜文字原样保留", "zh-CN"); len(conflicts) != 0 {
		t.Fatalf("合规约束不应有冲突，得到 %+v", conflicts)
	}
	// 目标语言为日语时不检查。
	if conflicts := AuditConstraintPolicy(terms, "保留拟声词", "ja-JP"); len(conflicts) != 0 {
		t.Fatalf("日语目标不应有冲突，得到 %+v", conflicts)
	}
	// 否认表述不算冲突：「不保留日文假名读音」是规范策略。
	if conflicts := AuditConstraintPolicy(okTerms, "保留 [rb:原文>读音] 结构，不保留日文假名读音", "zh-CN"); len(conflicts) != 0 {
		t.Fatalf("否定表述不应误判，得到 %+v", conflicts)
	}
}

func TestNormalizeAnnotationPolicy(t *testing.T) {
	style := `{"文本类型":"小说","注释策略":"ruby只取本体不注音，不加译注","禁止事项":"不得省略拟声"}`
	normalized, note, ok := NormalizeAnnotationPolicy(style)
	if !ok {
		t.Fatal("冲突策略应被归一")
	}
	var value map[string]string
	if err := jsonv2.Unmarshal([]byte(normalized), &value); err != nil {
		t.Fatalf("归一结果应是合法 JSON 对象：%v（%s）", err, normalized)
	}
	if value["注释策略"] != CanonicalAnnotationPolicy {
		t.Fatalf("注释策略应归一为规范值，得到 %q", value["注释策略"])
	}
	// 其余维度原样保留。
	if value["文本类型"] != "小说" || value["禁止事项"] != "不得省略拟声" {
		t.Fatalf("其余维度不得改动：%v", value)
	}
	if !strings.Contains(note, "ruby_markup") || !strings.Contains(note, "只取本体") {
		t.Fatalf("冲突说明应含问题定位与原文表述，得到 %q", note)
	}

	clean := `{"注释策略":"保留 [rb:原文>读音] 结构，读音本地化为拼音"}`
	if _, _, ok := NormalizeAnnotationPolicy(clean); ok {
		t.Fatal("合规注释策略不应改动")
	}
	if _, _, ok := NormalizeAnnotationPolicy("不是 JSON"); ok {
		t.Fatal("非法 JSON 不应改动")
	}
	if _, _, ok := NormalizeAnnotationPolicy(`["注释策略"]`); ok {
		t.Fatal("非对象不应改动")
	}
}

func TestGateFromSharesCompletionRule(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "こんにちは", SegmentKindText))
	draft := validationDraft("p001-l000-s0", "你好")
	zh := "zh-CN"
	pass := Review{ChunkID: "c0001", DraftVersion: 1, Verdict: ReviewVerdictPass, Issues: []Issue{}, Notes: ""}

	gate := GateFrom(&chunk, &draft, true, &pass, true, &zh, nil)
	if !gate.DraftValid || !gate.ReviewPass || gate.NeedsRework {
		t.Fatalf("通过组合的 gate 不对：%+v", gate)
	}

	// 审查 needs_fix：草稿仍有效，但需要返工而不是重新翻译。
	fix := pass
	fix.Verdict = ReviewVerdictNeedsFix
	gate = GateFrom(&chunk, &draft, true, &fix, true, &zh, nil)
	if !gate.DraftValid || gate.ReviewPass || !gate.NeedsRework {
		t.Fatalf("needs_fix 组合的 gate 不对：%+v", gate)
	}

	// 草稿标了 needs_repair：草稿仍然有效（待返工，而非未翻译），且需要返工。
	repair := draft
	repair.NeedsRepair = true
	gate = GateFrom(&chunk, &repair, true, &pass, true, &zh, nil)
	if !gate.DraftValid || !gate.NeedsRework {
		t.Fatalf("needs_repair 组合的 gate 不对：%+v", gate)
	}

	// 版本戳失效：既不通过也不返工。
	gate = GateFrom(&chunk, &draft, false, &fix, false, &zh, nil)
	if gate.DraftValid || gate.ReviewPass || gate.NeedsRework {
		t.Fatalf("版本戳失效的 gate 不对：%+v", gate)
	}

	// 旧审查结论（草稿版本不匹配）不得阻塞通过或触发返工。
	revised := draft
	revised.Version = 2
	gate = GateFrom(&chunk, &revised, true, &fix, true, &zh, nil)
	if !gate.DraftValid || gate.ReviewPass || gate.NeedsRework {
		t.Fatalf("旧审查结论应失效：%+v", gate)
	}

	// 未通过结构校验的草稿：草稿无效。
	broken := validationDraft("p001-l001-s0", "你好")
	gate = GateFrom(&chunk, &broken, true, &pass, true, &zh, nil)
	if gate.DraftValid {
		t.Fatalf("结构不合法草稿不应 DraftValid：%+v", gate)
	}

	// 无草稿 → 全零。
	if gate := GateFrom(&chunk, nil, true, &pass, true, &zh, nil); gate != (ChunkGate{}) {
		t.Fatalf("无草稿应得到零值，得到 %+v", gate)
	}
}

func TestMergePagesConcatenatesSameLineSegments(t *testing.T) {
	chunk := validationChunk(
		validationSegment("p001-l000-s0", "前半", SegmentKindText),
		validationSegment("p001-l000-s1", "后半", SegmentKindText),
		validationSegment("p002-l000-s0", "第二页", SegmentKindText),
	)
	draft := validationDraft("p001-l000-s0", "前", "p001-l000-s1", "后", "p002-l000-s0", "次页")
	pages := MergePages([]Chunk{chunk}, []Draft{draft})

	want := map[uint32][]TranslatedLine{
		1: {{Line: 0, Text: "前后"}},
		2: {{Line: 0, Text: "次页"}},
	}
	if !reflect.DeepEqual(pages, want) {
		t.Fatalf("合并结果不对：%+v", pages)
	}
}

func TestMergePagesOrdersLinesAcrossUnorderedChunks(t *testing.T) {
	// 后一块先出现在入参里；同一行由两块共享同一页不同行时仍应升序。
	later := Chunk{ID: "c0002", Order: 2, Segments: []SourceSegment{
		validationSegment("p001-l001-s0", "二", SegmentKindText),
	}}
	earlier := Chunk{ID: "c0001", Order: 1, Segments: []SourceSegment{
		validationSegment("p001-l000-s0", "一", SegmentKindText),
	}}
	pages := MergePages([]Chunk{later, earlier}, []Draft{
		{ChunkID: "c0002", Version: 1, Segments: []TranslatedSegment{{ID: "p001-l001-s0", Text: "乙"}}},
		{ChunkID: "c0001", Version: 1, Segments: []TranslatedSegment{{ID: "p001-l000-s0", Text: "甲"}}},
	})
	want := map[uint32][]TranslatedLine{1: {{Line: 0, Text: "甲"}, {Line: 1, Text: "乙"}}}
	if !reflect.DeepEqual(pages, want) {
		t.Fatalf("块顺序 / 行序不对：%+v", pages)
	}
}

func TestMergeCannotLoseUnprojectableSegments(t *testing.T) {
	for _, id := range []string{"", "p001-l0", "p001-l000-sx", "p4294967296-l0-s0"} {
		chunks := []Chunk{{ID: "c0001", Segments: []SourceSegment{validationSegment(id, "原文", SegmentKindText)}}}
		drafts := []Draft{{ChunkID: "c0001", Segments: []TranslatedSegment{{ID: id, Text: "译文"}}}}
		if report := ValidateMerge(chunks, drafts, MergePages(chunks, drafts)); report.CoverageOK {
			t.Errorf("片段 %q 没有可投影的页行，不能算作完整覆盖", id)
		}
	}
}

func TestValidateMergeReportsCoverageOrderAndDuplicates(t *testing.T) {
	chunks := []Chunk{
		{ID: "c0001", Order: 1, Segments: []SourceSegment{
			validationSegment("p001-l000-s0", "正文", SegmentKindText),
			validationSegment("p001-l001-s0", "正文", SegmentKindText),
		}},
		{ID: "c0002", Order: 2, Segments: []SourceSegment{
			validationSegment("p002-l000-s0", "[pixivimage:1]", SegmentKindMarkup),
		}},
	}
	drafts := []Draft{
		{ChunkID: "c0001", Version: 1, Segments: []TranslatedSegment{
			{ID: "p001-l000-s0", Text: "译文一"},
			{ID: "p001-l001-s0", Text: "译文二"},
		}},
		{ChunkID: "c0002", Version: 1, Segments: []TranslatedSegment{
			{ID: "p002-l000-s0", Text: "[pixivimage:2]"},
		}},
	}
	pages := MergePages(chunks, drafts)
	report := ValidateMerge(chunks, drafts, pages)
	// 纯标记行被改写：草稿校验失败 ⇒ 覆盖不完整，同时标记问题单独收集。
	if report.CoverageOK || !report.OrderOK {
		t.Fatalf("标记被改写应判覆盖不完整：%+v", report)
	}
	if len(report.DuplicateIDs) != 0 || len(report.MissingIDs) != 0 {
		t.Fatalf("不应有缺失 / 重复：%+v", report)
	}
	if len(report.MarkupIssues) != 1 || report.MarkupIssues[0].Kind != "markup_modified" {
		t.Fatalf("标记问题应被收集：%+v", report.MarkupIssues)
	}

	// 全部草稿合法时覆盖与顺序都通过。
	goodDrafts := []Draft{
		drafts[0],
		{ChunkID: "c0002", Version: 1, Segments: []TranslatedSegment{
			{ID: "p002-l000-s0", Text: "[pixivimage:1]"},
		}},
	}
	goodPages := MergePages(chunks, goodDrafts)
	if report := ValidateMerge(chunks, goodDrafts, goodPages); !report.CoverageOK || !report.OrderOK {
		t.Fatalf("完整覆盖应通过：%+v", report)
	}

	// 结果缺一行 → 覆盖不完整。
	broken := map[uint32][]TranslatedLine{1: {{Line: 0, Text: "译文一"}}, 2: pages[2]}
	if report := ValidateMerge(chunks, drafts, broken); report.CoverageOK {
		t.Fatal("缺行应判覆盖不完整")
	}

	// 完全没有 draft 的块全部片段记为缺失。
	if report := ValidateMerge(chunks, drafts[:1], pages); report.CoverageOK || len(report.MissingIDs) != 1 {
		t.Fatalf("缺块应记缺失：%+v", report)
	}

	// 跨块重复 ID。
	dupDrafts := []Draft{
		{ChunkID: "c0001", Version: 1, Segments: []TranslatedSegment{
			{ID: "p001-l000-s0", Text: "甲译"},
			{ID: "p001-l001-s0", Text: "乙译"},
		}},
		{ChunkID: "c0002", Version: 1, Segments: []TranslatedSegment{
			{ID: "p001-l000-s0", Text: "重复"},
		}},
	}
	report = ValidateMerge(chunks, dupDrafts, MergePages(chunks, dupDrafts))
	if len(report.DuplicateIDs) != 1 || report.DuplicateIDs[0] != "p001-l000-s0" {
		t.Fatalf("跨块重复应被报告：%+v", report.DuplicateIDs)
	}

	// 页行乱序。
	disordered := map[uint32][]TranslatedLine{
		1: {{Line: 1, Text: "二"}, {Line: 0, Text: "一"}},
		2: {{Line: 0, Text: "三"}},
	}
	if report := ValidateMerge(chunks, drafts, disordered); report.OrderOK {
		t.Fatal("页行非单调递增应判 order_ok=false")
	}
}

func TestValidateMergeHonoursExplicitTargetLanguage(t *testing.T) {
	chunks := []Chunk{{ID: "c0001", Order: 1, Segments: []SourceSegment{
		validationSegment("p001-l000-s0", "これはテストです", SegmentKindText),
	}}}
	drafts := []Draft{{ChunkID: "c0001", Version: 1, Segments: []TranslatedSegment{
		{ID: "p001-l000-s0", Text: "これはテストです"},
	}}}
	pages := MergePages(chunks, drafts)

	// 自动判断看到译文只有假名、没有汉字，不会当作中文目标。
	if report := ValidateMerge(chunks, drafts, pages); !report.CoverageOK {
		t.Fatalf("自动判断应通过：%+v", report)
	}
	// 显式中文目标时，假名残留使草稿校验不通过。
	zh := "zh-CN"
	if report := ValidateMergeWithLanguage(chunks, drafts, pages, &zh); report.CoverageOK {
		t.Fatal("显式中文目标应判覆盖不完整")
	}
}
