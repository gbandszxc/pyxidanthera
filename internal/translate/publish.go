// 发布投影：合并稿渲染、发布状态与早发布页选择。
//
// Markdown 合并稿规则沿用 Rust `core::exporter`：
//   - 整行 `[chapter:X]` → `## X`；
//   - 页间（原 `[newpage]`）→ `---`；
//   - `[jump:]` 整行删除；
//   - 整行图片标记 → `<!-- 图片占位 -->`；
//   - 行内 `[rb:A>B]` → `A(B)`。
//
// 纯文本渲染（RenderTxt，译文导出用）行级判定完全一致，仅输出串不同：章节标题
// 独占一行、页间空行、图片占位为 `（图片占位）`。
//
// 发布状态是确定性判断，不替代审查：只有每个块都有通过结构校验且版本匹配的
// 审查、整体复核 passed=true 时才为 PublishStatusComplete。
package translate

import (
	"regexp"
	"sort"
	"strings"
)

// ReviewedPages 是已审查且可提前投影的页集合。
type ReviewedPages struct {
	// Ready 是全部块已审查通过、无 critical / major 问题，可投影到正文的页。
	Ready []uint32
	// Pending 是仍待审查或存在阻断问题的页。
	Pending []uint32
}

// renderStyle 是合并稿渲染风格：行级判定一致，仅章节标题 / 页分隔 / 图片占位的写法不同。
type renderStyle int

const (
	// renderStyleMarkdown 使用 `## 标题`、`---` 页分隔与 `<!-- 图片占位 -->`。
	renderStyleMarkdown renderStyle = iota
	// renderStylePlainText 使用独占一行标题、空行页分隔与 `（图片占位）`。
	renderStylePlainText
	// renderStyleMarkup 是 EPUB 章节输入：保留 `[chapter:]` / `[rb:]` / 图片标记
	// 原样（由 epub.RenderXHTMLBody 统一转换），页间插入整行 `[newpage]`。
	renderStyleMarkup
)

// chapter 返回该风格的章节标题行。
func (s renderStyle) chapter(title string) string {
	switch s {
	case renderStyleMarkdown:
		return "\n## " + title + "\n"
	case renderStylePlainText:
		return "\n" + title + "\n"
	default:
		return "[chapter:" + title + "]\n"
	}
}

// pageBreak 返回该风格的页分隔串。
func (s renderStyle) pageBreak() string {
	switch s {
	case renderStyleMarkdown:
		return "\n---\n"
	case renderStylePlainText:
		return "\n\n"
	default:
		return "[newpage]\n"
	}
}

// imagePlaceholder 返回该风格的图片占位行；Markup 不经此方法（图片行保留原标记）。
func (s renderStyle) imagePlaceholder() string {
	switch s {
	case renderStyleMarkdown:
		return "<!-- 图片占位 -->\n"
	case renderStylePlainText:
		return "（图片占位）\n"
	default:
		return ""
	}
}

// renderDoc 渲染合并稿（Markdown / 纯文本共用行级逻辑）；缺失译文的行回退原文，
// 保证合并稿可读。
func renderDoc(doc *SourceDoc, pages map[uint32][]TranslatedLine, style renderStyle) string {
	var out []string
	for index, page := range doc.Pages {
		if index > 0 {
			out = append(out, style.pageBreak())
		}
		translated := make(map[uint32]string)
		for _, line := range pages[page.Page] {
			translated[line.Line] = line.Text
		}

		for _, line := range page.Lines {
			source := line.Text
			text, ok := translated[line.Line]
			if !ok {
				text = source
			}
			isChapter := len(line.Segments) > 0 && line.Segments[0].Kind == SegmentKindChapter

			switch {
			case isChapter:
				title := chapterTitle(text)
				if title == "" {
					title = chapterTitle(source)
				}
				out = append(out, style.chapter(title))
			case strings.HasPrefix(source, "[jump:"):
				continue
			case strings.HasPrefix(source, "[pixivimage:") || strings.HasPrefix(source, "[uploadedimage:"):
				// Markup 风格保留原标记行，交由 EPUB 渲染器输出图片占位块。
				if style == renderStyleMarkup {
					out = append(out, source)
				} else {
					out = append(out, style.imagePlaceholder())
				}
			case isPureMarkupLine(&line):
				// 其它纯标记行（如 [jumpurl:...]）按原文保留，不当作正文翻译。
				out = append(out, source)
			case style == renderStyleMarkup:
				// Markup 风格保留 [rb:] 标记原样，交由 EPUB 渲染器输出 <ruby>。
				out = append(out, text)
			default:
				out = append(out, applyRB(text))
			}
		}
	}
	return strings.Join(out, "\n")
}

// isPureMarkupLine 报告一行是否全部由纯标记片段构成。
func isPureMarkupLine(line *SourceLine) bool {
	for _, segment := range line.Segments {
		if segment.Kind != SegmentKindMarkup {
			return false
		}
	}
	return true
}

