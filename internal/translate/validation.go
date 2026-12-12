// 译文结构与标记校验、约束策略审计、页行合并（Pass 3 / 发布前确定性检查）。
//
// 这些检查不替代独立审查，但能挡住结构性错误：缺段、重复、顺序错乱、空译文、
// Markup / Chapter / Ruby 标记被破坏、数字 / URL / 跳转标记数量变化，以及明显的
// 目标语言残留。问题只含片段 ID、类型、严重度与判定说明，不含原文或译文正文，
// 因此可以安全落盘与跨 IPC 展示。
//
// 与 Rust `translation::validation` 逐条对齐：问题种类、严重度、中文文案与排序
// 规则一致；ADR 0038 的「minor 只展示、major / critical 阻断交付」由 IsBlocking
// 统一判定。
package translate

import (
	"cmp"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/textutil"
)

// MaxSegmentChars 是单片段译文长度上限。
const MaxSegmentChars = 100_000

// kaomojiKana 是颜文字里允许出现的假名标点：不判为未翻译残留。
var kaomojiKana = map[rune]bool{'・': true, '･': true, 'ﾉ': true, 'ﾟ': true, 'ﾞ': true}

// kanaResidueIssueLimit 是单次校验最多逐片段报告的假名残留条数，超出部分合并为一条汇总。
const kanaResidueIssueLimit = 24

// hanRatioLimitPercent 是中译外时允许保留的汉字占比（百分比）。
const hanRatioLimitPercent = 30

// 结构校验用正则；与 Rust 侧逐字一致（含 `jumpuri`，与原文解析的标记集合不同）。
var (
	validationMarkerRE = regexp.MustCompile(`\[(?:pixivimage|uploadedimage|jump|jumpurl|jumpuri):[^\]]*\]`)
	validationURLRE    = regexp.MustCompile(`https?://[^\s\]\)]+`)
	rubyBlockRE        = regexp.MustCompile(`\[rb:[^\]]*\]`)
	inlineCodeRE       = regexp.MustCompile("`[^`\\n]*`")
	styleConflictRE    = regexp.MustCompile(`(?:保留|保留原文|保留日文)[^，。；,;\n]{0,16}(?:拟声|拟态|假名)|(?:拟声|拟态|假名)[^，。；,;\n]{0,16}(?:保留|保留原文)`)
	styleNegatedRE     = regexp.MustCompile(`不保留[^，。；,;\n]{0,16}`)
)

// ValidateDraft 校验单块草稿；不指定目标语言时按原文 / 译文自动判断语言组合。
//
// 返回 nil 表示通过；非 nil 的切片按 (片段 ID, 问题类型, 说明) 排序，保证同一组
// 输入产生相同顺序的问题。
func ValidateDraft(chunk *Chunk, draft *Draft) []Issue {
	return ValidateDraftWithLanguage(chunk, draft, nil)
}

// ValidateDraftWithLanguage 校验单块草稿，并显式指定目标语言（如 `zh-CN` / `en`）。
//
// 日译目标的假名残留按「拟声词必须翻译、片假名专名必须转为目标语言或英语、
// 颜文字原样保留」判定；旧任务中已冻结的假名锁定术语由调用方通过
// ValidateDraftWithPolicy 传入豁免，避免历史约束被判为残留。
func ValidateDraftWithLanguage(chunk *Chunk, draft *Draft, targetLanguage *string) []Issue {
	return ValidateDraftWithPolicy(chunk, draft, targetLanguage, nil)
}

// 每个 ID 只保存首次出现的译文。重复片段仍参与语言统计，但不做单段保真检查。
type draftMatch struct {
	known, duplicate bool
	first            *TranslatedSegment
}

