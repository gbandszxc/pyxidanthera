// Package translate 迁移 Rust `translation` 模块的文本层：原文解析、语义切块与
// 翻译产物 schema / 幂等读写。
//
// 本包与模型、宿主无关：输入是一篇 Pixiv 小说的原始正文，输出是可被切块、翻译、
// 审查与合并复用的 SourceDoc / Chunk 与 JSON 产物。落盘格式与 Rust serde 输出逐
// 字段一致（snake_case、枚举字符串值、字段省略规则），用户已有的检查点、产物与
// v1 旧缓存可直接续跑或只读兼容。
//
// 关键规则（沿用 Rust `translation::source`）：
//   - 只按「整行 trim 后完全等于 `[newpage]`」切页（大小写敏感），行内出现不切；
//   - 页码从 1 起，行号是页内 0 起，与阅读器 `NovelContent.vue` 的页 / 行契约一致；
//   - 空行不产生行；纯图片 / 跳转行产生 Markup 片段，由模型原样回填；
//   - `[chapter:X]` 产生 Chapter 片段；含 `[rb:A>B]` 的行产生 Ruby 片段；
//   - 单行超过 LongLineLimit 字符时按句末标点 / 空白切成多个片段，切点不落在
//     `[...]` / `[rb:...]` 标记内部；
//   - 片段 ID 为 `p<页三位>-l<行三位>-s<序号>`，由本模块生成，模型不得自造。
package translate

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// LongLineLimit 是单行超过该字符数时拆成多个片段的阈值。
const LongLineLimit = 1_500

// maxSourceBytes 是原文大小上限：Rust 按字节长度拒绝超过 8MB 的输入。
const maxSourceBytes = 8_000_000

// SegmentKind 是片段语义类型。
type SegmentKind string

const (
	// SegmentKindText 是普通可译文本（可能内联图片 / 跳转等标记）。
	SegmentKindText SegmentKind = "text"
	// SegmentKindChapter 是整行章节标记 `[chapter:X]`。
	SegmentKindChapter SegmentKind = "chapter"
	// SegmentKindRuby 是含 `[rb:A>B]` 注音标记的可译文本。
	SegmentKindRuby SegmentKind = "ruby"
	// SegmentKindMarkup 是纯标记行（图片 / 跳转），不送翻译，译文原样回填。
	SegmentKindMarkup SegmentKind = "markup"
)

// SourceSegment 是一个最小的翻译与校验单元。
//
// 不变量：ID 由 SegmentID 生成（`p003-l012-s0`）；Text 保留 `[rb:...]` 等标记；
// 同一行内各片段的 Text 顺序拼接即为行文本。
type SourceSegment struct {
	// ID 是稳定 ID：`p003-l012-s0`。
	ID string `json:"id"`
	// Text 是片段原文（保留 `[rb:...]` 等标记）。
	Text string `json:"text"`
	// Kind 是片段语义类型。
	Kind SegmentKind `json:"kind"`
}

// SourceLine 是页内一行：行号 0 起，与阅读器页内行号一致。
//
// 空行不产生 SourceLine，但后续行号仍按页内原始位置递增。
type SourceLine struct {
	// Line 是页内行号（0 起）。
	Line uint32 `json:"line"`
	// Text 是该行原始文本（trim 后，保留标记）。
	Text string `json:"text"`
	// Segments 是构成该行的片段；空行不会被构造。
	Segments []SourceSegment `json:"segments"`
}

// SourcePage 是一个阅读页：页码 1 起。
type SourcePage struct {
	// Page 是页码（1 起）。
	Page uint32 `json:"page"`
	// Text 是该页原始文本（已统一换行并 trim 两端，供页内行号映射）。
	Text string `json:"text"`
	// Lines 是该页解析出的行；空页的 Lines 为空切片。
	Lines []SourceLine `json:"lines"`
}

// SourceDoc 是整篇原文的稳定映射。
//
// 不变量：InputHash 由 pages 的 page/text 稳定序列化后取 SHA-256，不含目标语言；
// PageCount 至少为 1（空原文也视为 1 个空页）。
type SourceDoc struct {
	// Pages 是全部阅读页。
	Pages []SourcePage `json:"pages"`
	// InputHash 是对 pages 的 page/text 稳定序列化后的 SHA-256；不含目标语言。
	InputHash string `json:"input_hash"`
	// TargetLanguage 是目标语言代码（如 `zh-CN`）。
	TargetLanguage string `json:"target_language"`
}

// SegmentCount 返回全部片段数量（含 Markup；调用方需要真实可译数时可自行过滤）。
func (d SourceDoc) SegmentCount() int {
	count := 0
	for _, page := range d.Pages {
		for _, line := range page.Lines {
			count += len(line.Segments)
		}
	}
	return count
}

