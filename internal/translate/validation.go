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
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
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
	validationRubyRE   = regexp.MustCompile(`\[rb:([^>\]]+)>([^\]]+)\]`)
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

// ValidateDraftWithPolicy 与 ValidateDraftWithLanguage 相同，但豁免旧约束中
// 锁定为假名的术语。
func ValidateDraftWithPolicy(chunk *Chunk, draft *Draft, targetLanguage *string, exemptTerms []string) []Issue {
	issues := make([]Issue, 0)

	expected := make([]string, 0, len(chunk.Segments))
	for _, segment := range chunk.Segments {
		expected = append(expected, segment.ID)
	}
	actual := make([]string, 0, len(draft.Segments))
	for _, segment := range draft.Segments {
		actual = append(actual, segment.ID)
	}
	expectedSet := make(map[string]bool, len(expected))
	for _, id := range expected {
		expectedSet[id] = true
	}
	actualSet := make(map[string]bool, len(actual))
	for _, id := range actual {
		actualSet[id] = true
	}

	// 缺失
	for _, id := range expected {
		if !actualSet[id] {
			issues = append(issues, newIssue(id, "missing_segment", SeverityCritical, "草稿缺少该片段"))
		}
	}
	// 未知
	for _, id := range actual {
		if !expectedSet[id] {
			issues = append(issues, newIssue(id, "unknown_segment", SeverityCritical, "草稿包含本块之外的片段"))
		}
	}
	// 重复
	counts := make(map[string]int, len(actual))
	for _, id := range actual {
		counts[id]++
	}
	reportedDuplicate := make(map[string]bool)
	for _, id := range actual {
		if counts[id] > 1 && !reportedDuplicate[id] {
			reportedDuplicate[id] = true
			issues = append(issues, newIssue(id, "duplicate_segment", SeverityCritical, "草稿重复包含该片段"))
		}
	}
	// 顺序：把实际 ID 去重后与「按预期顺序出现的已知 ID」比较。
	seen := make(map[string]bool, len(actual))
	actualUnique := make([]string, 0, len(actual))
	for _, id := range actual {
		if !seen[id] {
			seen[id] = true
			actualUnique = append(actualUnique, id)
		}
	}
	expectedPresent := make([]string, 0, len(expected))
	for _, id := range expected {
		if actualSet[id] {
			expectedPresent = append(expectedPresent, id)
		}
	}
	if !equalStrings(actualUnique, expectedPresent) {
		first := ""
		found := false
		for index := 0; index < len(actualUnique) && index < len(expectedPresent); index++ {
			if actualUnique[index] != expectedPresent[index] {
				first = actualUnique[index]
				found = true
				break
			}
		}
		// 前缀相同但长度不同：锚点取实际顺序的最后一个片段（与 Rust 的
		// `or_else(|| actual_unique.last())` 一致）。
		if !found && len(actualUnique) > 0 {
			first = actualUnique[len(actualUnique)-1]
		}
		issues = append(issues, newIssue(first, "order_mismatch", SeverityCritical, "草稿片段顺序与本块不一致"))
	}

	// 逐片段结构与保真。
	for index := range chunk.Segments {
		source := &chunk.Segments[index]
		var matched *TranslatedSegment
		matches := 0
		for segIndex := range draft.Segments {
			if draft.Segments[segIndex].ID == source.ID {
				matches++
				if matches == 1 {
					matched = &draft.Segments[segIndex]
				}
			}
		}
		if matches != 1 {
			continue
		}
		checkSegment(source, matched, &issues)
	}

	checkLanguagePurity(chunk, draft, targetLanguage, exemptTerms, &issues)

	// 确定性：同一组输入产生相同顺序的问题。
	sort.SliceStable(issues, func(i, j int) bool {
		left, right := issues[i], issues[j]
		if left.SegmentID != right.SegmentID {
			return left.SegmentID < right.SegmentID
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Detail < right.Detail
	})

	if len(issues) == 0 {
		return nil
	}
	return issues
}

// newIssue 构造一条问题记录；detail 只写判定说明，不得包含原文或译文正文。
func newIssue(segmentID, kind string, severity Severity, detail string) Issue {
	return Issue{SegmentID: segmentID, Kind: kind, Severity: severity, Detail: detail}
}

// equalStrings 按元素逐一比较两个字符串切片（nil 与空切片等价）。
func equalStrings(left, right []string) bool {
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

	switch source.Kind {
	case SegmentKindMarkup:
		if raw != source.Text {
			*issues = append(*issues, newIssue(source.ID, "markup_modified", SeverityMajor, "纯标记行必须原样返回"))
		}
		return
	case SegmentKindChapter:
		if chapterTitle(trimmed) == "" {
			*issues = append(*issues, newIssue(source.ID, "chapter_markup", SeverityMajor, "章节标记结构应保持为 [chapter:标题]"))
		}
		return
	case SegmentKindRuby:
		sourceOccurrences := strings.Count(source.Text, "[rb:")
		destOccurrences := strings.Count(trimmed, "[rb:")
		destValid := len(validationRubyRE.FindAllStringIndex(trimmed, -1))
		if sourceOccurrences != destOccurrences || destValid != destOccurrences {
			*issues = append(*issues, newIssue(source.ID, "ruby_markup", SeverityMajor, "注音标记结构应保持为 [rb:原文>注音]"))
		}
	case SegmentKindText:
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
func checkLanguagePurity(chunk *Chunk, draft *Draft, targetLanguage *string, exemptTerms []string, issues *[]Issue) {
	// 同一片段被重复给出时以第一次为准（与 Rust 的 find 语义一致）。
	translatedByID := make(map[string]string, len(draft.Segments))
	for _, segment := range draft.Segments {
		if _, ok := translatedByID[segment.ID]; !ok {
			translatedByID[segment.ID] = segment.Text
		}
	}

	var sourceText, translatedText strings.Builder
	for index := range chunk.Segments {
		source := &chunk.Segments[index]
		if source.Kind == SegmentKindMarkup {
			continue
		}
		sourceText.WriteString(source.Text)
		if text, ok := translatedByID[source.ID]; ok {
			translatedText.WriteString(text)
		}
	}

	sourceJoined := sourceText.String()
	translatedJoined := translatedText.String()
	sourceNonSpace := nonWhitespace(sourceJoined)
	destNonSpace := nonWhitespace(translatedJoined)
	if sourceNonSpace == 0 || destNonSpace == 0 {
		return
	}

	sourceKana := kanaCount(sourceJoined)
	destHan := hanCount(translatedJoined)
	sourceIsJapanese := sourceKana*100 >= sourceNonSpace*5
	explicitTarget := targetLanguage != nil
	explicitJA := targetLanguage != nil && strings.HasPrefix(*targetLanguage, "ja")
	explicitNonJA := explicitTarget && !explicitJA
	targetIsZh := (targetLanguage != nil && strings.HasPrefix(*targetLanguage, "zh")) ||
		(targetLanguage == nil && destHan*100 >= destNonSpace*30)

	// 日译目标（中文或其他非日语）：假名零容忍。拟声词必须翻译，片假名专名
	// 必须转为目标语言或英语；颜文字标点与旧约束的锁定术语豁免。
	if sourceIsJapanese && (explicitNonJA || (!explicitTarget && targetIsZh)) {
		reported := 0
		for index := range chunk.Segments {
			source := &chunk.Segments[index]
			if source.Kind == SegmentKindMarkup {
				continue
			}
			text, ok := translatedByID[source.ID]
			if !ok {
				continue
			}
			cleaned := stripKanaExempt(text, exemptTerms)
			residue := false
			for _, ch := range cleaned {
				if IsKana(ch) && !kaomojiKana[ch] {
					residue = true
					break
				}
			}
			if !residue {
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

	sourceIsChinese := hanCount(sourceJoined)*100 >= sourceNonSpace*30 && sourceKana*100 < sourceNonSpace*5
	explicitEN := targetLanguage != nil && strings.HasPrefix(*targetLanguage, "en")
	targetIsEN := explicitEN || (targetLanguage == nil && latinCount(translatedJoined)*100 >= destNonSpace*50)
	if sourceIsChinese && targetIsEN && destHan*100 > destNonSpace*hanRatioLimitPercent {
		*issues = append(*issues, newIssue(chunkAnchor(chunk), "target_language_purity", SeverityMajor,
			fmt.Sprintf("中译外时汉字残留比例偏高：%d%%，上限 %d%%",
				destHan*100/destNonSpace, hanRatioLimitPercent)))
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
	return len(validationMarkerRE.FindAllStringIndex(text, -1))
}

// urlCount 统计 URL 数量。
func urlCount(text string) int {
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

// nonWhitespace 统计非空白字符数。
func nonWhitespace(text string) int {
	count := 0
	for _, ch := range text {
		if !unicode.IsSpace(ch) {
			count++
		}
	}
	return count
}

// kanaCount 统计假名数量。
func kanaCount(text string) int {
	count := 0
	for _, ch := range text {
		if IsKana(ch) {
			count++
		}
	}
	return count
}

// hanCount 统计汉字数量。
func hanCount(text string) int {
	count := 0
	for _, ch := range text {
		if isHan(ch) {
			count++
		}
	}
	return count
}

// latinCount 统计 ASCII 字母数量。
func latinCount(text string) int {
	count := 0
	for _, ch := range text {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') {
			count++
		}
	}
	return count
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
	missingIDs := make(map[string]bool)
	duplicateIDs := make(map[string]bool)
	markupIssues := make([]Issue, 0)
	coverageOK := true
	orderOK := true

	// 跨块重复：同一 segment 只能出现一次。
	seen := make(map[string]int, len(drafts))
	for _, draft := range drafts {
		for _, segment := range draft.Segments {
			seen[segment.ID]++
		}
	}
	for id, count := range seen {
		if count > 1 {
			duplicateIDs[id] = true
		}
	}

	// 同一块的多份 draft 以最后一份为准（与 Rust BTreeMap::collect 一致）。
	draftByChunk := make(map[string]*Draft, len(drafts))
	for index := range drafts {
		draftByChunk[drafts[index].ChunkID] = &drafts[index]
	}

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

// MergePages 按块顺序与片段序号把译文拼回页 / 行；同一行多个片段直接连接。
//
// 缺失的片段跳过（由 ValidateMerge 报告），重复 ID 只取第一次出现；返回的每页
// 行号升序，页内行的结构可直接写入 result.json。
func MergePages(chunks []Chunk, drafts []Draft) map[uint32][]TranslatedLine {
	translated := make(map[string]string)
	for _, draft := range drafts {
		for _, segment := range draft.Segments {
			if _, ok := translated[segment.ID]; !ok {
				translated[segment.ID] = segment.Text
			}
		}
	}

	ordered := make([]*Chunk, len(chunks))
	for index := range chunks {
		ordered[index] = &chunks[index]
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Order != ordered[j].Order {
			return ordered[i].Order < ordered[j].Order
		}
		return ordered[i].ID < ordered[j].ID
	})

	acc := make(map[uint32]map[uint32]string)
	seen := make(map[string]bool)
	for _, chunk := range ordered {
		for _, segment := range chunk.Segments {
			if seen[segment.ID] {
				continue
			}
			seen[segment.ID] = true
			text, ok := translated[segment.ID]
			if !ok {
				continue
			}
			page, line, _, ok := ParseSegmentID(segment.ID)
			if !ok {
				continue
			}
			lines, ok := acc[page]
			if !ok {
				lines = make(map[uint32]string)
				acc[page] = lines
			}
			lines[line] += text
		}
	}

	pages := make(map[uint32][]TranslatedLine, len(acc))
	for page, lines := range acc {
		numbers := make([]uint32, 0, len(lines))
		for line := range lines {
			numbers = append(numbers, line)
		}
		sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })
		projected := make([]TranslatedLine, 0, len(numbers))
		for _, line := range numbers {
			projected = append(projected, TranslatedLine{Line: line, Text: lines[line]})
		}
		pages[page] = projected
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
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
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
	// ReviewPass 表示审查结论带当前 review 版本戳、对应本版草稿且 verdict=pass。
	ReviewPass bool
	// NeedsRework 表示草稿标了 needs_repair（戳有效），或本版草稿的审查结论为 needs_fix。
	NeedsRework bool
}

// GateFrom 是 chunk_gate 的纯判定部分（不读写磁盘）：读取产物与版本戳由 Job 层
// 完成，这里只把「草稿 / 审查 / 版本戳」映射为完成度。四种调用点（派发检查、
// 状态、返工目标、收尾）必须共用它，避免口径漂移。
func GateFrom(chunk *Chunk, draft *Draft, draftStamped bool, review *Review, reviewStamped bool, targetLanguage *string, exemptTerms []string) ChunkGate {
	if draft == nil {
		return ChunkGate{}
	}
	draftValid := draftStamped && chunk != nil &&
		ValidateDraftWithPolicy(chunk, draft, targetLanguage, exemptTerms) == nil
	reviewPass := review != nil && reviewStamped &&
		review.DraftVersion == draft.Version &&
		review.Verdict == ReviewVerdictPass
	needsRework := (draftStamped && draft.NeedsRepair) ||
		(review != nil && reviewStamped &&
			review.DraftVersion == draft.Version &&
			review.Verdict == ReviewVerdictNeedsFix)
	return ChunkGate{DraftValid: draftValid, ReviewPass: reviewPass, NeedsRework: needsRework}
}
