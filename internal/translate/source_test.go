package translate

import (
	"strings"
	"testing"
)

// allSourceLines 把整篇文档的行展平，便于逐行断言。
func allSourceLines(doc SourceDoc) []SourceLine {
	lines := make([]SourceLine, 0)
	for _, page := range doc.Pages {
		lines = append(lines, page.Lines...)
	}
	return lines
}

func TestParseSourceMultiPageLineMapping(t *testing.T) {
	doc, err := ParseSource("第一行\n第二行\n[newpage]\n第三行", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages) != 2 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	if doc.Pages[0].Page != 1 || doc.Pages[1].Page != 2 {
		t.Fatalf("page numbers = %d, %d", doc.Pages[0].Page, doc.Pages[1].Page)
	}
	if got := doc.Pages[0].Lines[0].Line; got != 0 {
		t.Fatalf("line = %d", got)
	}
	if got := doc.Pages[0].Lines[1].Line; got != 1 {
		t.Fatalf("line = %d", got)
	}
	if got := doc.Pages[1].Lines[0].Line; got != 0 {
		t.Fatalf("line = %d", got)
	}
	if got := doc.Pages[0].Lines[0].Segments[0].ID; got != "p001-l000-s0" {
		t.Fatalf("segment id = %q", got)
	}
	if got := doc.Pages[1].Lines[0].Segments[0].ID; got != "p002-l000-s0" {
		t.Fatalf("segment id = %q", got)
	}
	if doc.TargetLanguage != "zh-CN" {
		t.Fatalf("target language = %q", doc.TargetLanguage)
	}
}

