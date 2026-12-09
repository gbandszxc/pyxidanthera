package llm

import (
	"encoding/json/v2"
	"testing"
)

func addTool() Tool {
	return Tool{
		Name:        "add",
		Description: "Add two integers",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"a": map[string]any{"type": "integer"},
				"b": map[string]any{"type": "integer"},
			},
			"required": []any{"a", "b"},
		},
	}
}

func encodedBody(t *testing.T, format Format, model string, request Request) map[string]any {
	t.Helper()
	data, err := encodeRequestBody(format, model, request, true)
	if err != nil {
		t.Fatalf("encodeRequestBody: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("请求体不是 JSON：%v (%s)", err, data)
	}
	return body
}

func requiredList(t *testing.T, value any) []string {
	t.Helper()
	raw := asArray(value)
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		text, _ := asString(item)
		result = append(result, text)
	}
	return result
}

func TestChatRequestBodyShapeMatchesWireSpec(t *testing.T) {
	extra := map[string]any{
		"max_completion_tokens": float64(1234),
		"reasoning_effort":      "high",
		"custom_flag":           true,
	}
	defaults := RequestDefaults(extra, FormatChatCompletions, 1000)
	request := Request{
		Model:            "mock-model",
		System:           "system prompt",
		Messages:         []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
		Tools:            []Tool{addTool()},
		MaxTokens:        defaults.MaxTokens,
		AdditionalParams: defaults.AdditionalParams,
	}
	body := encodedBody(t, FormatChatCompletions, "", request)

	if body["max_completion_tokens"] != float64(1234) {
		t.Fatalf("用户显式上限未生效：%v", body["max_completion_tokens"])
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("用户显式思考档未生效：%v", body["reasoning_effort"])
	}
	if body["custom_flag"] != true {
		t.Fatalf("扩展字段未合并：%v", body["custom_flag"])
	}
	if body["stream"] != true {
		t.Fatalf("stream 未固定为 true")
	}
	tools := asArray(body["tools"])
	if len(tools) != 1 {
		t.Fatalf("tools 数量不符：%v", body["tools"])
	}
	tool := asObject(tools[0])
	if tool["type"] != "function" {
		t.Fatalf("Chat 工具类型不符：%v", tool)
	}
	function := asObject(tool["function"])
	if function["name"] != "add" {
		t.Fatalf("Chat 工具名不符：%v", function)
	}
	parameters := asObject(function["parameters"])
	required := requiredList(t, parameters["required"])
	if len(required) != 2 || required[0] != "a" || required[1] != "b" {
		t.Fatalf("JSON Schema 未原样下发：%v", parameters)
	}
	messages := asArray(body["messages"])
	if len(messages) != 2 || asObject(messages[0])["role"] != "system" {
		t.Fatalf("Chat 消息前缀不符：%v", messages)
	}
}

