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

	"github.com/gbandszxc/pyxidanthera/internal/textutil"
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
// 片段和切点同步展平，块之间不共享可追加的容量。章节、页首强制另起一块，
// 其余边界在达到半个目标长度后才参与回退。
func ChunkSourceWithWarnings(doc *SourceDoc, config ChunkConfig) ([]Chunk, []ChunkWarning) {
	target := max(1, config.TargetChars)
	hard := max(target, config.MaxChars)
	count := doc.SegmentCount()
	segments := make([]SourceSegment, 0, count)
	points := make([]cutPoint, 0, count)
	for _, page := range doc.Pages {
		for i, line := range page.Lines {
			for j, seg := range line.Segments {
				before := chunkBoundaryNone
				if j == 0 {
					switch {
					case i == 0 || seg.Kind == SegmentKindChapter || strings.HasPrefix(seg.Text, "[chapter:"):
						before = chunkBoundaryChapter
					case line.Line > page.Lines[i-1].Line+1:
						before = chunkBoundaryParagraph
					default:
						before = chunkBoundaryLine
					}
				}
				segments = append(segments, seg)
				points = append(points, cutPoint{before, utf8.RuneCountInString(seg.Text)})
			}
		}
	}

	chunks := make([]Chunk, 0, min(count, len(doc.Pages)))
	warnings := []ChunkWarning{}
	for len(points) > 0 {
		n, chars := nextChunk(points, target)
		order := uint32(len(chunks) + 1)
		id := formatChunkID(order)
		chunks = append(chunks, Chunk{ID: id, Order: order, Segments: segments[:n:n], Chars: saturatingUint32(chars)})
		// 只有首片段可超过目标，且一定独占整块。
		if chars > hard {
			warnings = append(warnings, ChunkWarning{ChunkID: id, SegmentID: segments[0].ID, Chars: saturatingUint32(chars), MaxChars: saturatingUint32(hard)})
		}
		points, segments = points[n:], segments[n:]
	}

	if config.ContextChars > 0 && len(chunks) > 1 {
		for i, chunk := range chunks {
			text := SegmentsText(chunk.Segments)
			if i > 0 {
				chunks[i-1].NextContext = textutil.Head(text, config.ContextChars)
			}
			if i+1 < len(chunks) {
				chunks[i+1].PrevContext = textutil.Tail(text, config.ContextChars)
			}
		}
	}
	return chunks, warnings
}

// formatChunkID 生成块 ID：`c0001`。
func formatChunkID(order uint32) string {
	return fmt.Sprintf("c%04d", order)
}

type chunkBoundary uint8

const (
	chunkBoundaryNone chunkBoundary = iota
	chunkBoundaryLine
	chunkBoundaryParagraph
	chunkBoundaryChapter
)

type cutPoint struct {
	before chunkBoundary
	chars  int
}

// nextChunk 返回非空前缀的片段数和字符数。只记住半满后最后一次段落、行首的位置，
// 遇到章节马上返回，避免在密集短页上反复扫描剩余正文。
func nextChunk(points []cutPoint, target int) (int, int) {
	half := target/2 + target%2
	paragraph, paragraphChars := 0, 0
	line, lineChars := 0, 0
	total := points[0].chars
	for i := 1; i < len(points); i++ {
		p := points[i]
		if p.before == chunkBoundaryChapter {
			return i, total
		}
		if total >= half {
			switch p.before {
			case chunkBoundaryParagraph:
				paragraph, paragraphChars = i, total
			case chunkBoundaryLine:
				line, lineChars = i, total
			}
		}
		if total+p.chars > target {
			switch {
			case paragraph > 0:
				return paragraph, paragraphChars
			case p.before == chunkBoundaryNone && line > 0:
				return line, lineChars
			default:
				return i, total
			}
		}
		total += p.chars
	}
	if paragraph > 0 {
		return paragraph, paragraphChars
	}
	return len(points), total
}

// SegmentsText 拼接相邻上下文。只有换行才补换行符，同一行即使被细分也直接拼接。
func SegmentsText(segments []SourceSegment) string {
	if len(segments) == 1 {
		return segments[0].Text
	}
	var b strings.Builder
	var previous string
	for i, seg := range segments {
		key, _, _ := strings.Cut(seg.ID, "-s")
		if i > 0 && key != previous {
			b.WriteByte('\n')
		}
		b.WriteString(seg.Text)
		previous = key
	}
	return b.String()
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
