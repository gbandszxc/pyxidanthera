// 语义切块（Pass 0 下半段）。
//
// 输入是 SourceDoc，输出是按原文顺序排列的 Chunk。切块只做确定性操作：
//   - 不拆分任何 segment，保证译文可以按 ID 原样合并回页 / 行；
//   - 语义边界优先级：章节 > 空行段落 > 行；页面起点与章节同等对待；
//   - 块目标不超过 target_chars，硬上限 max_chars；
//   - 单个 segment 本身超过 max_chars 时独占一块并通过 ChunkWarning 显式报告，
//     不静默截断；
//   - 相邻块的 prev_context / next_context 各取 context_chars 个字符；
//   - 同一输入多次调用输出完全一致（无 map 迭代序）。

package translate

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// ChunkConfig 是切块参数（由设置提供）。
type ChunkConfig struct {
	// TargetChars 是单块目标字符数。
	TargetChars int `json:"target_chars"`
	// MaxChars 是单块硬上限（单个超长 segment 可突破，但会报告警告）。
	MaxChars int `json:"max_chars"`
	// ContextChars 是相邻块前后参考窗口字符数。
	ContextChars int `json:"context_chars"`
}

// DefaultChunkConfig 返回与 Rust `ChunkConfig::default` 一致的默认参数：
// 目标 3000 / 硬上限 6000 / 上下文 600 字符。
func DefaultChunkConfig() ChunkConfig {
	return ChunkConfig{TargetChars: 3_000, MaxChars: 6_000, ContextChars: 600}
}

// Chunk 是一个处理单元：连续原文片段 + 前后文参考窗口。
//
// 不变量：同一篇文档的 chunks 按 Order（1 起）排列，ID 为 `c0001` 起；Segments
// 由原文顺序子序列构成，绝不跨段拆分；Chars 是块内片段 Unicode 标量计数。
type Chunk struct {
	// ID 是块 ID（`c0001` 起）。
	ID string `json:"id"`
	// Order 是全局顺序（1 起）。
	Order uint32 `json:"order"`
	// Segments 是块内原文片段。
	Segments []SourceSegment `json:"segments"`
	// PrevContext 是前一块末尾的参考文本；首块为空串。
	PrevContext string `json:"prev_context"`
	// NextContext 是后一块开头的参考文本；末块为空串。
	NextContext string `json:"next_context"`
	// Chars 是本块片段字符数（Unicode scalar 计数）。
	Chars uint32 `json:"chars"`
}

// ChunkWarning 是单块超限报告：segment 本身大于 max_chars，已独占一块。
type ChunkWarning struct {
	// ChunkID 是承载该 segment 的块 ID。
	ChunkID string `json:"chunk_id"`
	// SegmentID 是超限片段 ID。
	SegmentID string `json:"segment_id"`
	// Chars 是该片段字符数（饱和到 u32）。
	Chars uint32 `json:"chars"`
	// MaxChars 是本次切块的硬上限（饱和到 u32）。
	MaxChars uint32 `json:"max_chars"`
}

// ChunkSource 切块；超限信息可用 ChunkSourceWithWarnings 取得。
func ChunkSource(doc *SourceDoc, config ChunkConfig) []Chunk {
	chunks, _ := ChunkSourceWithWarnings(doc, config)
	return chunks
}

