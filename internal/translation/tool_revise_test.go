// 审查分级、定点补丁与思考降档的纯行为测试。
//
// 这些断言保护的是工具入口的拒绝语义：非法补丁不得写盘、分级错误必须在对模型
// 产生副作用之前返回结构化错误码。它们不依赖 JobContext 或模型传输，因此可以
// 在任何环境下稳定复现。
package translation

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// 穷举三个片段的所有非空补丁子集，逆序提交仍只改指定位置，后继失败不能改变输入。
func TestPatchIsolation(t *testing.T) {
	for mask := 1; mask < 8; mask++ {
		d := patchedDraft()
		want := patchedDraft()
		var patches []translate.TranslatedSegment
		for i, seg := range d.Segments {
			if mask&(1<<i) != 0 {
				seg.Text += "修订"
				want.Segments[i] = seg
				patches = append(patches, seg)
			}
		}
		slices.Reverse(patches)
		got, err := applyDraftPatches(d, patches)
		want.Version++
		want.Reviewed = false
		want.NeedsRepair = false
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("补丁集 %03b 未精确应用", mask)
		}
		if _, err := applyDraftPatches(d, append(patches, patches[0])); toolErrorCode(t, err) != "duplicate_segment" {
			t.Fatal("重复补丁未拒绝")
		}
		if !reflect.DeepEqual(d, patchedDraft()) {
			t.Fatal("旧草稿被改写")
		}
	}
}

func TestSegmentArgumentShapes(t *testing.T) {
	for _, tc := range []struct{ field, key string }{{"segments", "id"}, {"patches", "segment_id"}} {
		for _, id := range []any{nil, true, 2.0, "", "a"} {
			for _, text := range []any{nil, false, 1.0, "", "合法"} {
				row := map[string]any{}
				if id != nil {
					row[tc.key] = id
				}
				if text != nil {
					row["text"] = text
				}
				args := map[string]any{tc.field: []any{row}}
				segments, err := readSegments(args, tc.field, tc.key)
				wantID, idOK := id.(string)
				wantText, textOK := text.(string)
				if !idOK || !textOK {
					if toolErrorCode(t, err) != "invalid_args" {
						t.Fatal("非字符串参数未拒绝")
					}
				} else if err != nil || len(segments) != 1 || segments[0].ID != wantID || segments[0].Text != wantText {
					t.Fatal("读取必填字段不一致")
				}
			}
		}
	}
}

// reviewIssue 构造一条测试用审查问题。
func reviewIssue(segmentID string, severity translate.Severity) translate.Issue {
	return translate.Issue{
		SegmentID: segmentID,
		Kind:      "fluency",
		Severity:  severity,
		Detail:    "problem",
	}
}

// patchedDraft 是三条片段的草稿夹具：已审查、待返工。
func patchedDraft() translate.Draft {
	return translate.Draft{
		ChunkID: "c0001",
		Version: 1,
		Segments: []translate.TranslatedSegment{
			{ID: "p001-l000-s0", Text: "第一段"},
			{ID: "p001-l001-s0", Text: "第二段"},
			{ID: "p001-l002-s0", Text: "第三段"},
		},
		Usage:       translate.TokenUsage{Input: 7, Output: 3, Total: 10},
		Reviewed:    true,
		NeedsRepair: true,
	}
}

// toolErrorCode 提取结构化工具错误的错误码；非 ToolError 返回空串。
func toolErrorCode(t *testing.T, err error) string {
	t.Helper()
	var toolErr *agent.ToolError
	if !errors.As(err, &toolErr) {
		t.Fatalf("期望结构化工具错误，实际 %T: %v", err, err)
	}
	return toolErr.Code
}

