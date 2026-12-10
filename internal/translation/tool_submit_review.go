// 审查提交与审查汇总：审查子 Agent 的 `submit_review` 与协调者的 `read_review_summary`。
package translation

import (
	"context"
	"strings"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// reviewIssueArg 是 `submit_review` 的单条问题参数。
//
// 四个字段在 Rust serde 里都是必填：缺失按结构错误拒绝，避免空 kind / detail
// 走到分级判定后给出误导性的错误码。
type reviewIssueArg struct {
	SegmentID *string `json:"segment_id"`
	Kind      *string `json:"kind"`
	Severity  *string `json:"severity"`
	Detail    *string `json:"detail"`
}

// submitReviewTool 构造审查子 Agent 的 `submit_review`。
//
// `chunk_id` 锁定为本次派发的块；分级校验（pass 不得带阻塞级问题、needs_fix
// 必须至少一条阻塞级问题）在写入之前完成。
func submitReviewTool(ctx *JobContext, chunkID string) agent.Tool {
	bound := chunkID
	return agent.Tool{
		Name: "submit_review",
		Description: "提交本块审查结论；verdict=pass 时 issues 可为空或仅含 minor，" +
			"存在 major/critical 时必须 needs_fix。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_id": map[string]any{"type": "string"},
				"verdict":  map[string]any{"type": "string", "enum": []string{"pass", "needs_fix"}},
				"issues":   map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"notes":    map[string]any{"type": "string"},
			},
			"required": []string{"chunk_id", "verdict", "issues", "notes"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			requested, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			if requested != bound {
				return "", toolErrorWith("out_of_scope", "只能提交本次派发的分块",
					map[string]any{"expected": bound, "actual": requested})
			}
			chunk, found, err := readChunk(ctx, requested)
			if err != nil {
				return "", toolError("invalid_chunk", err.Error())
			}
			if !found {
				return "", chunkIDError(requested)
			}
			draft, hasDraft, err := readDraft(ctx, requested)
			if err != nil {
				return "", storageError(err)
			}
			if !hasDraft {
				return "", toolError("draft_missing", "本块还没有译文草稿")
			}
			verdict, err := reviewVerdictArg(args)
			if err != nil {
				return "", err
			}
			rawIssues, ok := args["issues"]
			if !ok {
				rawIssues = []any{}
			}
			parsed, err := decodeJSONValue[[]reviewIssueArg](rawIssues)
			if err != nil {
				return "", toolError("invalid_args", "issues 结构无效："+err.Error())
			}
			known := make(map[string]struct{}, len(chunk.Segments))
			for _, segment := range chunk.Segments {
				known[segment.ID] = struct{}{}
			}
			issues := make([]translate.Issue, 0, len(parsed))
			for _, issue := range parsed {
				if issue.SegmentID == nil {
					return "", toolError("invalid_args", "issues 结构无效：missing field `segment_id`")
				}
				if issue.Kind == nil {
					return "", toolError("invalid_args", "issues 结构无效：missing field `kind`")
				}
				if issue.Severity == nil {
					return "", toolError("invalid_args", "issues 结构无效：missing field `severity`")
				}
				if issue.Detail == nil {
					return "", toolError("invalid_args", "issues 结构无效：missing field `detail`")
				}
				if _, exists := known[*issue.SegmentID]; !exists {
					return "", toolErrorWith("unknown_segment", "问题引用了本块之外的片段",
						map[string]any{"segment_id": *issue.SegmentID})
				}
				severity, err := reviewSeverityArg(*issue.Severity)
				if err != nil {
					return "", err
				}
				if strings.TrimSpace(*issue.Detail) == "" {
					return "", toolError("invalid_args", "问题 detail 不能为空")
				}
				if strings.TrimSpace(*issue.Kind) == "" {
					return "", toolError("invalid_args", "问题 kind 不能为空")
				}
				issues = append(issues, translate.Issue{
					SegmentID: *issue.SegmentID,
					Kind:      truncateRunes(*issue.Kind, 64),
					Severity:  severity,
					Detail:    truncateRunes(*issue.Detail, 1_000),
				})
			}
			if err := checkReviewGrading(verdict, issues); err != nil {
				return "", err
			}
			notes, _ := args["notes"].(string)
			review := translate.Review{
				ChunkID:      requested,
				DraftVersion: draft.Version,
				Verdict:      verdict,
				Issues:       issues,
				Notes:        truncateRunes(notes, 2_000),
			}
			if err := writeReview(ctx, &review); err != nil {
				return "", storageError(err)
			}
			versions := phaseVersions(ctx)
			stamp(ctx, "review", requested, versions.Review)
			// 草稿的 reviewed / needs_repair 标记随审查结论同步（同版本覆盖写）。
			if current, found, err := readDraft(ctx, requested); err == nil && found && current.Version == review.DraftVersion {
				current.Reviewed = review.Verdict == translate.ReviewVerdictPass
				current.NeedsRepair = review.Verdict == translate.ReviewVerdictNeedsFix
				_ = writeDraft(ctx, &current)
			}
			_ = ctx.touchCheckpoint(agent.PhaseReview)
			_ = ctx.refreshCounts()
			return toolResult(map[string]any{
				"chunk_id": requested,
				"verdict":  verdictStr(review.Verdict),
				"issues":   len(review.Issues),
			})
		},
	}
}

