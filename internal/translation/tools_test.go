package translation

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// TestCoordinatorContractNamesEveryDocumentedTool 迁移自 Rust
// `coordinator_contract_names_every_documented_tool`：工具契约是系统提示的一部分，
// 漏掉工具名会让模型不知道能调用什么。同时校验角色不越权。
func TestCoordinatorContractNamesEveryDocumentedTool(t *testing.T) {
	for _, name := range []string{
		"load_resource", "prepare_source", "read_chunk_summary", "read_chunk",
		"submit_scan", "freeze_constraints", "dispatch_translation", "dispatch_review",
		"revise_draft", "read_review_summary", "merge_drafts", "record_global_review",
		"publish", "reset_phase", "job_status",
	} {
		if !strings.Contains(CoordinatorToolContract, name) {
			t.Errorf("协调者契约缺少 %s", name)
		}
	}
	for _, name := range []string{"load_resource", "read_chunk", "submit_translation"} {
		if !strings.Contains(TranslatorToolContract, name) {
			t.Errorf("翻译契约缺少 %s", name)
		}
	}
	for _, name := range []string{"load_resource", "read_chunk", "read_translation", "submit_review"} {
		if !strings.Contains(ReviewerToolContract, name) {
			t.Errorf("审查契约缺少 %s", name)
		}
	}
	for _, name := range []string{"load_resource", "read_chunk", "submit_scan"} {
		if !strings.Contains(ScannerToolContract, name) {
			t.Errorf("扫描契约缺少 %s", name)
		}
	}
	// 角色不得越权：翻译 / 审查契约里不出现协调者写入工具。
	if strings.Contains(TranslatorToolContract, "dispatch_translation") {
		t.Error("翻译契约不得出现派发工具")
	}
	if strings.Contains(ReviewerToolContract, "submit_translation") {
		t.Error("审查契约不得出现提交译文工具")
	}
	if strings.Contains(ReviewerToolContract, "publish") {
		t.Error("审查契约不得出现发布工具")
	}
}

// 错误作用域必须在读取产物之前被拒绝，空上下文也应能返回参数错误。
func TestBoundSubmissionScopes(t *testing.T) {
	for _, id := range []string{"c0001", "c0099", "c10000"} {
		for _, tool := range []agent.Tool{submitScanToolLocked(nil, id), submitTranslationTool(nil, id), submitReviewTool(nil, id)} {
			for _, other := range []string{"c0002", " " + id, id + " ", "C0001", "x", ""} {
				_, err := toolRun(t, tool, map[string]any{"chunk_id": other})
				want := "out_of_scope"
				if other == "" {
					want = "invalid_args"
				}
				if code := toolErrorCode(t, err); code != want {
					t.Errorf("%s 请求 %q，实际 %s", tool.Name, other, code)
				}
			}
		}
	}
}

// TestToolErrorPayloadsAreStructuredAndSideEffectFree 迁移自 Rust
// `tool_error_payloads_are_structured_and_side_effect_free`。
func TestToolErrorPayloadsAreStructuredAndSideEffectFree(t *testing.T) {
	err := toolError("unknown_chunk", "分块不存在")
	var payload map[string]any
	if e := json.Unmarshal([]byte(err.Payload()), &payload); e != nil {
		t.Fatalf("结构化错误应是 JSON: %v", e)
	}
	inner, _ := payload["error"].(map[string]any)
	if inner["code"] != "unknown_chunk" || inner["message"] != "分块不存在" {
		t.Fatalf("错误载荷不符: %v", payload)
	}

	withExtra := toolErrorWith("unknown_chunk", "分块不在当前计划中", map[string]any{
		"unknown": []string{"c9999"},
	})
	if e := json.Unmarshal([]byte(withExtra.Payload()), &payload); e != nil {
		t.Fatalf("结构化错误应是 JSON: %v", e)
	}
	unknown, _ := payload["unknown"].([]any)
	if len(unknown) != 1 || unknown[0] != "c9999" {
		t.Fatalf("附加字段未合并到顶层: %v", payload)
	}
	if _, ok := payload["error"].(map[string]any); !ok {
		t.Fatalf("附加字段不得覆盖 error: %v", payload)
	}
}