// ValidateDraftWithPolicy 与 ValidateDraftWithLanguage 相同，但豁免旧约束中
// 锁定为假名的术语。
func ValidateDraftWithPolicy(chunk *Chunk, draft *Draft, targetLanguage *string, exemptTerms []string) []Issue {
	var issues []Issue
	matches := make(map[string]draftMatch, len(chunk.Segments))
	for _, segment := range chunk.Segments {
		matches[segment.ID] = draftMatch{known: true}
	}
	unique := make([]string, 0, len(draft.Segments))
	for i := range draft.Segments {
		seg := &draft.Segments[i]
		match := matches[seg.ID]
		if !match.known {
			issues = append(issues, newIssue(seg.ID, "unknown_segment", SeverityCritical, "草稿包含本块之外的片段"))
		}
		if match.first == nil {
			match.first = seg
			unique = append(unique, seg.ID)
		} else if !match.duplicate {
			match.duplicate = true
			issues = append(issues, newIssue(seg.ID, "duplicate_segment", SeverityCritical, "草稿重复包含该片段"))
		}
		matches[seg.ID] = match
	}

	// 比较去重后的草稿与原文中实际出现的 ID。缺段本身不算乱序；
	// 仅长度不等时沿用末个实际 ID 作为锚点。
	present, mismatch := 0, -1
	for i := range chunk.Segments {
		source := &chunk.Segments[i]
		match := matches[source.ID]
		if match.first == nil {
			issues = append(issues, newIssue(source.ID, "missing_segment", SeverityCritical, "草稿缺少该片段"))
			continue
		}
		if mismatch < 0 && present < len(unique) && unique[present] != source.ID {
			mismatch = present
		}
		present++
		if !match.duplicate {
			checkSegment(source, match.first, &issues)
		}
	}
	if mismatch < 0 && present != len(unique) {
		mismatch = len(unique) - 1
	}
	if mismatch >= 0 {
		issues = append(issues, newIssue(unique[mismatch], "order_mismatch", SeverityCritical, "草稿片段顺序与本块不一致"))
	}
	checkLanguagePurity(chunk, matches, targetLanguage, exemptTerms, &issues)
	slices.SortStableFunc(issues, func(a, b Issue) int {
		return cmp.Or(cmp.Compare(a.SegmentID, b.SegmentID), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Detail, b.Detail))
	})
	return issues
}

// newIssue 构造一条问题记录；detail 只写判定说明，不得包含原文或译文正文。
func newIssue(segmentID, kind string, severity Severity, detail string) Issue {
	return Issue{SegmentID: segmentID, Kind: kind, Severity: severity, Detail: detail}
}

// checkSegment 检查单个已唯一匹配的片段：空译文、长度、标记结构与保真计数。
func checkSegment(source *SourceSegment, translated *TranslatedSegment, issues *[]Issue) {
	raw := translated.Text
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		*issues = append(*issues, newIssue(source.ID, "empty_translation", SeverityMajor, "译文为空"))
		return
	}
	if utf8.RuneCountInString(trimmed) > MaxSegmentChars {
		*issues = append(*issues, newIssue(source.ID, "translation_too_long", SeverityMajor, "译文超过单片段长度上限"))
	}

	if source.Kind == SegmentKindMarkup {
		if raw != source.Text {
			*issues = append(*issues, newIssue(source.ID, "markup_modified", SeverityMajor, "纯标记行必须原样返回"))
		}
		return
	}

	if source.Kind == SegmentKindRuby || strings.Contains(trimmed, "[rb:") || source.Kind == SegmentKindChapter && strings.Contains(source.Text, "[rb:") {
		count := strings.Count(trimmed, "[rb:")
		if strings.Count(source.Text, "[rb:") != count || len(sourceRubyRE.FindAllStringIndex(trimmed, -1)) != count {
			*issues = append(*issues, newIssue(source.ID, "ruby_markup", SeverityMajor, "注音标记结构应保持为 [rb:原文>注音]"))
		}
	}

	if source.Kind == SegmentKindChapter {
		if chapterTitle(trimmed) == "" {
			*issues = append(*issues, newIssue(source.ID, "chapter_markup", SeverityMajor, "章节标记结构应保持为 [chapter:标题]"))
		}
		return
	}

	// 标记 / 数字 / URL 数量必须与原文一致；纯标记行已在上面提前返回。
	sourceMarkers := markerCount(source.Text)
	destMarkers := markerCount(trimmed)
	if sourceMarkers != destMarkers {
		*issues = append(*issues, newIssue(source.ID, "markup_count_mismatch", SeverityMajor, "图片 / 跳转标记数量与原文不一致"))
	}

	sourceDigits := digitCount(source.Text)
	destDigits := digitCount(trimmed)
	if sourceDigits != destDigits {
		*issues = append(*issues, newIssue(source.ID, "number_mismatch", SeverityMajor, "数字数量与原文不一致"))
	}

	sourceURLs := urlCount(source.Text)
	destURLs := urlCount(trimmed)
	if sourceURLs != destURLs {
		*issues = append(*issues, newIssue(source.ID, "url_mismatch", SeverityMajor, "URL 数量与原文不一致"))
	}
}

