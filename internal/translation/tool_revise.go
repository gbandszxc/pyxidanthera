// 定点修订工具：把 patches 应用在既有草稿上，只替换点名的片段。
package translation

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// applyDraftPatches 把补丁应用到既有草稿：只替换点名的片段，未点名片段原样保留。
//
// 不新增、删除或重排片段；版本号 +1，并清除上一版审查留下的 reviewed /
// needs_repair 标记（新版本必须重新审查）。
func applyDraftPatches(existing translate.Draft, patches []translate.TranslatedSegment) (translate.Draft, error) {
	if len(patches) == 0 {
		return translate.Draft{}, toolError("invalid_args", "patches 不能为空")
	}
	// 下标 -1 表示本次已经修订。只改副本，后续补丁校验失败也不会污染旧版。
	index := make(map[string]int, len(existing.Segments))
	for i, s := range existing.Segments {
		index[s.ID] = i
	}
	existing.Segments = slices.Clone(existing.Segments)
	for _, patch := range patches {
		id := strings.TrimSpace(patch.ID)
		if id == "" {
			return translate.Draft{}, toolError("invalid_args", "patches 的 segment_id 不能为空")
		}
		i, ok := index[id]
		if !ok {
			return translate.Draft{}, toolErrorWith("unknown_segment", "patch 引用了本块草稿之外的片段", map[string]any{"segment_id": id})
		}
		if i < 0 {
			return translate.Draft{}, toolErrorWith("duplicate_segment", "patches 中存在重复 segment_id", map[string]any{"segment_id": id})
		}
		if strings.TrimSpace(patch.Text) == "" {
			return translate.Draft{}, toolErrorWith("empty_translation", "patch text 不能为空", map[string]any{"segment_id": id})
		}
		existing.Segments[i].Text = patch.Text
		index[id] = -1
	}
	version, err := nextArtifactVersion(existing.Version)
	if err != nil {
		return translate.Draft{}, storageError(err)
	}
	existing.Version = version
	existing.Reviewed = false
	existing.NeedsRepair = false
	return existing, nil
}

// checkReviewGrading 校验审查分级：minor 不阻塞，major / critical 才阻塞块级通过。
//
//   - pass：允许空 issues 或全部为 minor；出现阻塞级问题即拒绝，避免把严重度
//     信息藏进 pass。
//   - needs_fix：必须至少一条阻塞级问题；只有 minor 建议时提示改交 pass，
//     否则轻微的润色项会让块永远无法通过、反复整块重译。
func checkReviewGrading(verdict translate.ReviewVerdict, issues []translate.Issue) error {
	blocking := 0
	for _, issue := range issues {
		if translate.IsBlocking(issue) {
			blocking++
		}
	}
	switch verdict {
	case translate.ReviewVerdictPass:
		if blocking > 0 {
			return toolErrorWith("blocking_issues", "存在阻塞级问题，verdict 必须为 needs_fix",
				map[string]any{"blocking": blocking, "issues": len(issues)})
		}
	case translate.ReviewVerdictNeedsFix:
		if len(issues) == 0 {
			return toolError("minor_only",
				"verdict=needs_fix 时必须至少一条 major/critical 问题；仅有非阻塞建议时应提交 pass")
		}
		if blocking == 0 {
			return toolErrorWith("minor_only", "仅有非阻塞建议时应提交 pass",
				map[string]any{"blocking": 0, "issues": len(issues)})
		}
	}
	return nil
}

// issueSummary 把校验问题压成工具错误载荷里的安全摘要（最多 12 条）。
func issueSummary(issues []translate.Issue) []map[string]any {
	limit := min(len(issues), 12)
	summary := make([]map[string]any, 0, limit)
	for _, issue := range issues[:limit] {
		summary = append(summary, map[string]any{
			"segment_id": issue.SegmentID,
			"kind":       issue.Kind,
			"severity":   severityStr(issue.Severity),
			"detail":     issue.Detail,
		})
	}
	return summary
}

// draftInvalidError 组装「译文未通过结构校验」的 `draft_invalid` 错误。
func draftInvalidError(message string, issues []translate.Issue) error {
	return toolErrorWith("draft_invalid", message, map[string]any{
		"issues":      issueSummary(issues),
		"issue_count": len(issues),
	})
}

// chunkIDError 组装「分块不存在」的 `unknown_chunk` 错误。
func chunkIDError(chunkID string) error {
	return toolErrorWith("unknown_chunk", "分块不存在", map[string]any{"chunk_id": chunkID})
}

// storageError 把产物读写错误归一为 `storage` 工具错误（不回显正文）。
func storageError(err error) error {
	if err == nil {
		return nil
	}
	return toolError("storage", fmt.Sprintf("%v", err))
}
