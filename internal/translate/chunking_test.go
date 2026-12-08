package translate

import (
	"reflect"
	"strings"
	"testing"
)

// chunkTestLine 是构造测试文档用的「行号 + 行文本」。
type chunkTestLine struct {
	Line uint32
	Text string
}

// chunkDocFromPages 用「行号 + 行文本」构造每行一个 Text 片段的文档。
func chunkDocFromPages(pages [][]chunkTestLine) SourceDoc {
	out := make([]SourcePage, 0, len(pages))
	for pageIndex, lines := range pages {
		page := uint32(pageIndex + 1)
		texts := make([]string, 0, len(lines))
		sourceLines := make([]SourceLine, 0, len(lines))
		for _, item := range lines {
			texts = append(texts, item.Text)
			sourceLines = append(sourceLines, SourceLine{
				Line: item.Line,
				Text: item.Text,
				Segments: []SourceSegment{{
					ID:   SegmentID(page, item.Line, 0),
					Text: item.Text,
					Kind: SegmentKindText,
				}},
			})
		}
		out = append(out, SourcePage{Page: page, Text: strings.Join(texts, "\n"), Lines: sourceLines})
	}
	return SourceDoc{Pages: out, InputHash: "test", TargetLanguage: "zh-CN"}
}

// chunkDocWithManyLines 构造单页 count 行、每行 "abcdefghij"（10 字符）的文档。
func chunkDocWithManyLines(count uint32) SourceDoc {
	lines := make([]SourceLine, 0, count)
	for line := range count {
		lines = append(lines, SourceLine{
			Line: line,
			Text: "abcdefghij",
			Segments: []SourceSegment{{
				ID:   SegmentID(1, line, 0),
				Text: "abcdefghij",
				Kind: SegmentKindText,
			}},
		})
	}
	return SourceDoc{
		Pages:          []SourcePage{{Page: 1, Lines: lines}},
		InputHash:      "test",
		TargetLanguage: "zh-CN",
	}
}

func TestChunksRespectTargetAndHardLimit(t *testing.T) {
	doc := chunkDocWithManyLines(40)
	config := ChunkConfig{TargetChars: 50, MaxChars: 200, ContextChars: 10}
	chunks := ChunkSource(&doc, config)
	if len(chunks) <= 1 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for _, chunk := range chunks {
		if int(chunk.Chars) > config.MaxChars {
			t.Fatalf("chunk %s chars = %d > max", chunk.ID, chunk.Chars)
		}
		if len(chunk.Segments) > 1 && int(chunk.Chars) > config.TargetChars {
			t.Fatalf("chunk %s chars = %d > target", chunk.ID, chunk.Chars)
		}
	}
}

func TestChunksNeverSplitSegmentsAndPreserveOrder(t *testing.T) {
	doc := chunkDocWithManyLines(17)
	config := ChunkConfig{TargetChars: 35, MaxChars: 100, ContextChars: 5}
	chunks := ChunkSource(&doc, config)
	expected := make([]string, 0)
	for _, page := range doc.Pages {
		for _, line := range page.Lines {
			for _, segment := range line.Segments {
				expected = append(expected, segment.ID)
			}
		}
	}
	actual := make([]string, 0)
	for _, chunk := range chunks {
		for _, segment := range chunk.Segments {
			actual = append(actual, segment.ID)
		}
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("片段顺序被破坏：%v != %v", actual, expected)
	}
}

func TestChapterBoundaryStartsNewChunk(t *testing.T) {
	doc := chunkDocFromPages([][]chunkTestLine{{{0, "前文一"}, {1, "前文二"}, {2, "[chapter:第一章]"}, {3, "正文"}}})
	config := ChunkConfig{TargetChars: 1_000, MaxChars: 1_000, ContextChars: 10}
	chunks := ChunkSource(&doc, config)
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if chunks[1].Segments[0].Text != "[chapter:第一章]" {
		t.Fatalf("second chunk starts with %q", chunks[1].Segments[0].Text)
	}
}