func TestMinorIssuesDoNotBlockPassButBlockingIssuesDo(t *testing.T) {
	minor := []translate.Issue{reviewIssue("p001-l000-s0", translate.SeverityMinor)}
	if err := checkReviewGrading(translate.ReviewVerdictPass, nil); err != nil {
		t.Fatalf("pass 允许无问题，实际：%v", err)
	}
	if err := checkReviewGrading(translate.ReviewVerdictPass, minor); err != nil {
		t.Fatalf("pass 允许仅有 minor 建议，实际：%v", err)
	}

	for _, severity := range []translate.Severity{translate.SeverityMajor, translate.SeverityCritical} {
		err := checkReviewGrading(translate.ReviewVerdictPass, []translate.Issue{reviewIssue("p001-l000-s0", severity)})
		if code := toolErrorCode(t, err); code != "blocking_issues" {
			t.Fatalf("%s 级别问题不得以 pass 提交，实际错误码 %q", severity, code)
		}
		var toolErr *agent.ToolError
		errors.As(err, &toolErr)
		if toolErr.Message != "存在阻塞级问题，verdict 必须为 needs_fix" {
			t.Fatalf("错误文案不符：%q", toolErr.Message)
		}
		if toolErr.Data["blocking"] != 1 || toolErr.Data["issues"] != 1 {
			t.Fatalf("错误载荷不符：%v", toolErr.Data)
		}
	}
}

func TestNeedsFixRequiresAtLeastOneBlockingIssue(t *testing.T) {
	minor := []translate.Issue{reviewIssue("p001-l000-s0", translate.SeverityMinor)}

	empty := checkReviewGrading(translate.ReviewVerdictNeedsFix, nil)
	if code := toolErrorCode(t, empty); code != "minor_only" {
		t.Fatalf("needs_fix 不得为空，实际错误码 %q", code)
	}
	onlyMinor := checkReviewGrading(translate.ReviewVerdictNeedsFix, minor)
	if code := toolErrorCode(t, onlyMinor); code != "minor_only" {
		t.Fatalf("仅有 minor 时应提交 pass，实际错误码 %q", code)
	}

	for _, severity := range []translate.Severity{translate.SeverityMajor, translate.SeverityCritical} {
		if err := checkReviewGrading(translate.ReviewVerdictNeedsFix, []translate.Issue{reviewIssue("p001-l000-s0", severity)}); err != nil {
			t.Fatalf("%s 级别问题下 needs_fix 应合法，实际：%v", severity, err)
		}
	}
}

func TestRevisePatchesReplaceOnlyNamedSegmentsAndBumpVersion(t *testing.T) {
	existing := patchedDraft()
	draft, err := applyDraftPatches(existing, []translate.TranslatedSegment{
		{ID: "p001-l001-s0", Text: "第二段（修订）"},
	})
	if err != nil {
		t.Fatalf("合法补丁应通过：%v", err)
	}
	if draft.Version != existing.Version+1 {
		t.Fatalf("版本号应递增：%d", draft.Version)
	}
	ids := make([]string, 0, len(draft.Segments))
	for _, segment := range draft.Segments {
		ids = append(ids, segment.ID)
	}
	want := []string{"p001-l000-s0", "p001-l001-s0", "p001-l002-s0"}
	if len(ids) != len(want) {
		t.Fatalf("片段数量变化：%v", ids)
	}
	for index := range want {
		if ids[index] != want[index] {
			t.Fatalf("片段顺序变化：%v", ids)
		}
	}
	if draft.Segments[0].Text != "第一段" || draft.Segments[2].Text != "第三段" {
		t.Fatalf("未点名片段不得改动：%v", draft.Segments)
	}
	if draft.Segments[1].Text != "第二段（修订）" {
		t.Fatalf("点名片段未替换：%q", draft.Segments[1].Text)
	}
	if draft.Usage != existing.Usage {
		t.Fatalf("用量不得改写：%+v", draft.Usage)
	}
	if draft.Reviewed || draft.NeedsRepair {
		t.Fatalf("新版本必须重新审查：reviewed=%v needs_repair=%v", draft.Reviewed, draft.NeedsRepair)
	}
}