// ChunkSourceWithWarnings 切块并返回超限警告。
//
// 算法与 Rust 逐行一致：按片段前缀和填充到目标字符数，再用 chooseChunkCutoff 回退到
// 章节 / 段落 / 行边界；章节边界强制另起一块，段落 / 行边界仅在块已填充至少一半
// 目标时采用。单个片段超过硬上限时独占一块并报告，不截断。
func ChunkSourceWithWarnings(doc *SourceDoc, config ChunkConfig) ([]Chunk, []ChunkWarning) {
	target := config.TargetChars
	if target < 1 {
		target = 1
	}
	maxChars := config.MaxChars
	if maxChars < target {
		maxChars = target
	}

	chunkAtoms := collectChunkAtoms(doc)
	if len(chunkAtoms) == 0 {
		return []Chunk{}, []ChunkWarning{}
	}

	// prefix[i] = 前 i 个 chunkAtom 的字符数之和。
	prefix := make([]int, len(chunkAtoms)+1)
	for index, chunkAtom := range chunkAtoms {
		prefix[index+1] = prefix[index] + utf8.RuneCountInString(chunkAtom.segment.Text)
	}

	type span struct{ start, end int }
	ranges := make([]span, 0, len(chunkAtoms)/4+1)
	start := 0
	for start < len(chunkAtoms) {
		end := start
		chars := 0
		for end < len(chunkAtoms) {
			segmentChars := prefix[end+1] - prefix[end]
			if end > start && chars+segmentChars > target {
				break
			}
			chars += segmentChars
			end++
			// 单个 segment 已超过硬上限：不再拼接后续内容。
			if end-start == 1 && chars > maxChars {
				break
			}
		}

		cutoff := chooseChunkCutoff(chunkAtoms, prefix, start, end, target)
		if cutoff < start+1 {
			cutoff = start + 1
		}
		if cutoff > end {
			cutoff = end
		}
		ranges = append(ranges, span{start: start, end: cutoff})
		start = cutoff
	}

	texts := make([]string, len(ranges))
	for index, item := range ranges {
		texts[index] = chunkSegmentsText(chunkAtoms[item.start:item.end])
	}

	chunks := make([]Chunk, 0, len(ranges))
	warnings := make([]ChunkWarning, 0)
	for index, item := range ranges {
		order := uint32(index + 1)
		id := formatChunkID(order)
		segments := make([]SourceSegment, item.end-item.start)
		for offset, chunkAtom := range chunkAtoms[item.start:item.end] {
			segments[offset] = chunkAtom.segment
		}
		chars := prefix[item.end] - prefix[item.start]
		prevContext := ""
		if index > 0 {
			prevContext = contextTailChars(texts[index-1], config.ContextChars)
		}
		nextContext := ""
		if index+1 < len(texts) {
			nextContext = contextHeadChars(texts[index+1], config.ContextChars)
		}

		for _, segment := range segments {
			segmentChars := utf8.RuneCountInString(segment.Text)
			if segmentChars > maxChars {
				warnings = append(warnings, ChunkWarning{
					ChunkID:   id,
					SegmentID: segment.ID,
					Chars:     saturatingUint32(segmentChars),
					MaxChars:  saturatingUint32(maxChars),
				})
			}
		}

		chunks = append(chunks, Chunk{
			ID:          id,
			Order:       order,
			Segments:    segments,
			PrevContext: prevContext,
			NextContext: nextContext,
			Chars:       saturatingUint32(chars),
		})
	}

	return chunks, warnings
}

// formatChunkID 生成块 ID：`c0001`。
func formatChunkID(order uint32) string {
	return fmt.Sprintf("c%04d", order)
}

// chunkBoundary 是 chunkAtom 的切块边界优先级。
type chunkBoundary uint8

const (
	// chunkBoundaryChapter：页面起点或章节标记，必须另起一块。
	chunkBoundaryChapter chunkBoundary = iota
	// chunkBoundaryParagraph：空行分隔的段落起点。
	chunkBoundaryParagraph
	// chunkBoundaryLine：普通行起点。
	chunkBoundaryLine
	// chunkBoundaryNone：同一行的后续片段。
	chunkBoundaryNone
)

// chunkAtom 是切块的最小输入：片段 + 其起点边界。
type chunkAtom struct {
	segment       SourceSegment
	chunkBoundary chunkBoundary
}