// PageCount 返回页数（空原文也视为 1 个空页，与阅读器切页一致）。
func (d SourceDoc) PageCount() uint32 {
	return uint32(len(d.Pages))
}

// SegmentID 生成片段 ID：`p003-l012-s0`。
//
// 页码 / 行号至少补足三位（更大的数字原样输出），序号不补零；ID 由本包生成，
// 是检查点与译文合并的唯一键。
func SegmentID(page, line, seq uint32) string {
	return fmt.Sprintf("p%03d-l%03d-s%d", page, line, seq)
}

// ParseSegmentID 解析片段 ID；格式不合法返回 ok=false。
//
// 只接受 `p` 前缀、`-l` / `-s` 分隔与纯 ASCII 十进制数字（允许前导零）；
// 超出 u32 或空段一律拒绝，避免模型自造 ID 混入合并。
func ParseSegmentID(id string) (page, line, seq uint32, ok bool) {
	rest, found := strings.CutPrefix(id, "p")
	if !found {
		return 0, 0, 0, false
	}
	pagePart, rest, found := strings.Cut(rest, "-l")
	if !found {
		return 0, 0, 0, false
	}
	linePart, seqPart, found := strings.Cut(rest, "-s")
	if !found {
		return 0, 0, 0, false
	}
	if pagePart == "" || linePart == "" || seqPart == "" {
		return 0, 0, 0, false
	}
	if !isASCIIDigits(pagePart) || !isASCIIDigits(linePart) || !isASCIIDigits(seqPart) {
		return 0, 0, 0, false
	}
	pageValue, err := strconv.ParseUint(pagePart, 10, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	lineValue, err := strconv.ParseUint(linePart, 10, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	seqValue, err := strconv.ParseUint(seqPart, 10, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return uint32(pageValue), uint32(lineValue), uint32(seqValue), true
}

// ParseSource 解析整篇原文，建立页 / 行 / 片段映射。
//
// 换行先归一化为 `\n`（CRLF / CR 均折成 LF），只按整行 `[newpage]` 切页；
// 错误只包含安全摘要，不包含原文正文。
func ParseSource(content, targetLanguage string) (SourceDoc, error) {
	if len(content) > maxSourceBytes {
		return SourceDoc{}, errors.New("原文超过 8MB，无法建立翻译映射")
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	rawPages := [][]string{{}}
	for _, line := range rustLines(normalized) {
		if strings.TrimSpace(line) == "[newpage]" {
			rawPages = append(rawPages, []string{})
			continue
		}
		last := len(rawPages) - 1
		rawPages[last] = append(rawPages[last], line)
	}

	pages := make([]SourcePage, 0, len(rawPages))
	for pageIndex, rawLines := range rawPages {
		pageNumber := uint32(pageIndex + 1)
		// 与阅读器一致：整页先 trim 两端，再按 \n 枚举页内行号。
		text := strings.TrimSpace(strings.Join(rawLines, "\n"))
		lines := make([]SourceLine, 0, len(rawLines))
		if text != "" {
			for lineIndex, raw := range strings.Split(text, "\n") {
				if line, ok := buildSourceLine(pageNumber, uint32(lineIndex), raw); ok {
					lines = append(lines, line)
				}
			}
		}
		pages = append(pages, SourcePage{Page: pageNumber, Text: text, Lines: lines})
	}

	return SourceDoc{
		Pages:          pages,
		InputHash:      sourceHash(pages),
		TargetLanguage: targetLanguage,
	}, nil
}

// rustLines 复刻 Rust `str::lines()`：按 `\n` 切分，末尾单个换行不产生额外空行。
//
// Rust 的 lines() 在空串上返回空迭代器，因此这里也返回 nil；中间的空行保留，
// 页内行号才能与阅读器保持一致。
func rustLines(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// buildSourceLine 解析页内一行；空白行返回 ok=false。
func buildSourceLine(page, line uint32, raw string) (SourceLine, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return SourceLine{}, false
	}

	if isSourceChapterLine(text) {
		return SourceLine{
			Line: line,
			Text: text,
			Segments: []SourceSegment{{
				ID:   SegmentID(page, line, 0),
				Text: text,
				Kind: SegmentKindChapter,
			}},
		}, true
	}

	// 纯标记行：去掉图片 / 跳转标记后没有可见文本。
	if strings.TrimSpace(sourceMarkupRE.ReplaceAllString(text, "")) == "" {
		return SourceLine{
			Line: line,
			Text: text,
			Segments: []SourceSegment{{
				ID:   SegmentID(page, line, 0),
				Text: text,
				Kind: SegmentKindMarkup,
			}},
		}, true
	}

	kind := SegmentKindText
	if sourceRubyRE.MatchString(text) {
		kind = SegmentKindRuby
	}
	parts := splitLongLine(text)
	segments := make([]SourceSegment, 0, len(parts))
	for seq, part := range parts {
		partKind := kind
		if kind == SegmentKindRuby && !sourceRubyRE.MatchString(part) {
			partKind = SegmentKindText
		}
		segments = append(segments, SourceSegment{
			ID:   SegmentID(page, line, uint32(seq)),
			Text: part,
			Kind: partKind,
		})
	}

	return SourceLine{Line: line, Text: text, Segments: segments}, true
}

func isSourceChapterLine(text string) bool {
	return strings.HasPrefix(text, "[chapter:") && strings.HasSuffix(text, "]")
}

// sourceMarkupRE 匹配图片 / 跳转标记；纯标记行判定与超长行切点都依赖它。
var sourceMarkupRE = regexp.MustCompile(`\[(?:pixivimage|uploadedimage|jump|jumpurl):[^\]]*\]`)

// sourceRubyRE 匹配行内注音标记 `[rb:A>B]`；A / B 均非空。
var sourceRubyRE = regexp.MustCompile(`\[rb:([^>\]]+)>([^\]]+)\]`)

// isSplitChar 报告字符是否为句末标点或空白：超长行的候选切点（切在字符之后，
// 字符仍留在前一片段）。
func isSplitChar(ch rune) bool {
	switch ch {
	case '。', '！', '？', '!', '?', '…', '；', ';', '、', '，', ',':
		return true
	}
	return unicode.IsSpace(ch)
}

// splitLongLine 把超长单行按句末标点 / 空白切成不超过 LongLineLimit 的片段。
//
// 切点只落在 `[...]` 深度为 0 的位置，因此不会切断 `[rb:A>B]` 或其他标记；
// 不丢弃任何字符，片段按顺序直接连接即可还原原文。
func splitLongLine(text string) []string {
	chars := []rune(text)
	count := len(chars)
	if count <= LongLineLimit {
		return []string{text}
	}

	// depth[k] 是处理完前 k 个字符后的方括号深度。
	depth := make([]int, count+1)
	current := 0
	for index, ch := range chars {
		switch ch {
		case '[':
			current++
		case ']':
			if current > 0 {
				current--
			}
		}
		depth[index+1] = current
	}

	isSafeCut := func(k int) bool {
		return k > 0 && k <= count && depth[k] == 0 && isSplitChar(chars[k-1])
	}

	parts := make([]string, 0, 4)
	start := 0
	for count-start > LongLineLimit {
		hard := start + LongLineLimit

		// 优先在硬上限之前、最近的句末标点 / 空白处切。
		cut := -1
		for k := hard; k >= start+1; k-- {
			if isSafeCut(k) {
				cut = k
				break
			}
		}
		if cut < 0 {
			// 否则向后找最近的合法边界（一个超长句子）。
			limit := start + 2*LongLineLimit
			if limit > count {
				limit = count
			}
			for k := hard + 1; k <= limit; k++ {
				if isSafeCut(k) {
					cut = k
					break
				}
			}
		}
		if cut < 0 {
			// 最后兜底：硬切，但向前挪到方括号之外。
			cut = hard
			for cut < count && depth[cut] != 0 {
				cut++
			}
		}
		if cut < start+1 {
			cut = start + 1
		}
		if cut > count {
			cut = count
		}
		parts = append(parts, string(chars[start:cut]))
		start = cut
	}
	if start < count {
		parts = append(parts, string(chars[start:]))
	}
	return parts
}

// sourceHash 对 pages 的 page/text 做稳定序列化后取 SHA-256（不含 target_language）。
//
// 序列化规则与 Rust 逐字一致：固定前缀 + 每页 `page`(u32 LE) + `text` 字节长度
// (u64 LE) + 文本 UTF-8 字节。已有任务的 manifest.input_hash 依赖该值复用，改动
// 会让用户的既有 Job 无法命中。
func sourceHash(pages []SourcePage) string {
	hasher := sha256.New()
	hasher.Write([]byte("pixiv-tool/translation-source/v2\x00"))
	var pageBytes [4]byte
	var lengthBytes [8]byte
	for _, page := range pages {
		binary.LittleEndian.PutUint32(pageBytes[:], page.Page)
		hasher.Write(pageBytes[:])
		binary.LittleEndian.PutUint64(lengthBytes[:], uint64(len(page.Text)))
		hasher.Write(lengthBytes[:])
		hasher.Write([]byte(page.Text))
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// isASCIIDigits 报告字符串是否非空且全部为 ASCII 数字。
func isASCIIDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}