// checkLanguagePurity 判定目标语言残留：日译目标零容忍假名，中译英限制汉字占比。
func checkLanguagePurity(chunk *Chunk, matches map[string]draftMatch, targetLanguage *string, exemptTerms []string, issues *[]Issue) {
	if targetLanguage != nil && strings.HasPrefix(*targetLanguage, "ja") {
		return
	}
	var source, dest languageCounts
	for _, seg := range chunk.Segments {
		if seg.Kind == SegmentKindMarkup {
			continue
		}
		source.add(seg.Text)
		if first := matches[seg.ID].first; first != nil {
			dest.add(first.Text)
		}
	}
	if source.total == 0 || dest.total == 0 {
		return
	}

	sourceIsJapanese := source.kana*100 >= source.total*5
	// 日译目标（中文或其他非日语）：假名零容忍。拟声词必须翻译，片假名专名
	// 必须转为目标语言或英语；颜文字标点与旧约束的锁定术语豁免。
	if sourceIsJapanese && (targetLanguage != nil || dest.han*100 >= dest.total*30) && dest.kana > 0 {
		reported := 0
		for index := range chunk.Segments {
			source := &chunk.Segments[index]
			if source.Kind == SegmentKindMarkup {
				continue
			}
			first := matches[source.ID].first
			if first == nil || !containsKanaExceptKaomoji(first.Text) || !containsKanaExceptKaomoji(stripKanaExempt(first.Text, exemptTerms)) {
				continue
			}
			reported++
			if reported <= kanaResidueIssueLimit {
				*issues = append(*issues, newIssue(source.ID, "japanese_residue", SeverityMajor,
					"译文残留未处理假名：拟声词必须翻译，片假名专名必须转为目标语言或英语；颜文字与锁定术语除外"))
			}
		}
		if reported > kanaResidueIssueLimit {
			*issues = append(*issues, newIssue(chunkAnchor(chunk), "japanese_residue", SeverityMajor,
				fmt.Sprintf("另有 %d 个片段残留未处理假名", reported-kanaResidueIssueLimit)))
		}
	}

	sourceIsChinese := !sourceIsJapanese && source.han*100 >= source.total*30
	targetIsEN := (targetLanguage != nil && strings.HasPrefix(*targetLanguage, "en")) ||
		(targetLanguage == nil && dest.latin*100 >= dest.total*50)
	if sourceIsChinese && targetIsEN && dest.han*100 > dest.total*hanRatioLimitPercent {
		*issues = append(*issues, newIssue(chunkAnchor(chunk), "target_language_purity", SeverityMajor,
			fmt.Sprintf("中译外时汉字残留比例偏高：%d%%，上限 %d%%",
				dest.han*100/dest.total, hanRatioLimitPercent)))
	}
}

// chunkAnchor 是汇总类问题的锚点片段 ID（首片段；空块回落 `chunk`）。
func chunkAnchor(chunk *Chunk) string {
	if len(chunk.Segments) > 0 {
		return chunk.Segments[0].ID
	}
	return "chunk"
}

// stripKanaExempt 去掉不参与假名残留判定的内容：旧锁定术语、ruby 标记、URL 与 inline code。
func stripKanaExempt(text string, exemptTerms []string) string {
	out := text
	for _, term := range exemptTerms {
		if term == "" || !strings.ContainsFunc(term, IsKana) {
			continue
		}
		out = strings.ReplaceAll(out, term, " ")
	}
	out = rubyBlockRE.ReplaceAllString(out, " ")
	out = validationURLRE.ReplaceAllString(out, " ")
	out = inlineCodeRE.ReplaceAllString(out, " ")
	return out
}

// IsKana 报告字符是否属于平假名 / 片假名（含长音符、半角片假名与片假名标点）。
func IsKana(ch rune) bool {
	switch {
	case ch >= 0x3040 && ch <= 0x309F: // 平假名
		return true
	case ch >= 0x30A0 && ch <= 0x30FF: // 片假名（含 ー）
		return true
	case ch >= 0x31F0 && ch <= 0x31FF: // 片假名扩展
		return true
	case ch >= 0xFF66 && ch <= 0xFF9D: // 半角片假名
		return true
	}
	return false
}

