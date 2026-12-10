// 查询视图与路径辅助（对应 Rust `translation/service.rs` 的只读视图部分）。
//
// 这里的函数都不产生副作用、不推进 Job 状态：浮层预览 / 约束视图 / 问题汇总
// 与任务列表只读磁盘产物，运行中的 Job 照常推进。

package translation

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// MergeReportOK 报告合并报告是否通过（覆盖、顺序、重复、缺失与标记问题全过）。
func MergeReportOK(report translate.MergeReport) bool {
	return report.CoverageOK &&
		report.OrderOK &&
		len(report.DuplicateIDs) == 0 &&
		len(report.MissingIDs) == 0 &&
		len(report.MarkupIssues) == 0
}

// PreviewFromIO 构造单块原文 / 译文对照（只读）。块 ID 非法或块缺失返回错误。
func PreviewFromIO(io translate.ArtifactIO, chunkID string) (ChunkPreview, error) {
	if err := translate.ValidateChunkID(chunkID); err != nil {
		return ChunkPreview{}, err
	}
	artifacts := translate.NewJobArtifacts(io)
	chunk, found, err := artifacts.ReadChunk(chunkID)
	if err != nil {
		return ChunkPreview{}, err
	}
	if !found {
		return ChunkPreview{}, &missingChunkError{chunkID: chunkID}
	}
	draft, hasDraft, err := artifacts.ReadDraft(chunkID)
	if err != nil {
		return ChunkPreview{}, err
	}
	review, hasReview, err := artifacts.ReadReview(chunkID)
	if err != nil {
		return ChunkPreview{}, err
	}
	translated := make([]PreviewTranslation, 0)
	if hasDraft {
		translated = make([]PreviewTranslation, 0, len(draft.Segments))
		for _, segment := range draft.Segments {
			translated = append(translated, PreviewTranslation{ID: segment.ID, Text: segment.Text})
		}
	}
	segments := make([]PreviewSegment, 0, len(chunk.Segments))
	for _, segment := range chunk.Segments {
		page, line, _, ok := translate.ParseSegmentID(segment.ID)
		if !ok {
			page, line = 0, 0
		}
		segments = append(segments, PreviewSegment{
			ID:   segment.ID,
			Page: page,
			Line: line,
			Text: segment.Text,
			Kind: string(segment.Kind),
		})
	}
	preview := ChunkPreview{
		ChunkID:      chunk.ID,
		Order:        chunk.Order,
		Segments:     segments,
		Translated:   translated,
		ContextPrev:  chunk.PrevContext,
		ContextNext:  chunk.NextContext,
		DraftVersion: 0,
		Reviewed:     false,
		NeedsRepair:  false,
		Review:       nil,
	}
	if hasDraft {
		preview.DraftVersion = draft.Version
		preview.Reviewed = draft.Reviewed
		preview.NeedsRepair = draft.NeedsRepair
	}
	if hasReview {
		preview.Review = &PreviewReview{
			Verdict: review.Verdict,
			Notes:   review.Notes,
			Issues:  review.Issues,
		}
		if preview.Review.Issues == nil {
			preview.Review.Issues = []contract.Issue{}
		}
	}
	return preview, nil
}

// missingChunkError 是「分块不存在」的可识别错误（文案与 Rust 逐字一致）。
type missingChunkError struct {
	chunkID string
}

// Error 实现 error。
func (e *missingChunkError) Error() string { return "分块不存在：" + e.chunkID }