// collectChunkAtoms 把 SourceDoc 展平为带边界标记的 chunkAtom 序列。
//
// 页面首个 chunkAtom 与章节标记同等对待；行号跳跃说明中间有空行（段落），同页连续
// 行则只是行边界；同一行的后续片段不构成任何边界。
func collectChunkAtoms(doc *SourceDoc) []chunkAtom {
	chunkAtoms := make([]chunkAtom, 0, doc.SegmentCount())
	for _, page := range doc.Pages {
		for index, line := range page.Lines {
			lineBoundary := chunkBoundaryLine
			if index == 0 {
				lineBoundary = chunkBoundaryChapter
			} else if previous := page.Lines[index-1]; line.Line > previous.Line+1 {
				lineBoundary = chunkBoundaryParagraph
			}
			firstIsChapter := false
			if len(line.Segments) > 0 {
				first := line.Segments[0]
				firstIsChapter = first.Kind == SegmentKindChapter || strings.HasPrefix(first.Text, "[chapter:")
			}

			for segmentIndex, segment := range line.Segments {
				itemBoundary := chunkBoundaryNone
				if segmentIndex == 0 {
					if firstIsChapter {
						itemBoundary = chunkBoundaryChapter
					} else {
						itemBoundary = lineBoundary
					}
				}
				chunkAtoms = append(chunkAtoms, chunkAtom{segment: segment, chunkBoundary: itemBoundary})
			}
		}
	}
	return chunkAtoms
}

// chooseChunkCutoff 在 `(start, end]` 内选择切点：章节边界强制生效；段落 / 行边界在
// 块已填充至少一半目标时优先采用较晚者。
func chooseChunkCutoff(chunkAtoms []chunkAtom, prefix []int, start, end, target int) int {
	chunkBoundaryAt := func(index int) (chunkBoundary, bool) {
		if index < 0 || index >= len(chunkAtoms) {
			return chunkBoundaryNone, false
		}
		return chunkAtoms[index].chunkBoundary, true
	}

	// 章节 / 页面起点：最早出现者即切点，让章节标题开启新块。
	for index := start + 1; index <= end; index++ {
		if value, ok := chunkBoundaryAt(index); ok && value == chunkBoundaryChapter {
			return index
		}
	}

	minFill := (target + 1) / 2
	fill := func(index int) int {
		value := prefix[index] - prefix[start]
		if value < 0 {
			return 0
		}
		return value
	}

	for index := end; index >= start+1; index-- {
		if value, ok := chunkBoundaryAt(index); ok && value == chunkBoundaryParagraph && fill(index) >= minFill {
			return index
		}
	}

	// 若本次填充恰好停在行中间，优先回退到最近的行首；文档末尾直接收尾。
	if end < len(chunkAtoms) && chunkAtoms[end].chunkBoundary == chunkBoundaryNone {
		for index := end; index >= start+1; index-- {
			if value, ok := chunkBoundaryAt(index); ok && value == chunkBoundaryLine && fill(index) >= minFill {
				return index
			}
		}
	}

	return end
}

// chunkSegmentsText 生成块内文本：不同行之间补 `\n`，同一行片段直接连接。
//
// 行键取自片段 ID 去掉 `-s` 序号的部分，因此同一行的续片不会被换行拆开。
func chunkSegmentsText(chunkAtoms []chunkAtom) string {
	var builder strings.Builder
	previousLine := ""
	havePrevious := false
	for _, item := range chunkAtoms {
		lineKey := item.segment.ID
		if index := strings.LastIndex(lineKey, "-s"); index >= 0 {
			lineKey = lineKey[:index]
		}
		if havePrevious && previousLine != lineKey {
			builder.WriteByte('\n')
		}
		builder.WriteString(item.segment.Text)
		previousLine = lineKey
		havePrevious = true
	}
	return builder.String()
}

// contextHeadChars 取前 count 个 Unicode 标量；count 非正时返回空串。
func contextHeadChars(text string, count int) string {
	if count <= 0 {
		return ""
	}
	chars := []rune(text)
	if len(chars) <= count {
		return text
	}
	return string(chars[:count])
}

// contextTailChars 取后 count 个 Unicode 标量；count 非正时返回空串。
func contextTailChars(text string, count int) string {
	if count <= 0 {
		return ""
	}
	chars := []rune(text)
	if len(chars) <= count {
		return text
	}
	return string(chars[len(chars)-count:])
}

// saturatingUint32 把 int 饱和转换到 u32（Rust `saturating_u32` 的等价实现）。
func saturatingUint32(value int) uint32 {
	if value < 0 {
		return 0
	}
	if uint64(value) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(value)
}