// TestToolResultTruncatesOverLimitWithSummary 迁移自 Rust
// `tool_result_truncates_over_limit_with_a_summary`。
func TestToolResultTruncatesOverLimitWithSummary(t *testing.T) {
	big := strings.Repeat("字", int(toolResultTokenLimit)*2)
	text, err := toolResult(map[string]any{"text": big})
	if err != nil {
		t.Fatalf("成功返回: %v", err)
	}
	var payload map[string]any
	if e := json.Unmarshal([]byte(text), &payload); e != nil {
		t.Fatalf("截断载荷应是 JSON: %v", e)
	}
	if payload["truncated"] != true {
		t.Fatalf("超限结果应带截断标记: %v", payload["truncated"])
	}
	if payload["limit"] != float64(toolResultTokenLimit) {
		t.Fatalf("limit 不符: %v", payload["limit"])
	}
	if summary, _ := payload["summary"].(string); summary == "" {
		t.Fatal("截断结果应带非空摘要")
	}

	small, err := toolResult(map[string]any{"chunks": 2})
	if err != nil {
		t.Fatalf("成功返回: %v", err)
	}
	var smallPayload map[string]any
	if e := json.Unmarshal([]byte(small), &smallPayload); e != nil {
		t.Fatalf("小结果应是 JSON: %v", e)
	}
	if _, exists := smallPayload["truncated"]; exists {
		t.Fatal("未超限时不得加截断标记")
	}
	if want := `{"chunks":2}`; small != want {
		t.Fatalf("小结果应紧凑序列化: got %q want %q", small, want)
	}
}

// TestListArgsDeduplicateIDsPreservingOrder 迁移自 Rust
// `list_args_deduplicate_ids_preserving_order`：重复 ID 会让同一块被并发派发两次。
func TestListArgsDeduplicateIDsPreservingOrder(t *testing.T) {
	ids, err := argStrList(map[string]any{
		"chunk_ids": []any{"c0002", "c0001", "c0002", "c0001"},
	}, "chunk_ids")
	if err != nil {
		t.Fatalf("解析成功: %v", err)
	}
	if len(ids) != 2 || ids[0] != "c0002" || ids[1] != "c0001" {
		t.Fatalf("未按首现顺序去重: %v", ids)
	}
}

// TestArgumentParsingRejectsInvalidShapes 覆盖参数解析的容错分支：
// 空数组、空字符串项、类型不符都必须返回 invalid_args 而不是 panic。
func TestArgumentParsingRejectsInvalidShapes(t *testing.T) {
	codeOf := func(err error) string {
		toolErr, ok := err.(*agent.ToolError)
		if !ok {
			t.Fatalf("应是结构化工具错误: %v", err)
		}
		return toolErr.Code
	}

	if _, err := argStr(map[string]any{}, "chunk_id"); codeOf(err) != "invalid_args" {
		t.Fatalf("缺失字符串参数应报 invalid_args: %v", err)
	}
	if _, err := argStr(map[string]any{"chunk_id": "   "}, "chunk_id"); codeOf(err) != "invalid_args" {
		t.Fatalf("空白字符串参数应报 invalid_args: %v", err)
	}
	if got, err := argStr(map[string]any{"chunk_id": " c0001 "}, "chunk_id"); err != nil || got != " c0001 " {
		t.Fatalf("非空字符串应原样保留: %q %v", got, err)
	}
	if _, err := argStrList(map[string]any{"chunk_ids": []any{}}, "chunk_ids"); codeOf(err) != "invalid_args" {
		t.Fatalf("空数组应报 invalid_args: %v", err)
	}
	if _, err := argStrList(map[string]any{"chunk_ids": []any{"c0001", 1}}, "chunk_ids"); codeOf(err) != "invalid_args" {
		t.Fatalf("非字符串项应报 invalid_args: %v", err)
	}
	if _, err := argStrList(map[string]any{"chunk_ids": []any{"  "}}, "chunk_ids"); codeOf(err) != "invalid_args" {
		t.Fatalf("空白项应报 invalid_args: %v", err)
	}
	ids, err := argStrList(map[string]any{"chunk_ids": []any{" c0001 "}}, "chunk_ids")
	if err != nil || len(ids) != 1 || ids[0] != "c0001" {
		t.Fatalf("列表项应先 trim: %v %v", ids, err)
	}
	if argBool(map[string]any{"include_context": "yes"}, "include_context", true) != true {
		t.Fatal("类型不符应回落默认值")
	}
	if argBool(map[string]any{"include_context": false}, "include_context", true) != false {
		t.Fatal("显式 false 应覆盖默认值")
	}
	if _, err := decodeArgs("{not json"); codeOf(err) != "invalid_args" {
		t.Fatalf("非法参数文本应报 invalid_args: %v", err)
	}
	args, err := decodeArgs("null")
	if err != nil || len(args) != 0 {
		t.Fatalf("null 应归一为空对象: %v %v", args, err)
	}
}
