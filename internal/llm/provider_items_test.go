package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
)

// jsontextValue 是 encoding/json/v2 世界里的 RawMessage 等价类型。
type jsontextValue = jsontext.Value

const reasoningReplayStream = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"reasoning","id":"rs_1","summary":[]}}

event: response.reasoning_summary_text.delta
data: {"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"sequence_number":2,"delta":"plan"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"sequence_number":3,"item":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":1,"sequence_number":4,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":""}}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","output_index":1,"sequence_number":5,"delta":"{\"a\":2,\"b\":3}"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":1,"sequence_number":6,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}}

event: response.completed
data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"enc-1"},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}],"usage":{"input_tokens":3,"output_tokens":5},"tools":[]}}

`

func TestResponsesStreamCapturesProviderItems(t *testing.T) {
	decoder := newWireDecoder(FormatResponses, "test-key")
	events, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(reasoningReplayStream)))
	if err != nil {
		t.Fatalf("%v", err)
	}
	items := decoder.outputItems()
	if len(items) != 2 {
		t.Fatalf("未捕获原始输出项：%+v", events)
	}
	first := rawObject(items[0])
	if first["type"] != "reasoning" || first["id"] != "rs_1" || first["encrypted_content"] != "enc-1" {
		t.Fatalf("reasoning 项未捕获/未回填密文：%v", first)
	}
	summary := asArray(first["summary"])
	if len(summary) != 1 || asObject(summary[0])["text"] != "plan" {
		t.Fatalf("reasoning summary 丢失：%v", first["summary"])
	}
	second := rawObject(items[1])
	if second["type"] != "function_call" || second["id"] != "fc_1" || second["call_id"] != "call_1" {
		t.Fatalf("function_call 项未捕获：%v", second)
	}
	if !hasCiphertext(first) {
		t.Fatalf("终态密文未回填到流式项")
	}
}

func reasoningItems(items []jsontextValue) []jsontextValue {
	result := make([]jsontextValue, 0, len(items))
	for _, item := range items {
		object := rawObject(item)
		if kind, _ := stringAt(object, "type"); kind == "reasoning" {
			result = append(result, item)
		}
	}
	return result
}

func TestResponsesSecondRoundReplaysReasoningBeforeCall(t *testing.T) {
	decoder := newWireDecoder(FormatResponses, "test-key")
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(reasoningReplayStream))); err != nil {
		t.Fatalf("%v", err)
	}
	providerItems := reasoningItems(decoder.outputItems())
	request := Request{
		Model:     "mock-model",
		Store:     new(false),
		MaxTokens: new(uint64(2048)),
		Reasoning: &Reasoning{Effort: "medium"},
		Messages: []Message{
			{Role: RoleUser, Text: "What is 2 + 3?"},
			{Role: RoleAssistant, ProviderItems: providerItems, ToolCalls: []ToolCall{
				{ID: "call_1", Name: "add", Arguments: `{"a":2,"b":3}`},
			}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
		},
	}
	body := encodedBody(t, FormatResponses, "", request)

	include, _ := body["include"].([]any)
	if len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Fatalf("include 未注入：%v", body["include"])
	}
	if body["store"] != false {
		t.Fatalf("store:false 未下发：%v", body["store"])
	}
	items := asArray(body["input"])
	if len(items) != 4 {
		t.Fatalf("第二轮 input 项数不符：%v", items)
	}
	if asObject(items[0])["role"] != "user" {
		t.Fatalf("首项应为用户消息：%v", items[0])
	}
	reasoning := asObject(items[1])
	if reasoning["type"] != "reasoning" || reasoning["id"] != "rs_1" ||
		reasoning["encrypted_content"] != "enc-1" {
		t.Fatalf("reasoning 项未原样回放：%v", reasoning)
	}
	call := asObject(items[2])
	if call["type"] != "function_call" || call["call_id"] != "call_1" {
		t.Fatalf("function_call 未位于 reasoning 之后：%v", items)
	}
	if asObject(items[3])["type"] != "function_call_output" {
		t.Fatalf("工具结果项缺失：%v", items)
	}
}

func TestResponsesStatelessSkipsReasoningWithoutCiphertext(t *testing.T) {
	reasoning := []byte(`{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}]}`)
	request := Request{
		Model: "mock-model",
		Store: new(false),
		Messages: []Message{
			{Role: RoleUser, Text: "hi"},
			{Role: RoleAssistant, ProviderItems: []jsontextValue{reasoning}, ToolCalls: []ToolCall{
				{ID: "call_1", Name: "add", Arguments: `{"a":1}`},
			}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "2"},
		},
	}
	body := encodedBody(t, FormatResponses, "", request)
	items := asArray(body["input"])
	for _, raw := range items {
		if item := asObject(raw); item["type"] == "reasoning" {
			t.Fatalf("store:false 且无密文的 reasoning 项不应回放：%v", items)
		}
	}
}

func TestResponsesIncludeMergeAndDedupe(t *testing.T) {
	request := Request{
		Model:     "m",
		Store:     new(false),
		Reasoning: &Reasoning{Effort: "medium"},
		Messages:  []Message{{Role: RoleUser, Text: "hi"}},
		AdditionalParams: map[string]any{
			"include": []any{"custom.one", "reasoning.encrypted_content"},
		},
	}
	body := encodedBody(t, FormatResponses, "", request)
	include, _ := body["include"].([]any)
	if len(include) != 2 || include[0] != "custom.one" || include[1] != "reasoning.encrypted_content" {
		t.Fatalf("include 去重/合并不符：%v", include)
	}

	request.AdditionalParams = map[string]any{"include": []any{"custom.one"}}
	body = encodedBody(t, FormatResponses, "", request)
	include, _ = body["include"].([]any)
	if len(include) != 2 || include[0] != "custom.one" || include[1] != "reasoning.encrypted_content" {
		t.Fatalf("用户 include 未合并：%v", include)
	}
}

func TestResponsesReplaysRawFunctionCallItemWithoutDuplicate(t *testing.T) {
	callItem := []byte(`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{}","status":"completed"}`)
	request := Request{
		Model:     "m",
		MaxTokens: new(uint64(2048)),
		Messages: []Message{
			{Role: RoleUser, Text: "hi"},
			{Role: RoleAssistant, ProviderItems: []jsontextValue{callItem}, ToolCalls: []ToolCall{
				{ID: "call_1", Name: "add", Arguments: `{}`},
			}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "2"},
		},
	}
	body := encodedBody(t, FormatResponses, "", request)
	items := asArray(body["input"])
	calls := 0
	for _, raw := range items {
		if item := asObject(raw); item["type"] == "function_call" {
			calls++
			if item["id"] != "fc_1" {
				t.Fatalf("provider function_call 项未原样回放：%v", item)
			}
		}
	}
	if calls != 1 {
		t.Fatalf("function_call 项重复：%v", items)
	}
}