func TestChatRequestBodyRoundTripsToolResult(t *testing.T) {
	request := Request{
		Model: "mock-model",
		Messages: []Message{
			{Role: RoleUser, Text: "What is 2 + 3?"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_1", Name: "add", Arguments: `{"a":2,"b":3}`}}},
			{Role: RoleTool, ToolCallID: "call_1", Name: "add", Text: "5"},
		},
	}
	body := encodedBody(t, FormatChatCompletions, "", request)
	messages := asArray(body["messages"])
	if len(messages) != 3 {
		t.Fatalf("消息数量不符：%v", messages)
	}
	assistant := asObject(messages[1])
	calls := asArray(assistant["tool_calls"])
	if len(calls) != 1 {
		t.Fatalf("assistant 未回传工具调用：%v", assistant)
	}
	call := asObject(calls[0])
	if call["id"] != "call_1" || asObject(call["function"])["arguments"] != `{"a":2,"b":3}` {
		t.Fatalf("工具调用回放不符：%v", call)
	}
	toolMessage := asObject(messages[2])
	if toolMessage["role"] != "tool" || toolMessage["tool_call_id"] != "call_1" || toolMessage["content"] != "5" {
		t.Fatalf("工具结果未回传：%v", toolMessage)
	}
}

func TestResponsesRequestBodyShapeMatchesWireSpec(t *testing.T) {
	extra := map[string]any{
		"max_output_tokens": float64(2048),
		"reasoning_effort":  "low",
		"custom_flag":       true,
	}
	defaults := RequestDefaults(extra, FormatResponses, 1000)
	request := Request{
		Model:            "mock-model",
		System:           "system prompt",
		Messages:         []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
		Tools:            []Tool{addTool()},
		MaxTokens:        defaults.MaxTokens,
		AdditionalParams: defaults.AdditionalParams,
	}
	body := encodedBody(t, FormatResponses, "", request)

	if body["max_output_tokens"] != float64(2048) {
		t.Fatalf("Responses 上限不符：%v", body["max_output_tokens"])
	}
	reasoning := asObject(body["reasoning"])
	if reasoning["effort"] != "low" || reasoning["summary"] != "auto" {
		t.Fatalf("Responses reasoning 不符：%v", reasoning)
	}
	if body["custom_flag"] != true || body["stream"] != true {
		t.Fatalf("扩展字段或 stream 不符：%v", body)
	}
	tools := asArray(body["tools"])
	tool := asObject(tools[0])
	if tool["type"] != "function" || tool["name"] != "add" {
		t.Fatalf("Responses 工具形状不符：%v", tool)
	}
	if _, nested := tool["function"]; nested {
		t.Fatalf("Responses 工具不应嵌套 function：%v", tool)
	}
	instructions, _ := asString(body["instructions"])
	if instructions != "system prompt" {
		t.Fatalf("Responses instructions 不符：%v", body["instructions"])
	}
}

func TestResponsesTranslationShapeUsesStringInput(t *testing.T) {
	request := Request{
		Model:    "mock-model",
		System:   "SYS",
		Messages: []Message{{Role: RoleUser, Text: `{"text":"hello"}`}},
	}
	body := encodedBody(t, FormatResponses, "", request)
	input, ok := asString(body["input"])
	if !ok || input != `{"text":"hello"}` {
		t.Fatalf("单条用户文本应以字符串下发：%v (%T)", body["input"], body["input"])
	}
	if body["store"] != nil {
		t.Fatalf("未显式 Store 时不应下发 store：%v", body["store"])
	}
}

func TestResponsesToolResultItems(t *testing.T) {
	request := Request{
		Model: "mock-model",
		Messages: []Message{
			{Role: RoleUser, Text: "What is 2 + 3?"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_1", Name: "add", Arguments: `{"a":2,"b":3}`}}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
		},
	}
	body := encodedBody(t, FormatResponses, "", request)
	items := asArray(body["input"])
	seenCall, seenOutput := false, false
	for _, raw := range items {
		item := asObject(raw)
		switch item["type"] {
		case "function_call":
			seenCall = item["call_id"] == "call_1" && item["arguments"] == `{"a":2,"b":3}`
		case "function_call_output":
			seenOutput = item["call_id"] == "call_1" && item["output"] == "5"
		}
	}
	if !seenCall || !seenOutput {
		t.Fatalf("工具调用/结果未以 Responses items 回放：%v", items)
	}
}

func TestAnthropicRequestBodyShapeMatchesWireSpec(t *testing.T) {
	extra := map[string]any{
		"max_tokens":  float64(4096),
		"thinking":    map[string]any{"type": "enabled", "budget_tokens": float64(1024)},
		"temperature": 0.2,
		"custom_flag": true,
	}
	defaults := RequestDefaults(extra, FormatAnthropic, 1000)
	request := Request{
		Model:            "mock-model",
		System:           "system prompt",
		Messages:         []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
		Tools:            []Tool{addTool()},
		MaxTokens:        defaults.MaxTokens,
		AdditionalParams: defaults.AdditionalParams,
	}
	body := encodedBody(t, FormatAnthropic, "", request)

	if body["max_tokens"] != float64(4096) {
		t.Fatalf("Anthropic 上限不符：%v", body["max_tokens"])
	}
	thinking := asObject(body["thinking"])
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(1024) {
		t.Fatalf("显式 thinking 被改写：%v", thinking)
	}
	if body["temperature"] != float64(1) {
		t.Fatalf("开启思考后 temperature 应固定为 1：%v", body["temperature"])
	}
	if body["custom_flag"] != true || body["stream"] != true {
		t.Fatalf("扩展字段或 stream 不符：%v", body)
	}
	tools := asArray(body["tools"])
	tool := asObject(tools[0])
	if tool["name"] != "add" || tool["input_schema"] == nil {
		t.Fatalf("Anthropic 工具形状不符：%v", tool)
	}
	schema := asObject(tool["input_schema"])
	required := requiredList(t, schema["required"])
	if len(required) != 2 {
		t.Fatalf("input_schema 未原样下发：%v", schema)
	}
	if body["system"] != "system prompt" {
		t.Fatalf("Anthropic system 不符：%v", body["system"])
	}
}

func TestAnthropicToolLoopBlocks(t *testing.T) {
	request := Request{
		Model:     "mock-model",
		MaxTokens: new(uint64(4096)),
		Messages: []Message{
			{Role: RoleUser, Text: "What is 2 + 3?"},
			{Role: RoleAssistant, Reasoning: "thinking", Signature: "sig", ToolCalls: []ToolCall{
				{ID: "call_1", Name: "add", Arguments: `{"a":2,"b":3}`},
			}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
			{Role: RoleTool, ToolCallID: "call_2", Text: "6"},
		},
	}
	body := encodedBody(t, FormatAnthropic, "", request)
	messages := asArray(body["messages"])
	if len(messages) != 3 {
		t.Fatalf("Anthropic 消息分组不符：%v", messages)
	}
	assistant := asObject(messages[1])
	blocks := asArray(assistant["content"])
	if len(blocks) != 2 {
		t.Fatalf("assistant blocks 数量不符：%v", blocks)
	}
	if asObject(blocks[0])["type"] != "thinking" || asObject(blocks[0])["signature"] != "sig" {
		t.Fatalf("思考块签名未回放：%v", blocks[0])
	}
	if asObject(blocks[1])["type"] != "tool_use" || asObject(blocks[1])["input"] == nil {
		t.Fatalf("tool_use 输入未解析为对象：%v", blocks[1])
	}
	results := asObject(messages[2])
	resultBlocks := asArray(results["content"])
	if len(resultBlocks) != 2 {
		t.Fatalf("并行工具结果应合并到一条 user 消息：%v", messages)
	}
	if asObject(resultBlocks[0])["type"] != "tool_result" {
		t.Fatalf("tool_result 块不符：%v", resultBlocks)
	}
	if content := asArray(asObject(resultBlocks[0])["content"]); len(content) != 1 {
		t.Fatalf("tool_result content 应为文本块数组：%v", content)
	}
}

func TestAdditionalParamsPrecedence(t *testing.T) {
	typedTemperature := 0.2
	request := Request{
		Model:       "typed-model",
		Messages:    []Message{{Role: RoleUser, Text: "hi"}},
		Temperature: &typedTemperature,
		AdditionalParams: map[string]any{
			"temperature": 0.9,
			"model":       "raw-model",
			"messages":    []any{map[string]any{"role": "user", "content": "raw"}},
			"stream":      false,
		},
	}
	body := encodedBody(t, FormatChatCompletions, "default-model", request)
	if body["temperature"] != 0.9 {
		t.Fatalf("用户扩展应覆盖 typed 采样参数：%v", body["temperature"])
	}
	if body["model"] != "typed-model" {
		t.Fatalf("model 是保留字段，不允许覆盖：%v", body["model"])
	}
	messages := asArray(body["messages"])
	if len(messages) != 1 || asObject(messages[0])["content"] != "hi" {
		t.Fatalf("messages 是保留字段，不允许覆盖：%v", body["messages"])
	}
	if body["stream"] != true {
		t.Fatalf("stream 是保留字段，不允许覆盖：%v", body["stream"])
	}
}

func TestChatStreamOptionsInjection(t *testing.T) {
	request := Request{Model: "m", Messages: []Message{{Role: RoleUser, Text: "hi"}}}
	body := encodedBody(t, FormatChatCompletions, "", request)
	options := asObject(body["stream_options"])
	if options["include_usage"] != true {
		t.Fatalf("Chat 未默认注入 include_usage：%v", body["stream_options"])
	}

	disabled := Request{
		Model:            "m",
		Messages:         []Message{{Role: RoleUser, Text: "hi"}},
		AdditionalParams: map[string]any{"stream_options": false},
	}
	body = encodedBody(t, FormatChatCompletions, "", disabled)
	if body["stream_options"] != false {
		t.Fatalf("高级 JSON 的关闭开关被覆盖：%v", body["stream_options"])
	}

	for _, format := range []Format{FormatResponses, FormatAnthropic} {
		request := Request{
			Model:            "m",
			MaxTokens:        new(uint64(4096)),
			Messages:         []Message{{Role: RoleUser, Text: "hi"}},
			AdditionalParams: map[string]any{"stream_options": map[string]any{"include_usage": true}},
		}
		body := encodedBody(t, format, "", request)
		if _, present := body["stream_options"]; present {
			t.Fatalf("%s 不应下发 stream_options：%v", format, body["stream_options"])
		}
	}
}

func TestAnthropicRequiresMaxTokens(t *testing.T) {
	request := Request{Model: "m", Messages: []Message{{Role: RoleUser, Text: "hi"}}}
	if _, err := encodeRequestBody(FormatAnthropic, "", request, true); err == nil {
		t.Fatalf("Anthropic 缺少 max_tokens 应报错")
	}
}

func TestTypedThinkingBudgetDerivation(t *testing.T) {
	request := Request{
		Model:     "m",
		Messages:  []Message{{Role: RoleUser, Text: "hi"}},
		MaxTokens: new(uint64(4096)),
		Reasoning: &Reasoning{Effort: "low"},
	}
	body := encodedBody(t, FormatAnthropic, "", request)
	thinking := asObject(body["thinking"])
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(2048) {
		t.Fatalf("思考预算推导不符：%v", thinking)
	}
	request.Reasoning = &Reasoning{Effort: "high"}
	request.MaxTokens = new(uint64(4096))
	body = encodedBody(t, FormatAnthropic, "", request)
	thinking = asObject(body["thinking"])
	if thinking["budget_tokens"] != float64(3072) {
		t.Fatalf("预算未按 max_tokens-1024 夹取：%v", thinking)
	}
}

func TestTypedChatCapFollowsModelRule(t *testing.T) {
	cases := []struct {
		model string
		field string
	}{
		{"m", "max_tokens"},
		{"deepseek-v4.1-flash", "max_tokens"},
		{"gpt-4o", "max_tokens"},
		{"gpt-5.2", "max_completion_tokens"},
		{"gpt-5", "max_completion_tokens"},
		{"o4-mini", "max_completion_tokens"},
		{"o1-preview", "max_completion_tokens"},
		{"gpt-5.3-chat-latest", "max_tokens"},
		{"gpt-realtime-2.1", "max_completion_tokens"},
		{"gpt-5.2-2025-08-07", "max_completion_tokens"},
		{"openai/gpt-5.2", "max_tokens"},
		{"vendor/gpt-5", "max_tokens"},
	}
	for _, testcase := range cases {
		request := Request{
			Model:     testcase.model,
			Messages:  []Message{{Role: RoleUser, Text: "hi"}},
			MaxTokens: new(uint64(512)),
		}
		body := encodedBody(t, FormatChatCompletions, "", request)
		if body[testcase.field] != float64(512) {
			t.Fatalf("%s: 上限应写 %s：%v", testcase.model, testcase.field, body)
		}
		other := "max_tokens"
		if testcase.field == "max_tokens" {
			other = "max_completion_tokens"
		}
		if _, present := body[other]; present {
			t.Fatalf("%s: 不应同时下发 %s：%v", testcase.model, other, body)
		}
	}
}

func TestTypedCapOverridesConfigDefault(t *testing.T) {
	defaults := RequestDefaults(map[string]any{"max_completion_tokens": float64(1000)}, FormatChatCompletions, 1000)
	request := Request{
		Model:            "m",
		Messages:         []Message{{Role: RoleUser, Text: "hi"}},
		MaxTokens:        new(uint64(500)),
		AdditionalParams: defaults.AdditionalParams,
	}
	body := encodedBody(t, FormatChatCompletions, "", request)
	if body["max_tokens"] != float64(500) {
		t.Fatalf("运行时 typed 上限应覆盖配置默认值：%v", body)
	}
	// 配置默认值（v1 规则）给出的其他上限字段不得与 typed 值同时下发。
	delete(body, "max_tokens")
	if value, present := body["max_completion_tokens"]; present && value != float64(1000) {
		t.Fatalf("配置默认上限被意外改写：%v", value)
	}
}

func TestAnthropicThinkingReplaySemantics(t *testing.T) {
	request := Request{
		Model:     "m",
		MaxTokens: new(uint64(4096)),
		Messages: []Message{
			{Role: RoleUser, Text: "q"},
			{Role: RoleAssistant, Reasoning: "thought", Text: "answer"},
			{Role: RoleTool, ToolCallID: "call_1", Text: "r"},
		},
	}
	body := encodedBody(t, FormatAnthropic, "", request)
	blocks := asArray(asObject(asArray(body["messages"])[1])["content"])
	if len(blocks) != 2 || asObject(blocks[0])["type"] != "text" || asObject(blocks[0])["text"] != "thought" {
		t.Fatalf("无签名 thinking 应以 text 块回放（Rig rebuild 语义）：%v", blocks)
	}

	request.Messages[1].Signature = "sig-1"
	body = encodedBody(t, FormatAnthropic, "", request)
	blocks = asArray(asObject(asArray(body["messages"])[1])["content"])
	first := asObject(blocks[0])
	if first["type"] != "thinking" || first["thinking"] != "thought" || first["signature"] != "sig-1" {
		t.Fatalf("带签名 thinking 应原样回放：%v", first)
	}
}

func TestChatIgnoresProviderItems(t *testing.T) {
	item := []byte(`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc-1"}`)
	request := Request{
		Model: "m",
		Messages: []Message{
			{Role: RoleUser, Text: "hi"},
			{Role: RoleAssistant, Reasoning: "thought", ProviderItems: []jsontextValue{item}, ToolCalls: []ToolCall{
				{ID: "call_1", Name: "add", Arguments: `{}`},
			}},
		},
	}
	body := encodedBody(t, FormatChatCompletions, "", request)
	messages := asArray(body["messages"])
	assistant := asObject(messages[1])
	if _, present := assistant["reasoning_content"]; present {
		t.Fatalf("普通 Chat 模型不应默认回放推理：%v", assistant)
	}
	if _, present := body["include"]; present {
		t.Fatalf("Chat 不应注入 include：%v", body["include"])
	}
}