func TestBlankLinesAreSkippedButLineNumbersPreserved(t *testing.T) {
	doc, err := ParseSource("a\n\n \n b", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	lines := doc.Pages[0].Lines
	if len(lines) != 2 {
		t.Fatalf("lines = %d", len(lines))
	}
	if lines[0].Line != 0 {
		t.Fatalf("first line = %d", lines[0].Line)
	}
	if lines[1].Line != 3 {
		t.Fatalf("second line = %d；空行不产生 SourceLine，但行号保持原始位置", lines[1].Line)
	}
}

func TestPureImageAndJumpLinesBecomeMarkup(t *testing.T) {
	doc, err := ParseSource(
		"[pixivimage:12345]\n[uploadedimage:9]\n[jump:1]\n[jumpurl:https://x]\n正文",
		"zh-CN",
	)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	lines := doc.Pages[0].Lines
	if len(lines) != 5 {
		t.Fatalf("lines = %d", len(lines))
	}
	for index, line := range lines[:4] {
		if len(line.Segments) != 1 {
			t.Fatalf("line %d segments = %d", index, len(line.Segments))
		}
		if line.Segments[0].Kind != SegmentKindMarkup {
			t.Fatalf("line %d kind = %q", index, line.Segments[0].Kind)
		}
		if line.Segments[0].Text != line.Text {
			t.Fatalf("line %d text mismatch", index)
		}
	}
	if lines[4].Segments[0].Kind != SegmentKindText {
		t.Fatalf("normal line kind = %q", lines[4].Segments[0].Kind)
	}
}

func TestChapterAndRubyKinds(t *testing.T) {
	doc, err := ParseSource("[chapter:第一话]\n[rb:漢字>かんじ]です", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	lines := doc.Pages[0].Lines
	if lines[0].Segments[0].Kind != SegmentKindChapter {
		t.Fatalf("chapter kind = %q", lines[0].Segments[0].Kind)
	}
	if lines[0].Segments[0].Text != "[chapter:第一话]" {
		t.Fatalf("chapter text = %q", lines[0].Segments[0].Text)
	}
	if lines[1].Segments[0].Kind != SegmentKindRuby {
		t.Fatalf("ruby kind = %q", lines[1].Segments[0].Kind)
	}
	if !strings.Contains(lines[1].Segments[0].Text, "[rb:漢字>かんじ]") {
		t.Fatalf("ruby text = %q", lines[1].Segments[0].Text)
	}
}

func TestMixedMarkupLineStaysText(t *testing.T) {
	doc, err := ParseSource("前文[pixivimage:1]后文", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	segment := doc.Pages[0].Lines[0].Segments[0]
	if segment.Kind != SegmentKindText {
		t.Fatalf("kind = %q", segment.Kind)
	}
	if segment.Text != "前文[pixivimage:1]后文" {
		t.Fatalf("text = %q", segment.Text)
	}
}

func TestLongLineIsSplitWithoutLosingCharacters(t *testing.T) {
	sentence := "这是一个很长的句子，用来触发超长单行的片段切分。"
	var source strings.Builder
	count := 0
	for count < LongLineLimit+300 {
		source.WriteString(sentence)
		count += len([]rune(sentence))
	}
	doc, err := ParseSource(source.String(), "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	line := doc.Pages[0].Lines[0]
	if len(line.Segments) <= 1 {
		t.Fatalf("超长单行应拆成多个片段")
	}
	var rejoined strings.Builder
	for index, segment := range line.Segments {
		rejoined.WriteString(segment.Text)
		if segment.ID != SegmentID(1, 0, uint32(index)) {
			t.Fatalf("segment %d id = %q", index, segment.ID)
		}
		if len([]rune(segment.Text)) > LongLineLimit+100 {
			t.Fatalf("segment %d 过长：%d", index, len([]rune(segment.Text)))
		}
	}
	if rejoined.String() != line.Text {
		t.Fatalf("片段拼接与行文本不一致")
	}
}

func TestLongLineNeverCutsInsideMarkup(t *testing.T) {
	var source strings.Builder
	piece := "文字文字文字文字文字文字文字文字[rb:漢字>かんじ]。"
	count := 0
	for count < LongLineLimit+100 {
		source.WriteString(piece)
		count += len([]rune(piece))
	}
	doc, err := ParseSource(source.String(), "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	line := doc.Pages[0].Lines[0]
	for index, segment := range line.Segments {
		if strings.Contains(segment.Text, "[rb:") && !strings.Contains(segment.Text, "]") {
			t.Fatalf("segment %d 在 rb 标记内部切断：%q", index, segment.Text)
		}
		open := strings.Count(segment.Text, "[")
		closeCount := strings.Count(segment.Text, "]")
		if open != closeCount {
			t.Fatalf("segment %d 方括号不成对：%d/%d", index, open, closeCount)
		}
	}
}

func TestUnicodeAndCombiningCharactersRoundtrip(t *testing.T) {
	source := "👨‍👩‍👧‍👦 e\u0301 日本語のテスト\n[newpage]\n😀"
	doc, err := ParseSource(source, "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var lines []string
	for _, page := range doc.Pages {
		for _, line := range page.Lines {
			lines = append(lines, line.Text)
		}
	}
	if got := strings.Join(lines, "\n"); got != "👨‍👩‍👧‍👦 e\u0301 日本語のテスト\n😀" {
		t.Fatalf("roundtrip = %q", got)
	}
}

func TestCRLFIsNormalized(t *testing.T) {
	doc, err := ParseSource("a\r\nb\r\n[newpage]\r\nc", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages) != 2 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	if doc.Pages[0].Text != "a\nb" {
		t.Fatalf("page1 text = %q", doc.Pages[0].Text)
	}
	if doc.Pages[1].Text != "c" {
		t.Fatalf("page2 text = %q", doc.Pages[1].Text)
	}
}

func TestTrailingNewlineDoesNotAddLine(t *testing.T) {
	doc, err := ParseSource("a\n", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages[0].Lines) != 1 {
		t.Fatalf("lines = %d", len(doc.Pages[0].Lines))
	}
	if doc.Pages[0].Text != "a" {
		t.Fatalf("text = %q", doc.Pages[0].Text)
	}
}

func TestConsecutiveNewpageKeepsEmptyPages(t *testing.T) {
	doc, err := ParseSource("a\n[newpage]\n[newpage]\nb", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages) != 3 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	if len(doc.Pages[1].Lines) != 0 {
		t.Fatalf("middle page lines = %d", len(doc.Pages[1].Lines))
	}
	if got := doc.Pages[2].Lines[0].Segments[0].ID; got != "p003-l000-s0" {
		t.Fatalf("segment id = %q", got)
	}
}

func TestNewpageInsideLineIsNotASeparator(t *testing.T) {
	doc, err := ParseSource("前[newpage]后", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	if doc.Pages[0].Text != "前[newpage]后" {
		t.Fatalf("text = %q", doc.Pages[0].Text)
	}
}

func TestSegmentsConcatToLineTextForEveryLine(t *testing.T) {
	doc, err := ParseSource(
		"[chapter:序]\n普通行\n\n[rb:漢字>かんじ]と本文\n[newpage]\n[pixivimage:1]",
		"zh-CN",
	)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, line := range allSourceLines(doc) {
		var joined strings.Builder
		for _, segment := range line.Segments {
			joined.WriteString(segment.Text)
		}
		if joined.String() != line.Text {
			t.Fatalf("line %d 片段拼接 = %q，行文本 = %q", line.Line, joined.String(), line.Text)
		}
	}
}

func TestHashIgnoresTargetLanguageAndChangesWithContent(t *testing.T) {
	a, err := ParseSource("正文", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	b, err := ParseSource("正文", "en")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	c, err := ParseSource("正文2", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if a.InputHash != b.InputHash {
		t.Fatalf("hash 不应依赖目标语言")
	}
	if a.InputHash == c.InputHash {
		t.Fatalf("内容变化应改变 hash")
	}
	if len(a.InputHash) != 64 {
		t.Fatalf("hash 长度 = %d", len(a.InputHash))
	}
}

// TestInputHashMatchesRustSerialization 固定「两个页面」的 SHA-256 期望值。
//
// 该值由 Rust `source_hash` 的序列化规则独立计算（前缀 + page u32 LE + text 字节
// 长度 u64 LE + UTF-8 文本）；已有任务的 manifest.input_hash 依赖它复用，值变化
// 会让用户既有检查点无法命中，因此必须锁定。
func TestInputHashMatchesRustSerialization(t *testing.T) {
	doc, err := ParseSource("[chapter:序]\n正文\n[newpage]\n第二页", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	const expected = "e5d488b1497976767550bf01fa1f27366873d82defbebfaf9da18c51be274f3d"
	if doc.InputHash != expected {
		t.Fatalf("input_hash = %q, want %q", doc.InputHash, expected)
	}
}

func TestSegmentIDRoundtrip(t *testing.T) {
	if got := SegmentID(3, 12, 0); got != "p003-l012-s0" {
		t.Fatalf("segment id = %q", got)
	}
	cases := []struct {
		id   string
		page uint32
		line uint32
		seq  uint32
		ok   bool
	}{
		{"p003-l012-s0", 3, 12, 0, true},
		{"p3-l12-s0", 3, 12, 0, true},
		{"c0001", 0, 0, 0, false},
		{"p00x-l001-s0", 0, 0, 0, false},
		{"p001-l001-s0-extra", 0, 0, 0, false},
		{"p001-l001-", 0, 0, 0, false},
		{"p-l001-s0", 0, 0, 0, false},
	}
	for _, testCase := range cases {
		page, line, seq, ok := ParseSegmentID(testCase.id)
		if ok != testCase.ok || page != testCase.page || line != testCase.line || seq != testCase.seq {
			t.Fatalf("ParseSegmentID(%q) = (%d,%d,%d,%v)", testCase.id, page, line, seq, ok)
		}
	}
}

func TestParseSourceRejectsOversizeContent(t *testing.T) {
	content := strings.Repeat("a", maxSourceBytes+1)
	if _, err := ParseSource(content, "zh-CN"); err == nil || err.Error() != "原文超过 8MB，无法建立翻译映射" {
		t.Fatalf("err = %v", err)
	}
	if _, err := ParseSource(strings.Repeat("a", maxSourceBytes), "zh-CN"); err != nil {
		t.Fatalf("恰好 8MB 不应拒绝：%v", err)
	}
}

func TestEmptySourceKeepsSingleEmptyPage(t *testing.T) {
	doc, err := ParseSource("", "zh-CN")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(doc.Pages) != 1 || doc.Pages[0].Page != 1 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	if doc.Pages[0].Text != "" || len(doc.Pages[0].Lines) != 0 {
		t.Fatalf("page = %+v", doc.Pages[0])
	}
	if doc.SegmentCount() != 0 || doc.PageCount() != 1 {
		t.Fatalf("counts = %d/%d", doc.SegmentCount(), doc.PageCount())
	}
}