// applyRB 把行内 `[rb:A>B]` 转换为 `A(B)`；`A` 不能含 `>`，与 exporter 规则一致。
func applyRB(line string) string {
	return publishRBRE.ReplaceAllString(line, "${1}(${2})")
}

// RenderMarkdown 渲染 Markdown 合并稿；缺失译文的行回退原文。
func RenderMarkdown(doc *SourceDoc, pages map[uint32][]TranslatedLine) string {
	return renderDoc(doc, pages, renderStyleMarkdown)
}

// RenderTxt 渲染纯文本合并稿（译文导出用）；行级判定与 RenderMarkdown 一致。
func RenderTxt(doc *SourceDoc, pages map[uint32][]TranslatedLine) string {
	return renderDoc(doc, pages, renderStylePlainText)
}

// RenderMarkup 渲染 EPUB 章节输入（译文导出用）：保留 `[chapter:]` / `[rb:]` /
// 图片标记原样、页间插整行 `[newpage]`，缺失译文的行回退原文；标记 → XHTML 的
// 转换交给 epub.RenderXHTMLBody。
func RenderMarkup(doc *SourceDoc, pages map[uint32][]TranslatedLine) string {
	return renderDoc(doc, pages, renderStyleMarkup)
}

// TranslationFilenameSuffix 返回译文导出文件名的语言后缀：`zh-CN` → `CN`、
// `zh-TW` → `TW`，其余取 `-` / `_` 前主码大写（`en` → `EN`）；空值回落 `CN`
// （默认目标语言）。
func TranslationFilenameSuffix(targetLanguage string) string {
	parts := splitLanguageTag(strings.TrimSpace(targetLanguage))
	base := strings.ToLower(parts[0])
	switch base {
	case "zh":
		region := ""
		if len(parts) > 1 {
			region = strings.ToUpper(parts[1])
		}
		if region == "TW" {
			return "TW"
		}
		return "CN"
	case "":
		return "CN"
	}
	return strings.ToUpper(base)
}

// splitLanguageTag 按 `-` / `_` 切分语言标签并保留空段（含至少一个元素），
// 与 Rust `split(['-', '_'])` 的分段语义一致。
func splitLanguageTag(tag string) []string {
	parts := make([]string, 0, 2)
	start := 0
	for index := range len(tag) {
		if tag[index] == '-' || tag[index] == '_' {
			parts = append(parts, tag[start:index])
			start = index + 1
		}
	}
	return append(parts, tag[start:])
}

// ComputePublishStatus 判定发布状态（目标语言按原文 / 译文自动判断）。
//
// 与 PublishStatusWithPolicy(.., nil, nil) 等价；命名避免与类型 PublishStatus 冲突。
func ComputePublishStatus(chunks []Chunk, drafts []Draft, reviews []Review, globalReview *GlobalReview) PublishStatus {
	return PublishStatusWithLanguage(chunks, drafts, reviews, globalReview, nil)
}

// PublishStatusWithLanguage 判定发布状态，并显式指定目标语言。
func PublishStatusWithLanguage(chunks []Chunk, drafts []Draft, reviews []Review, globalReview *GlobalReview, targetLanguage *string) PublishStatus {
	return PublishStatusWithPolicy(chunks, drafts, reviews, globalReview, targetLanguage, nil)
}

// PublishStatusWithPolicy 判定发布状态，并豁免旧约束中锁定为假名的术语。
//
// 判定顺序（与 Rust 一致，任何「需处理」条件先返回 NeedsAttention）：
// 空块列表 → NeedsAttention；草稿 needs_repair / 结构校验失败 / 审查含阻断问题
// → NeedsAttention；缺草稿、缺本版审查、needs_fix、整体复核缺失 → 至少 Partial。
func PublishStatusWithPolicy(chunks []Chunk, drafts []Draft, reviews []Review, globalReview *GlobalReview, targetLanguage *string, exemptTerms []string) PublishStatus {
	if len(chunks) == 0 {
		return PublishStatusNeedsAttention
	}

	draftByChunk := make(map[string]*Draft, len(drafts))
	for index := range drafts {
		draftByChunk[drafts[index].ChunkID] = &drafts[index]
	}
	reviewByChunk := make(map[string]*Review, len(reviews))
	for index := range reviews {
		reviewByChunk[reviews[index].ChunkID] = &reviews[index]
	}

	complete := true
	for index := range chunks {
		chunk := &chunks[index]
		draft, ok := draftByChunk[chunk.ID]
		if !ok {
			// 尚未译出：属于「部分完成」，不是需要处理的错误。
			complete = false
			continue
		}
		if draft.NeedsRepair {
			return PublishStatusNeedsAttention
		}
		if ValidateDraftWithPolicy(chunk, draft, targetLanguage, exemptTerms) != nil {
			return PublishStatusNeedsAttention
		}
		review, ok := reviewByChunk[chunk.ID]
		if !ok {
			complete = false
			continue
		}
		if review.DraftVersion != draft.Version {
			complete = false
			continue
		}
		switch review.Verdict {
		case ReviewVerdictPass:
			// 通过结论可以携带 minor 建议（展示 / 可选修订），只有 critical /
			// major 阻断发布。submit_review 已在入口拒绝 pass + blocking，这里
			// 再做一次确定性兜底（ADR 0038）。
			if hasBlockingIssue(review.Issues) {
				return PublishStatusNeedsAttention
			}
		case ReviewVerdictNeedsFix:
			if hasBlockingIssue(review.Issues) {
				return PublishStatusNeedsAttention
			}
			complete = false
		}
	}

	switch {
	case globalReview == nil:
		complete = false
	case !globalReview.Passed:
		return PublishStatusNeedsAttention
	}

	if complete {
		return PublishStatusComplete
	}
	return PublishStatusPartial
}