func TestResponsesNonStreamingOutputItems(t *testing.T) {
	body := `{"status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"enc-1"},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{}","status":"completed"},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`
	response, err := decodeResponse(FormatResponses, []byte(body), "test-key")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(response.OutputItems) != 3 {
		t.Fatalf("非流式原始输出项数量不符：%d", len(response.OutputItems))
	}
	if item := rawObject(response.OutputItems[0]); item["type"] != "reasoning" || item["encrypted_content"] != "enc-1" {
		t.Fatalf("非流式 reasoning 项不符：%v", item)
	}
}

func TestRawItemMarshalShape(t *testing.T) {
	data, err := json.Marshal(map[string]any{
		"input": []any{jsontextValue(`{"type":"reasoning","id":"rs_1"}`)},
	})
	if err != nil {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(string(data), `"input":[{"type":"reasoning","id":"rs_1"}]`) {
		t.Fatalf("jsontext.Value 未按原始 JSON 编码：%s", data)
	}
}

func TestResponsesIncludeConditionMatchesRig(t *testing.T) {
	stateless := Request{
		Model:    "m",
		Store:    new(false),
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	}
	if include, present := encodedBody(t, FormatResponses, "", stateless)["include"]; !present {
		t.Fatalf("store:false 请求应注入 include：%v", include)
	}

	plain := Request{
		Model:    "m",
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	}
	if include, present := encodedBody(t, FormatResponses, "", plain)["include"]; present {
		t.Fatalf("无 reasoning 且无 store:false 时不应注入 include：%v", include)
	}
}

func TestResponsesTruncatedStreamHasNoProviderItems(t *testing.T) {
	decoder := newWireDecoder(FormatResponses, "test-key")
	body := sseEvent("response.created", `{"type":"response.created","response":{"status":"in_progress"}}`) +
		sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`)
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(body))); err != ErrStreamTruncated {
		t.Fatalf("提前断流应报 ErrStreamTruncated：%v", err)
	}
	if items := decoder.outputItems(); items != nil {
		t.Fatalf("提前截断的流不应保留 provider items（Rig 语义）：%v", items)
	}
}