// isHan 报告字符是否属于 CJK 统一表意文字（含扩展区与兼容区）。
func isHan(ch rune) bool {
	switch {
	case ch >= 0x3400 && ch <= 0x4DBF:
		return true
	case ch >= 0x4E00 && ch <= 0x9FFF:
		return true
	case ch >= 0xF900 && ch <= 0xFAFF:
		return true
	case ch >= 0x20000 && ch <= 0x2FA1F:
		return true
	}
	return false
}

// chapterTitle 从 `[chapter:标题]` 提取标题；结构不符或标题为空返回空串。
//
// 先整体 trim，兼容模型偶发的前导 / 尾随空白；章节标题不允许为空，空标题按结构
// 破坏处理（返回空串），由调用方报告 chapter_markup。
func chapterTitle(text string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "[chapter:")
	if !ok {
		return ""
	}
	rest, ok = strings.CutSuffix(rest, "]")
	if !ok {
		return ""
	}
	title := strings.TrimSpace(rest)
	return title
}

// markerCount 统计图片 / 跳转标记数量。
func markerCount(text string) int {
	if !strings.Contains(text, "[") {
		return 0
	}
	return len(validationMarkerRE.FindAllStringIndex(text, -1))
}

// urlCount 统计 URL 数量。
func urlCount(text string) int {
	if !strings.Contains(text, "http") {
		return 0
	}
	return len(validationURLRE.FindAllStringIndex(text, -1))
}

// digitCount 统计 ASCII 数字字符数（全角数字不算，与 Rust 一致）。
func digitCount(text string) int {
	count := 0
	for _, ch := range text {
		if ch >= '0' && ch <= '9' {
			count++
		}
	}
	return count
}

// 按片段直接累计，与先拼接所有非纯标记行再统计等价。
type languageCounts struct {
	total, kana, han, latin int
}

func (c *languageCounts) add(text string) {
	for _, ch := range text {
		if unicode.IsSpace(ch) {
			continue
		}
		c.total++
		switch {
		case IsKana(ch):
			c.kana++
		case isHan(ch):
			c.han++
		case 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z':
			c.latin++
		}
	}
}

// ----------------------------------------------------------------------
// 约束与语言策略冲突
// ----------------------------------------------------------------------

// ConstraintPolicyConflict 是一条约束策略冲突：锁定译名仍为假名原文，或风格要求
// 保留拟声词 / 假名。字段与 Rust 同形（Option 序列化为 null）。
type ConstraintPolicyConflict struct {
	// Field 是冲突字段：`term` 或 `style`。
	Field string `json:"field"`
	// SourceTerm 是冲突术语原文；风格冲突时为 nil。
	SourceTerm *string `json:"source_term"`
	// ChunkID 是冲突来源块；冻结阶段恒为 nil，保留字段与 Rust 一致。
	ChunkID *string `json:"chunk_id"`
	// Message 是给用户的修复指引（中文）。
	Message string `json:"message"`
}

// StylePolicyConflict 报告风格里是否同时出现「保留」与「拟声 / 拟态 / 假名」。
//
// 允许「颜文字原样保留」；「不保留日文假名读音」这类否定表述先剔除，避免把
// 规范注释策略误判成冲突。
func stylePolicyConflict(style string) bool {
	cleaned := styleNegatedRE.ReplaceAllString(style, " ")
	return styleConflictRE.MatchString(cleaned)
}

// AuditConstraintPolicy 校验冻结约束是否符合语言策略（拟声词必须翻译、专名用
// 目标语言或英语、颜文字原样保留）。目标语言为日语时不做检查。
//
// 调用方在扫描提交与冻结前都必须审计；非空结果对应工具错误
// `constraint_policy_conflict`，由 Job 层负责组装错误载荷。
func AuditConstraintPolicy(terms []AgentTerm, style, targetLanguage string) []ConstraintPolicyConflict {
	conflicts := make([]ConstraintPolicyConflict, 0)
	if strings.HasPrefix(targetLanguage, "ja") {
		return conflicts
	}
	for _, term := range terms {
		if containsKanaExceptKaomoji(term.LockedTranslation) {
			source := term.SourceTerm
			conflicts = append(conflicts, ConstraintPolicyConflict{
				Field:      "term",
				SourceTerm: &source,
				ChunkID:    nil,
				Message:    "锁定译名不得使用假名原文：优先目标语言译名，没有合适译名时使用官方英文名或通行罗马字",
			})
		}
	}
	if stylePolicyConflict(style) {
		conflicts = append(conflicts, ConstraintPolicyConflict{
			Field:      "style",
			SourceTerm: nil,
			ChunkID:    nil,
			Message:    "风格不得要求保留拟声词或假名：拟声词必须翻译；颜文字可以原样保留",
		})
	}
	return conflicts
}