// hasBlockingIssue 报告问题列表里是否有 critical / major 问题（minor 不阻塞）。
func hasBlockingIssue(issues []Issue) bool {
	for _, issue := range issues {
		if IsBlocking(issue) {
			return true
		}
	}
	return false
}

// ComputeReviewedPages 早发布投影：只返回全部块已审查通过、且无 critical / major
// 问题的页。
//
// 与 ReviewedPagesWithPolicy(.., nil, nil) 等价；命名避免与类型 ReviewedPages 冲突。
func ComputeReviewedPages(chunks []Chunk, drafts []Draft, reviews []Review) ReviewedPages {
	return ReviewedPagesWithLanguage(chunks, drafts, reviews, nil)
}

// ReviewedPagesWithLanguage 早发布投影，并显式指定目标语言。
func ReviewedPagesWithLanguage(chunks []Chunk, drafts []Draft, reviews []Review, targetLanguage *string) ReviewedPages {
	return ReviewedPagesWithPolicy(chunks, drafts, reviews, targetLanguage, nil)
}

// ReviewedPagesWithPolicy 早发布投影，并豁免旧约束中锁定为假名的术语。
//
// 一页就绪的条件：该页涉及的所有块都有 reviewed、非 needs_repair 的草稿，草稿
// 通过结构校验，且有版本匹配、verdict=pass 且无阻断问题的审查。
func ReviewedPagesWithPolicy(chunks []Chunk, drafts []Draft, reviews []Review, targetLanguage *string, exemptTerms []string) ReviewedPages {
	draftByChunk := make(map[string]*Draft, len(drafts))
	for index := range drafts {
		draftByChunk[drafts[index].ChunkID] = &drafts[index]
	}
	reviewByChunk := make(map[string]*Review, len(reviews))
	for index := range reviews {
		reviewByChunk[reviews[index].ChunkID] = &reviews[index]
	}
	chunkByID := make(map[string]*Chunk, len(chunks))
	for index := range chunks {
		chunkByID[chunks[index].ID] = &chunks[index]
	}

	pageChunks := make(map[uint32]map[string]bool)
	for index := range chunks {
		for _, segment := range chunks[index].Segments {
			page, _, _, ok := ParseSegmentID(segment.ID)
			if !ok {
				continue
			}
			set, ok := pageChunks[page]
			if !ok {
				set = make(map[string]bool)
				pageChunks[page] = set
			}
			set[chunks[index].ID] = true
		}
	}

	pages := make([]uint32, 0, len(pageChunks))
	for page := range pageChunks {
		pages = append(pages, page)
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i] < pages[j] })

	result := ReviewedPages{Ready: make([]uint32, 0), Pending: make([]uint32, 0)}
	for _, page := range pages {
		ready := true
		for chunkID := range pageChunks[page] {
			chunk, ok := chunkByID[chunkID]
			if !ok {
				ready = false
				break
			}
			if !reviewedChunkReady(chunk, draftByChunk[chunkID], reviewByChunk[chunkID], targetLanguage, exemptTerms) {
				ready = false
				break
			}
		}
		if ready {
			result.Ready = append(result.Ready, page)
		} else {
			result.Pending = append(result.Pending, page)
		}
	}
	return result
}

// reviewedChunkReady 判定单块是否满足早发布条件。
func reviewedChunkReady(chunk *Chunk, draft *Draft, review *Review, targetLanguage *string, exemptTerms []string) bool {
	if draft == nil || !draft.Reviewed || draft.NeedsRepair {
		return false
	}
	if ValidateDraftWithPolicy(chunk, draft, targetLanguage, exemptTerms) != nil {
		return false
	}
	if review == nil {
		return false
	}
	return review.DraftVersion == draft.Version &&
		review.Verdict == ReviewVerdictPass &&
		!hasBlockingIssue(review.Issues)
}

// publishRBRE 匹配行内注音标记 `[rb:A>B]`；与 exporter 一致要求 A / B 均非空
// （`a[rb:x>]b` 不转换）。
var publishRBRE = regexp.MustCompile(`\[rb:([^>]+)>([^\]]+)\]`)