// ConstraintsViewOf 读取约束浮层视图：只读 `preparation/constraints.json`；
// 不存在返回 found=false。冲突按「术语 + 类型」分组，候选值去重且保持首次出现
// 顺序（既有锁定译名的来源块为空串）。
func ConstraintsViewOf(io translate.ArtifactIO, awaitingConfirmation bool) (ConstraintsView, bool, error) {
	artifacts := translate.NewJobArtifacts(io)
	constraints, found, err := artifacts.ReadConstraints()
	if err != nil || !found {
		return ConstraintsView{}, false, err
	}
	termTypes := make(map[string]string, len(constraints.Terms))
	for _, term := range constraints.Terms {
		termTypes[term.SourceTerm] = term.TermType
	}
	conflicts := make([]ConflictGroupView, 0)
	indexByKey := make(map[string]int, len(constraints.Conflicts))
	for _, conflict := range constraints.Conflicts {
		termType := strings.TrimSpace(termTypes[conflict.SourceTerm])
		if termType == "" {
			termType = "other"
		}
		key := conflict.SourceTerm + "\x00" + termType
		index, ok := indexByKey[key]
		if !ok {
			conflicts = append(conflicts, ConflictGroupView{
				SourceTerm: conflict.SourceTerm,
				TermType:   termType,
				Values:     []ConflictValueView{},
			})
			index = len(conflicts) - 1
			indexByKey[key] = index
		}
		group := &conflicts[index]
		for _, value := range [...]ConflictValueView{
			{Value: conflict.ExistingTranslation, ChunkID: ""},
			{Value: conflict.CandidateTranslation, ChunkID: conflict.ChunkID},
		} {
			duplicate := false
			for _, existing := range group.Values {
				if existing == value {
					duplicate = true
					break
				}
			}
			if !duplicate {
				group.Values = append(group.Values, value)
			}
		}
	}
	terms := constraints.Terms
	if terms == nil {
		terms = []contract.AgentTerm{}
	}
	unresolved := constraints.Unresolved
	if unresolved == nil {
		unresolved = []string{}
	}
	return ConstraintsView{
		Version:              constraints.Version,
		Terms:                terms,
		Style:                constraints.Style,
		Conflicts:            conflicts,
		Unresolved:           unresolved,
		Frozen:               constraints.Frozen,
		AwaitingConfirmation: awaitingConfirmation,
	}, true, nil
}

// IssuesViewOf 汇总全部单块审查问题：按严重度 + 块顺序 + 片段 + 类型稳定排序。
//
// planIDs 为空时退化为已落盘块（`ListChunks`）。`reviewed` 只统计结论为 pass
// 的块；pass 携带的 minor 建议只展示，不计入未解决。
func IssuesViewOf(io translate.ArtifactIO, planIDs []string) (IssuesView, error) {
	artifacts := translate.NewJobArtifacts(io)
	ids := planIDs
	if len(ids) == 0 {
		listed, err := artifacts.ListChunks()
		if err != nil {
			return IssuesView{}, err
		}
		ids = listed
	}
	issues := make([]IssueView, 0)
	affected := make(map[string]struct{})
	unresolved := make(map[string]struct{})
	var reviewed uint32
	for _, chunkID := range ids {
		review, found, err := artifacts.ReadReview(chunkID)
		if err != nil {
			return IssuesView{}, err
		}
		if !found {
			continue
		}
		if review.Verdict == translate.ReviewVerdictPass {
			reviewed = saturatingInc(reviewed)
		}
		if review.Verdict == translate.ReviewVerdictNeedsFix || anyBlocking(review.Issues) {
			unresolved[chunkID] = struct{}{}
		}
		for _, issue := range review.Issues {
			affected[chunkID] = struct{}{}
			issues = append(issues, IssueView{
				ChunkID:   chunkID,
				SegmentID: issue.SegmentID,
				Kind:      issue.Kind,
				Severity:  issue.Severity,
				// 只保留问题定位说明；限长且压平控制字符，不含原文 / 译文。
				Detail: agent.SafeText(issue.Detail, 300),
			})
		}
	}
	sort.SliceStable(issues, func(i, j int) bool {
		left, right := issues[i], issues[j]
		if left.Severity != right.Severity {
			return severityRank(left.Severity) < severityRank(right.Severity)
		}
		leftRank, rightRank := ChunkRank(left.ChunkID), ChunkRank(right.ChunkID)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		if left.SegmentID != right.SegmentID {
			return left.SegmentID < right.SegmentID
		}
		return left.Kind < right.Kind
	})
	affectedChunks := sortedByChunkRank(affected)
	unresolvedChunks := sortedByChunkRank(unresolved)
	return IssuesView{
		Issues:           issues,
		AffectedChunks:   affectedChunks,
		UnresolvedChunks: unresolvedChunks,
		Reviewed:         reviewed,
		Total:            saturatingUint32Len(ids),
	}, nil
}