// containsKanaExceptKaomoji 报告文本里是否有颜文字之外、需要翻译的假名。
func containsKanaExceptKaomoji(text string) bool {
	for _, ch := range text {
		if IsKana(ch) && !kaomojiKana[ch] {
			return true
		}
	}
	return false
}

// ----------------------------------------------------------------------
// 合并校验与页行合并
// ----------------------------------------------------------------------

// ValidateMerge 合并校验：所有块都有通过结构校验的 draft、无重复片段、页行顺序
// 单调、每页覆盖全部可译行。
func ValidateMerge(chunks []Chunk, drafts []Draft, pages map[uint32][]TranslatedLine) MergeReport {
	return ValidateMergeWithLanguage(chunks, drafts, pages, nil)
}

// ValidateMergeWithLanguage 合并校验，并显式指定目标语言（如 `zh-CN` / `en`）。
func ValidateMergeWithLanguage(chunks []Chunk, drafts []Draft, pages map[uint32][]TranslatedLine, targetLanguage *string) MergeReport {
	return ValidateMergeWithPolicy(chunks, drafts, pages, targetLanguage, nil)
}

// ValidateMergeWithPolicy 合并校验，并豁免旧约束中锁定为假名的术语。
func ValidateMergeWithPolicy(chunks []Chunk, drafts []Draft, pages map[uint32][]TranslatedLine, targetLanguage *string, exemptTerms []string) MergeReport {
	return ValidateMergeWithFallbacks(chunks, drafts, pages, targetLanguage, exemptTerms, nil)
}

// ValidateMergeWithFallbacks 检查最终页行。原文回退块只免译文检查，仍参与跨块去重和覆盖校验。
func ValidateMergeWithFallbacks(chunks []Chunk, drafts []Draft, pages map[uint32][]TranslatedLine, targetLanguage *string, exemptTerms []string, skipped map[string]struct{}) MergeReport {
	missingIDs := make(map[string]bool)
	duplicateIDs := make(map[string]bool)
	markupIssues := make([]Issue, 0)
	coverageOK := true
	orderOK := true

	// 跨块重复：同一 segment 只能出现一次。
	seen := make(map[string]bool, len(drafts))
	for _, draft := range drafts {
		for _, segment := range draft.Segments {
			if seen[segment.ID] {
				duplicateIDs[segment.ID] = true
			}
			seen[segment.ID] = true
		}
	}

	// 同一块的多份 draft 以最后一份为准（与 Rust BTreeMap::collect 一致）。
	draftByChunk := indexDrafts(drafts)

	type pageLine struct {
		page uint32
		line uint32
	}
	expectedLines := make(map[pageLine]bool)
	for index := range chunks {
		chunk := &chunks[index]
		for _, segment := range chunk.Segments {
			if page, line, _, ok := ParseSegmentID(segment.ID); ok {
				expectedLines[pageLine{page: page, line: line}] = true
			} else {
				// MergePages 无法投影的片段不能静默消失。
				missingIDs[segment.ID] = true
			}
		}

		draft, ok := draftByChunk[chunk.ID]
		if !ok {
			coverageOK = false
			for _, segment := range chunk.Segments {
				missingIDs[segment.ID] = true
			}
			continue
		}
		if _, fallback := skipped[chunk.ID]; fallback {
			continue
		}
		issues := ValidateDraftWithPolicy(chunk, draft, targetLanguage, exemptTerms)
		if issues == nil {
			continue
		}
		coverageOK = false
		for _, issue := range issues {
			switch issue.Kind {
			case "missing_segment":
				missingIDs[issue.SegmentID] = true
			case "duplicate_segment":
				duplicateIDs[issue.SegmentID] = true
			case "order_mismatch":
				orderOK = false
			case "markup_modified", "chapter_markup", "ruby_markup", "markup_count_mismatch":
				markupIssues = append(markupIssues, issue)
			}
		}
	}

	// 页行顺序必须严格单调。
	for _, lines := range pages {
		for index := 1; index < len(lines); index++ {
			if lines[index-1].Line >= lines[index].Line {
				orderOK = false
				break
			}
		}
	}

	// 页行覆盖：结果必须恰好覆盖全部可译行（缺行或多行都算不完整）。
	resultLines := make(map[pageLine]bool)
	for page, lines := range pages {
		for _, line := range lines {
			resultLines[pageLine{page: page, line: line.Line}] = true
		}
	}
	if len(resultLines) != len(expectedLines) {
		coverageOK = false
	} else {
		for key := range resultLines {
			if !expectedLines[key] {
				coverageOK = false
				break
			}
		}
	}

	if len(missingIDs) > 0 || len(duplicateIDs) > 0 {
		coverageOK = false
	}

	sort.SliceStable(markupIssues, func(i, j int) bool {
		if markupIssues[i].SegmentID != markupIssues[j].SegmentID {
			return markupIssues[i].SegmentID < markupIssues[j].SegmentID
		}
		return markupIssues[i].Kind < markupIssues[j].Kind
	})

	return MergeReport{
		CoverageOK:   coverageOK,
		OrderOK:      orderOK,
		DuplicateIDs: sortedKeys(duplicateIDs),
		MissingIDs:   sortedKeys(missingIDs),
		MarkupIssues: markupIssues,
	}
}