func TestParagraphBoundaryPreferredNearTarget(t *testing.T) {
	doc := chunkDocFromPages([][]chunkTestLine{{{0, "aaaaaaaaaa"}, {1, "bbbbbbbbbb"}, {3, "cccccccccc"}, {4, "dddddddddd"}}})
	config := ChunkConfig{TargetChars: 20, MaxChars: 100, ContextChars: 5}
	chunks := ChunkSource(&doc, config)
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if len(chunks[0].Segments) != 2 || len(chunks[1].Segments) != 2 {
		t.Fatalf("segments = %d/%d", len(chunks[0].Segments), len(chunks[1].Segments))
	}
}

func TestContextWindowsFollowAdjacentChunks(t *testing.T) {
	doc := chunkDocWithManyLines(6)
	config := ChunkConfig{TargetChars: 20, MaxChars: 100, ContextChars: 4}
	chunks := ChunkSource(&doc, config)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if chunks[0].PrevContext != "" {
		t.Fatalf("first prev = %q", chunks[0].PrevContext)
	}
	if chunks[len(chunks)-1].NextContext != "" {
		t.Fatalf("last next = %q", chunks[len(chunks)-1].NextContext)
	}
	if chunks[0].NextContext != "abcd" {
		t.Fatalf("first next = %q", chunks[0].NextContext)
	}
	if chunks[1].PrevContext != "ghij" {
		t.Fatalf("second prev = %q", chunks[1].PrevContext)
	}
	if chunks[2].PrevContext != "ghij" {
		t.Fatalf("third prev = %q", chunks[2].PrevContext)
	}
}

func TestChunkOutputIsStableAcrossCalls(t *testing.T) {
	doc := chunkDocWithManyLines(23)
	config := DefaultChunkConfig()
	first := ChunkSource(&doc, config)
	second := ChunkSource(&doc, config)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("同一输入多次切块结果不一致")
	}
}

func TestOversizeSegmentGetsOwnChunkAndWarning(t *testing.T) {
	long := strings.Repeat("字", 7_000)
	doc := SourceDoc{
		Pages: []SourcePage{{
			Page: 1,
			Text: long,
			Lines: []SourceLine{{
				Line: 0,
				Text: long,
				Segments: []SourceSegment{{
					ID:   SegmentID(1, 0, 0),
					Text: long,
					Kind: SegmentKindText,
				}},
			}},
		}},
		InputHash:      "test",
		TargetLanguage: "zh-CN",
	}
	config := ChunkConfig{TargetChars: 100, MaxChars: 200, ContextChars: 10}
	chunks, warnings := ChunkSourceWithWarnings(&doc, config)
	if len(chunks) != 1 || len(chunks[0].Segments) != 1 {
		t.Fatalf("chunks/segments = %d/%d", len(chunks), len(chunks[0].Segments))
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %d", len(warnings))
	}
	want := ChunkWarning{ChunkID: "c0001", SegmentID: "p001-l000-s0", Chars: 7_000, MaxChars: 200}
	if warnings[0] != want {
		t.Fatalf("warning = %+v", warnings[0])
	}
}

func TestEmptyDocumentYieldsNoChunks(t *testing.T) {
	doc := chunkDocFromPages([][]chunkTestLine{{}})
	chunks := ChunkSource(&doc, DefaultChunkConfig())
	if len(chunks) != 0 {
		t.Fatalf("chunks = %d", len(chunks))
	}
}

func TestChunkIDsAndOrderAreSequential(t *testing.T) {
	doc := chunkDocWithManyLines(20)
	config := ChunkConfig{TargetChars: 20, MaxChars: 100, ContextChars: 0}
	chunks := ChunkSource(&doc, config)
	for index, chunk := range chunks {
		if chunk.Order != uint32(index+1) {
			t.Fatalf("order = %d", chunk.Order)
		}
		if chunk.ID != formatChunkID(uint32(index+1)) {
			t.Fatalf("id = %q", chunk.ID)
		}
	}
}

func TestChunkCharsCountsUnicodeScalarsNotBytes(t *testing.T) {
	doc := chunkDocFromPages([][]chunkTestLine{{{0, "😀😀😀"}}})
	chunks := ChunkSource(&doc, ChunkConfig{TargetChars: 100, MaxChars: 100, ContextChars: 0})
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if chunks[0].Chars != 3 {
		t.Fatalf("chars = %d", chunks[0].Chars)
	}
}