// severityRank 把严重度映射为排序键：critical < major < minor（与 serde 派生
// 的判等顺序一致；未知值排最后）。
func severityRank(severity translate.Severity) int {
	switch severity {
	case translate.SeverityCritical:
		return 0
	case translate.SeverityMajor:
		return 1
	case translate.SeverityMinor:
		return 2
	default:
		return 3
	}
}

// anyBlocking 报告是否含阻断问题（critical / major）。
func anyBlocking(issues []contract.Issue) bool {
	for _, issue := range issues {
		if translate.IsBlocking(issue) {
			return true
		}
	}
	return false
}

// sortedByChunkRank 把块 ID 集合按计划顺序（`c0001` 的数值序）排列。
func sortedByChunkRank(set map[string]struct{}) []string {
	chunks := make([]string, 0, len(set))
	for chunkID := range set {
		chunks = append(chunks, chunkID)
	}
	sort.SliceStable(chunks, func(i, j int) bool {
		return ChunkRank(chunks[i]) < ChunkRank(chunks[j])
	})
	return chunks
}

// saturatingInc 返回 value+1，溢出时饱和到 u32 最大值。
func saturatingInc(value uint32) uint32 {
	if value == ^uint32(0) {
		return value
	}
	return value + 1
}

// saturatingUint32Len 把切片长度安全转成 u32。
func saturatingUint32Len(values []string) uint32 {
	if uint64(len(values)) > uint64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(len(values))
}

// PlanIDsFromStore 读取计划内块 ID；计划缺失 / 损坏返回空（调用方退化为已落盘块）。
func PlanIDsFromStore(store *agent.JobStore) []string {
	if store == nil {
		return nil
	}
	plan, ok := readPlanAt(store)
	if !ok {
		return nil
	}
	return planEntryIDs(plan)
}

// ChunkRank 返回块的排序键：`c0001` → 1；非法 ID 排到最后。
func ChunkRank(chunkID string) uint32 {
	digits, ok := strings.CutPrefix(chunkID, "c")
	if !ok {
		return ^uint32(0)
	}
	parsed, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return ^uint32(0)
	}
	return uint32(parsed)
}

// ReadManifestAt 从任务目录读取 manifest（不要求世代匹配；索引与恢复共用）。
// 缺失、损坏或 schema 不符返回 ok=false。
func ReadManifestAt(jobDir string) (*agent.Manifest, bool) {
	if jobDir == "" {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(jobDir, "manifest.json"))
	if err != nil || len(data) == 0 {
		return nil, false
	}
	var probe struct {
		Schema uint32 `json:"schema"`
	}
	if err := json.Unmarshal(data, &probe); err != nil || probe.Schema != agent.ManifestSchema {
		return nil, false
	}
	var manifest agent.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, false
	}
	return &manifest, true
}

// V2JobDir 返回 v2 任务目录：`data/translations/v2/<novel_id>/<job_id>`。
func V2JobDir(dataDir string, novelID int64, jobID string) string {
	return filepath.Join(dataDir, "translations", "v2", strconv.FormatInt(novelID, 10), jobID)
}

// PlanChunkIDsAt 从任务目录读取分块计划的块 ID。细分后 ID 不再连续，只能以计划
// 为准；计划缺失或损坏返回空。
func PlanChunkIDsAt(jobDir string) []string {
	if jobDir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(jobDir, "preparation", "chunk-plan.json"))
	if err != nil || len(data) == 0 {
		return nil
	}
	var plan ChunkPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil
	}
	return planEntryIDs(plan)
}