// sortedKeys 把集合按键字典序导出为切片；恒返回非 nil，保证 JSON 为 `[]`。
func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// MergePages 按原文的页、行、片段序号拼回译文。派生块会继承同一 Order，
// 反复细分后块 ID 的分配顺序不再等于阅读顺序。重复 ID 取第一份，缺段交给 ValidateMerge。
func MergePages(chunks []Chunk, drafts []Draft) map[uint32][]TranslatedLine {
	count := 0
	for _, draft := range drafts {
		count += len(draft.Segments)
	}
	translated := make(map[string]string, count)
	for _, draft := range drafts {
		for _, segment := range draft.Segments {
			if _, ok := translated[segment.ID]; !ok {
				translated[segment.ID] = segment.Text
			}
		}
	}

	type part struct {
		page, line, seq uint32
		text            string
	}
	parts := make([]part, 0, len(translated))
	for _, chunk := range chunks {
		for _, segment := range chunk.Segments {
			text, ok := translated[segment.ID]
			if !ok {
				continue
			}
			delete(translated, segment.ID)
			if page, line, seq, ok := ParseSegmentID(segment.ID); ok {
				parts = append(parts, part{page, line, seq, text})
			}
		}
	}
	slices.SortFunc(parts, func(a, b part) int {
		return cmp.Or(cmp.Compare(a.page, b.page), cmp.Compare(a.line, b.line), cmp.Compare(a.seq, b.seq))
	})

	pages := make(map[uint32][]TranslatedLine)
	for len(parts) > 0 {
		first := parts[0]
		end, size := 1, len(first.text)
		for end < len(parts) && parts[end].page == first.page && parts[end].line == first.line {
			size += len(parts[end].text)
			end++
		}
		text := first.text
		if end > 1 {
			var line strings.Builder
			line.Grow(size)
			for _, segment := range parts[:end] {
				line.WriteString(segment.text)
			}
			text = line.String()
		}
		pages[first.page] = append(pages[first.page], TranslatedLine{Line: first.line, Text: text})
		parts = parts[end:]
	}
	return pages
}

// ----------------------------------------------------------------------
// 注释策略归一化
// ----------------------------------------------------------------------

// annotationPolicyConflictMarkers 是与标记不变量冲突的注释策略表述。
//
// ruby 标记的数量与结构由 ValidateDraftWithPolicy 强制保持（ruby_markup），因此
// 注释策略只允许约束「读音内容」的处理方式；一旦扫描提出「删除标记 / 只取本体」
// 类要求，翻译子 Agent 将陷入「满足风格则提交被拒、满足校验则审查判违规」的死锁。
// 这里在提交 / 冻结前把冲突表述归一为可执行的规范值。
var annotationPolicyConflictMarkers = []string{
	"只取本体",
	"去注音",
	"不注音",
	"删除注音",
	"去掉注音",
	"去除注音",
	"删除标记",
	"去掉标记",
	"去除标记",
	"删除ruby",
	"去掉ruby",
	"去除ruby",
	"删除ruby标记",
	"去标记",
}