func TestRevisePatchesRejectInvalidInput(t *testing.T) {
	existing := patchedDraft()
	cases := []struct {
		name    string
		patches []translate.TranslatedSegment
		code    string
	}{
		{"空补丁", nil, "invalid_args"},
		{"重复片段", []translate.TranslatedSegment{
			{ID: "p001-l000-s0", Text: "一"},
			{ID: "p001-l000-s0", Text: "二"},
		}, "duplicate_segment"},
		{"越界片段", []translate.TranslatedSegment{{ID: "p999-l000-s0", Text: "越界"}}, "unknown_segment"},
		{"空白译文", []translate.TranslatedSegment{{ID: "p001-l000-s0", Text: "   "}}, "empty_translation"},
		{"空片段 ID", []translate.TranslatedSegment{{ID: "  ", Text: "x"}}, "invalid_args"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := applyDraftPatches(existing, testCase.patches)
			if code := toolErrorCode(t, err); code != testCase.code {
				t.Fatalf("期望错误码 %q，实际 %q", testCase.code, code)
			}
		})
	}
}

func TestReviewThinkingDowngradeMatchesProtocolShapes(t *testing.T) {
	// Chat：顶层字段。
	params := map[string]any{"reasoning_effort": "medium"}
	applyReviewThinking(params, "chat_completions", nil)
	if params["reasoning_effort"] != "low" {
		t.Fatalf("chat reasoning_effort 应降为 low：%v", params)
	}
	if _, exists := params["reasoning"]; exists {
		t.Fatalf("chat 不应出现 reasoning：%v", params)
	}

	// Responses：嵌套 reasoning.effort；顶层无效字段不得出现。
	params = map[string]any{"reasoning": map[string]any{"effort": "medium", "summary": "auto"}}
	applyReviewThinking(params, "responses", nil)
	reasoning, _ := params["reasoning"].(map[string]any)
	if reasoning["effort"] != "low" || reasoning["summary"] != "auto" {
		t.Fatalf("responses 只改 effort：%v", reasoning)
	}
	if _, exists := params["reasoning_effort"]; exists {
		t.Fatalf("responses 不应写顶层 reasoning_effort：%v", params)
	}

	// Anthropic：thinking.budget_tokens 重算为 low 档（2048）。
	params = map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": uint64(4_096)}}
	cap := uint64(262_144)
	applyReviewThinking(params, "anthropic", &cap)
	thinking, _ := params["thinking"].(map[string]any)
	if thinking["budget_tokens"] != uint64(2_048) {
		t.Fatalf("anthropic 预算应为 2048：%v", thinking)
	}
	if thinking["type"] != "enabled" {
		t.Fatalf("anthropic 其余字段应保留：%v", thinking)
	}

	// 输出上限过小时预算收到 max-1024，且不低于 1024。
	params = map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": uint64(4_096)}}
	smallCap := uint64(2_048)
	applyReviewThinking(params, "anthropic", &smallCap)
	thinking, _ = params["thinking"].(map[string]any)
	if thinking["budget_tokens"] != uint64(1_024) {
		t.Fatalf("小上限下预算应为 1024：%v", thinking)
	}

	// 用户显式关闭思考（无对应字段）时不强行开启。
	params = map[string]any{"temperature": 1}
	applyReviewThinking(params, "anthropic", &cap)
	if _, exists := params["thinking"]; exists {
		t.Fatalf("不得凭空开启 thinking：%v", params)
	}
	if _, exists := params["reasoning_effort"]; exists {
		t.Fatalf("不得凭空开启 reasoning_effort：%v", params)
	}
}

func TestMergeReportOKRequiresEveryCheck(t *testing.T) {
	ok := translate.MergeReport{CoverageOK: true, OrderOK: true}
	if !MergeReportOK(ok) {
		t.Fatal("全部通过的报告应判定为 ok")
	}
	cases := []translate.MergeReport{
		{CoverageOK: false, OrderOK: true},
		{CoverageOK: true, OrderOK: false},
		{CoverageOK: true, OrderOK: true, DuplicateIDs: []string{"p1"}},
		{CoverageOK: true, OrderOK: true, MissingIDs: []string{"p1"}},
		{CoverageOK: true, OrderOK: true, MarkupIssues: []translate.Issue{reviewIssue("p1", translate.SeverityMajor)}},
	}
	for index, report := range cases {
		if MergeReportOK(report) {
			t.Fatalf("第 %d 个不完整报告不得判定为 ok：%+v", index, report)
		}
	}
}