// reviewVerdictArg 解析审查结论参数。
func reviewVerdictArg(args map[string]any) (translate.ReviewVerdict, error) {
	raw, _ := args["verdict"].(string)
	switch raw {
	case "pass":
		return translate.ReviewVerdictPass, nil
	case "needs_fix":
		return translate.ReviewVerdictNeedsFix, nil
	default:
		return "", toolError("invalid_args", "verdict 无效："+quoteOptional(raw))
	}
}

// reviewSeverityArg 解析严重度参数。
func reviewSeverityArg(raw string) (translate.Severity, error) {
	switch strings.ToLower(raw) {
	case "critical":
		return translate.SeverityCritical, nil
	case "major":
		return translate.SeverityMajor, nil
	case "minor":
		return translate.SeverityMinor, nil
	default:
		return "", toolError("invalid_args", "severity 无效："+raw)
	}
}

// quoteOptional 复刻 Rust `{:?}` 对 Option<&str> 的输出形状（None / Some("x")）。
func quoteOptional(raw string) string {
	return `Some("` + raw + `")`
}

// readReviewSummaryTool 构造 `read_review_summary`：读取审查汇总。
//
// 未解决口径与 `chunkGate` 一致：needs_fix 或存在 blocking（critical / major）
// 才算未解决；pass 携带的 minor 只展示，不计入未解决。
func readReviewSummaryTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "read_review_summary",
		Description: "读取审查汇总：问题总数、严重度分布、受影响块与未解决项。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required": []string{},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			ids, err := reviewSummaryIDs(ctx, args)
			if err != nil {
				return "", err
			}
			var critical, major, minor uint32
			var verdictPass, verdictNeedsFix uint32
			affected := make([]string, 0)
			unresolved := make([]string, 0)
			perChunk := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				review, found, err := readReview(ctx, id)
				if err != nil {
					return "", storageError(err)
				}
				if !found {
					perChunk = append(perChunk, map[string]any{"chunk_id": id, "status": "missing"})
					continue
				}
				blocking := false
				issuePayload := make([]map[string]any, 0, len(review.Issues))
				for _, issue := range review.Issues {
					switch issue.Severity {
					case translate.SeverityCritical:
						critical++
					case translate.SeverityMajor:
						major++
					case translate.SeverityMinor:
						minor++
					}
					if translate.IsBlocking(issue) {
						blocking = true
					}
					issuePayload = append(issuePayload, map[string]any{
						"segment_id": issue.SegmentID,
						"kind":       issue.Kind,
						"severity":   severityStr(issue.Severity),
					})
				}
				if review.Verdict == translate.ReviewVerdictPass {
					verdictPass++
				} else {
					verdictNeedsFix++
					affected = append(affected, id)
				}
				if review.Verdict == translate.ReviewVerdictNeedsFix || blocking {
					unresolved = append(unresolved, id)
				}
				perChunk = append(perChunk, map[string]any{
					"chunk_id": id,
					"verdict":  verdictStr(review.Verdict),
					"issues":   issuePayload,
					"notes":    agent.SafeText(review.Notes, 200),
				})
			}
			logToolInfo(ctx, roleCoordinator, agent.PhaseReview, "", "review_summary", map[string]string{
				"verdict_pass":      formatUint32(verdictPass),
				"verdict_needs_fix": formatUint32(verdictNeedsFix),
				"critical":          formatUint32(critical),
				"major":             formatUint32(major),
				"minor":             formatUint32(minor),
				"unresolved":        strings.Join(unresolved, ","),
			})
			return toolResult(map[string]any{
				"total":              critical + major + minor,
				"critical":           critical,
				"major":              major,
				"minor":              minor,
				"affected_chunk_ids": affected,
				"chunks":             perChunk,
			})
		},
	}
}

// reviewSummaryIDs 解析目标块：显式列表去重；缺省时取当前计划的全部块。
func reviewSummaryIDs(ctx *JobContext, args map[string]any) ([]string, error) {
	if raw, ok := args["chunk_ids"].([]any); ok && len(raw) > 0 {
		values := make([]string, 0, len(raw))
		for _, item := range raw {
			text, ok := item.(string)
			if !ok {
				continue
			}
			values = append(values, text)
		}
		return dedupStrings(values), nil
	}
	ids, err := planIDs(ctx)
	if err != nil {
		return nil, toolError("not_prepared", err.Error())
	}
	return ids, nil
}