// CanonicalAnnotationPolicy 是与标记保持校验不冲突的规范注释策略值。
const CanonicalAnnotationPolicy = "保留 [rb:原文>读音] 标记结构，读音本地化为目标语言拼音；不保留日文假名读音"

// NormalizeAnnotationPolicy 归一化扫描提交的风格 JSON 中的「注释策略」维度。
//
// style 是协调者 submit_scan 提交的八维度 JSON 字符串。检测到与标记不变量冲突的
// 注释策略时返回 (归一化后的 style JSON, 冲突说明, true)；无冲突或 style 不是
// 合法 JSON 对象时返回 false（不触碰原值，其余维度原样保留）。
func NormalizeAnnotationPolicy(style string) (string, string, bool) {
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal([]byte(style), &object); err != nil || object == nil {
		return "", "", false
	}
	rawPolicy, ok := object["注释策略"]
	if !ok {
		return "", "", false
	}
	var original string
	if err := jsonv2.Unmarshal(rawPolicy, &original); err != nil {
		return "", "", false
	}
	lower := strings.ToLower(original)
	conflicted := false
	for _, marker := range annotationPolicyConflictMarkers {
		if strings.Contains(lower, marker) {
			conflicted = true
			break
		}
	}
	if !conflicted {
		return "", "", false
	}
	note := fmt.Sprintf(
		"注释策略「%s」要求删除注音标记，与标记保持校验（ruby_markup）冲突，已归一为保留结构、读音本地化",
		truncateChars(original, 80),
	)
	canonical, err := jsonv2.Marshal(CanonicalAnnotationPolicy)
	if err != nil {
		return "", "", false
	}
	object["注释策略"] = jsontext.Value(canonical)
	normalized, err := jsonv2.Marshal(object)
	if err != nil {
		return "", "", false
	}
	return string(normalized), note, true
}

// truncateChars 按字符数截断（不截断到多字节字符中间），超出追加省略号。
func truncateChars(text string, limit int) string {
	head := textutil.Head(text, limit)
	if len(head) < len(text) {
		return head + "…"
	}
	return head
}

// ----------------------------------------------------------------------
// 单块完成度判定（chunk_gate 的纯校验部分）
// ----------------------------------------------------------------------

// ChunkGate 是单块完成度判定：待处理状态、计数、返工目标与收尾判据共用同一口径。
type ChunkGate struct {
	// DraftValid 表示草稿存在、带当前 translate 版本戳且通过结构校验。
	//
	// 不含 needs_repair：该标记只表示草稿待返工，草稿本身仍然有效；否则待修块
	// 会被误判成「未翻译」。
	DraftValid bool
	// ReviewCurrent 只表示有匹配本版草稿的审查，含需要返工的结论。
	ReviewCurrent bool
	// ReviewPass 表示有效草稿有同块、同版、当前戳的通过结论，且无待修或阻断项。
	ReviewPass bool
	// NeedsRework 表示有效草稿标了待修，或当前审查为 needs_fix 或含阻断项。
	NeedsRework bool
}

// GateFrom 是 chunk_gate 的纯判定部分（不读写磁盘）：读取产物与版本戳由 Job 层
// 完成，这里只把「草稿 / 审查 / 版本戳」映射为完成度。四种调用点（派发检查、
// 状态、返工目标、收尾）必须共用它，避免口径漂移。
func GateFrom(chunk *Chunk, draft *Draft, draftStamped bool, review *Review, reviewStamped bool, targetLanguage *string, exemptTerms []string) ChunkGate {
	if !draftStamped || draft == nil || chunk == nil || chunk.ID != draft.ChunkID ||
		ValidateDraftWithPolicy(chunk, draft, targetLanguage, exemptTerms) != nil {
		return ChunkGate{}
	}
	gate := ChunkGate{DraftValid: true, NeedsRework: draft.NeedsRepair}
	if !reviewStamped || review == nil || review.ChunkID != chunk.ID || review.DraftVersion != draft.Version {
		return gate
	}
	gate.ReviewCurrent = true
	gate.NeedsRework = draft.NeedsRepair || review.Verdict == ReviewVerdictNeedsFix || hasBlockingIssue(review.Issues)
	gate.ReviewPass = !gate.NeedsRework && review.Verdict == ReviewVerdictPass
	return gate
}