// SnapshotFromManifest 由 manifest 构造任务快照（磁盘扫描 / 重启后使用）。
//
// seq 与 current 由内存句柄补齐；这里只输出可持久化的部分，消息取状态字符串，
// 错误码取 manifest 的安全错误码。
func SnapshotFromManifest(manifest *agent.Manifest, chunkIDs []string) TranslationJobSnapshot {
	if manifest == nil {
		return TranslationJobSnapshot{
			Counts:        agent.JobCounts{}.ToContract(),
			ChunkIDs:      []string{},
			RefusedChunks: []string{},
			SkippedChunks: []string{},
		}
	}
	if chunkIDs == nil {
		chunkIDs = []string{}
	}
	refused := make([]string, 0, len(manifest.RefusedChunks))
	for chunkID := range manifest.RefusedChunks {
		refused = append(refused, chunkID)
	}
	sort.Strings(refused)
	skipped := make([]string, 0, len(manifest.SkippedChunks))
	skipped = append(skipped, manifest.SkippedChunks...)
	limit := manifest.Attempts.Limit
	used := manifest.Attempts.ModelCalls
	remaining := uint32(0)
	if limit > used {
		remaining = limit - used
	}
	var errorCode *string
	if manifest.LastError != nil {
		code := manifest.LastError.Code
		errorCode = &code
	}
	return TranslationJobSnapshot{
		JobID:   manifest.JobID,
		NovelID: manifest.NovelID,
		State:   manifest.State.ToContract(),
		Phase:   manifest.Phase.ToContract(),
		Counts:  manifest.Counts.ToContract(),
		Current: nil,
		Usage:   manifest.Usage.ToContract(),
		ElapsedMS: elapsedMillis(
			manifest.CreatedAt,
		),
		Preview:           contract.Preview{},
		Message:           manifest.State.String(),
		ErrorCode:         errorCode,
		Seq:               0,
		ConstraintVersion: manifest.ConstraintVersion,
		Budget: contract.BudgetSnapshot{
			Used:        used,
			Limit:       limit,
			Remaining:   remaining,
			ManualExtra: manifest.Attempts.ManualExtra,
		},
		AlreadyTargetLanguage: false,
		TargetLanguage:        manifest.TargetLanguage,
		ChunkIDs:              chunkIDs,
		RefusedChunks:         refused,
		SkippedChunks:         skipped,
	}
}

// elapsedMillis 返回自 RFC 3339 创建时刻起的毫秒数；解析失败或未来时间返回 0。
func elapsedMillis(createdAt string) uint64 {
	created, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		created, err = time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return 0
		}
	}
	elapsed := time.Since(created).Milliseconds()
	if elapsed < 0 {
		return 0
	}
	return uint64(elapsed)
}

// JobStoreFor 打开 manifest 对应的 Job 存储（只读诊断 / 导出用）。
func JobStoreFor(appPaths paths.Paths, manifest *agent.Manifest) (*StoreIo, bool) {
	if manifest == nil {
		return nil, false
	}
	scope := agent.JobScope{
		NovelID:    manifest.NovelID,
		JobID:      manifest.JobID,
		Generation: manifest.Generation,
	}
	store, err := agent.OpenJobStore(appPaths, scope)
	if err != nil {
		return nil, false
	}
	return NewStoreIo(store), true
}

// ReadJobInput 读取 Job 内保存的原文（`prepare_source` 与阶段重置共用）。
//
// 只在 title / tags / description 缺失或形状不符时按 Rust 的 `?` 语义整体失败
// （content 缺失视为失败），保证切块输入不是空壳。
func ReadJobInput(store *agent.JobStore, novelID int64) (*contract.NovelInput, bool) {
	if store == nil {
		return nil, false
	}
	data, err := store.Read("source/input.json")
	if err != nil || len(data) == 0 {
		return nil, false
	}
	var value map[string]jsontext.Value
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, false
	}
	title, ok := jsonString(value["title"])
	if !ok {
		return nil, false
	}
	content, ok := jsonString(value["content"])
	if !ok {
		return nil, false
	}
	tags := make([]string, 0)
	if raw, present := value["tags"]; present {
		var list []jsontext.Value
		if err := json.Unmarshal(raw, &list); err == nil {
			for _, item := range list {
				if tag, ok := jsonString(item); ok {
					tags = append(tags, tag)
				}
			}
		}
	}
	description := ""
	if raw, present := value["description"]; present {
		if text, ok := jsonString(raw); ok {
			description = text
		}
	}
	return &contract.NovelInput{
		NovelID:     novelID,
		Title:       title,
		Tags:        tags,
		Description: description,
		Content:     content,
	}, true
}

// ReadJobInputContent 只取 Job 内保存的原文正文（切块输入）。
func ReadJobInputContent(store *agent.JobStore) (content string, found bool, err error) {
	input, ok := ReadJobInput(store, 0)
	if !ok {
		return "", false, nil
	}
	return input.Content, true, nil
}

// jsonString 把原始 JSON 解为字符串；非字符串返回 ok=false。
func jsonString(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// truncateRunes 按 Unicode 标量截断到 limit 个字符（不破坏 UTF-8）。
func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit])
}
