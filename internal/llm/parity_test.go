package llm

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"
)

// parityPaths 把协议映射到 mock 端点路径。
var parityPaths = map[Format]string{
	FormatChatCompletions: "/v1/chat/completions",
	FormatResponses:       "/responses",
	FormatAnthropic:       "/messages",
}

// parityChunks 返回第一轮的完整流（思考增量 + 文本增量 + 一次工具调用 + usage）。
// 三份脚本承载相同语义，只有协议自身的帧形状不同；Responses 额外携带
// reasoning 输出项（用于第二轮 provider item 回放）。
func parityChunks(format Format) []string {
	switch format {
	case FormatChatCompletions:
		return []string{
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"reasoning_content":"plan"},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"你好，","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"2,\"b\":3}"}}]},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`),
			"data: [DONE]\n\n",
		}
	case FormatAnthropic:
		return []string{
			sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"你好，"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"add","input":{}}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"2,\"b\":3}"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":2}`),
			sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}`),
			sseEvent("message_stop", `{"type":"message_stop"}`),
		}
	case FormatResponses:
		return []string{
			sseEvent("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}`),
			sseEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`),
			sseEvent("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"sequence_number":2,"delta":"plan"}`),
			sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"sequence_number":3,"item":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"enc-1"}}`),
			sseEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"sequence_number":4,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`),
			sseEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"content_index":0,"sequence_number":5,"delta":"你好，"}`),
			sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"sequence_number":6,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"你好，"}]}}`),
			sseEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":2,"sequence_number":7,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":""}}`),
			sseEvent("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":2,"sequence_number":8,"delta":"{\"a\":"}`),
			sseEvent("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":2,"sequence_number":9,"delta":"2,\"b\":3}"}`),
			sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":2,"sequence_number":10,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}}`),
			sseEvent("response.completed", `{"type":"response.completed","sequence_number":11,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"enc-1"},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"你好，"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}],"usage":{"input_tokens":3,"output_tokens":5},"tools":[]}}`),
		}
	default:
		return nil
	}
}

// paritySecondChunks 返回第二轮纯文本流（文本增量 + usage + 完成）。
func paritySecondChunks(format Format) []string {
	switch format {
	case FormatChatCompletions:
		return []string{
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"答案是 5"},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5}}`),
			"data: [DONE]\n\n",
		}
	case FormatAnthropic:
		return []string{
			sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"答案是 5"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
			sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`),
			sseEvent("message_stop", `{"type":"message_stop"}`),
		}
	case FormatResponses:
		return []string{
			sseEvent("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}`),
			sseEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"sequence_number":1,"delta":"答案是 5"}`),
			sseEvent("response.completed", `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[],"usage":{"input_tokens":3,"output_tokens":5},"tools":[]}}`),
		}
	default:
		return nil
	}
}

func parityEvents() []Event {
	return []Event{
		{Kind: EventReasoningDelta, Text: "plan"},
		{Kind: EventTextDelta, Text: "你好，"},
		{Kind: EventToolCallStart, Index: 0, ToolID: "call_1", ToolName: "add"},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `{"a":`},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `2,"b":3}`},
		{Kind: EventToolCallStop, Index: 0, ToolID: "call_1", ToolName: "add", Args: `{"a":2,"b":3}`},
		{Kind: EventUsage, Usage: Usage{Input: 3, Output: 5, Total: 8}},
		{Kind: EventDone, StopReason: StopToolUse},
	}
}

func paritySecondEvents() []Event {
	return []Event{
		{Kind: EventTextDelta, Text: "答案是 5"},
		{Kind: EventUsage, Usage: Usage{Input: 3, Output: 5, Total: 8}},
		{Kind: EventDone, StopReason: StopEnd},
	}
}

// TestThreeProtocolsTwoRoundToolLoop 驱动三协议各两轮工具循环，断言：
//  1. 每轮的事件序列协议无关且三协议一致；
//  2. 第二轮请求体与 Rust wire 规格一致（Chat 工具消息、Responses reasoning
//     项在 function_call 之前且 include 已注入、Anthropic tool_use/tool_result）。
func TestThreeProtocolsTwoRoundToolLoop(t *testing.T) {
	var mu sync.Mutex
	counts := make(map[string]int)
	bodies := make(map[string][]map[string]any)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		format := FormatChatCompletions
		for candidate, path := range parityPaths {
			if r.URL.Path == path {
				format = candidate
			}
		}
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		mu.Lock()
		index := counts[r.URL.Path]
		counts[r.URL.Path]++
		bodies[r.URL.Path] = append(bodies[r.URL.Path], body)
		mu.Unlock()

		chunks := parityChunks(format)
		if index > 0 {
			chunks = paritySecondChunks(format)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		for _, frame := range chunks {
			_, _ = w.Write([]byte(frame))
			flusher.Flush()
			time.Sleep(2 * time.Millisecond)
		}
	}))
	defer server.Close()

	results := make(map[Format][][]Event, len(parityPaths))
	for format := range parityPaths {
		model := "mock-model"
		if format == FormatChatCompletions {
			model = "commandcode/reflection/beam-contributor:free"
		}
		client, err := New(Options{
			Format: format, Endpoint: server.URL + parityPaths[format], Model: model,
			APIKey: "test-key", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", format, err)
		}
		round := func(request Request) ([]Event, []jsontextValue) {
			stream, err := client.Stream(context.Background(), request)
			if err != nil {
				t.Fatalf("%s: Stream: %v", format, err)
			}
			events, err := collectStream(t, stream)
			if err != nil {
				t.Fatalf("%s: %v", format, err)
			}
			return events, stream.OutputItems()
		}
		first, firstItems := round(Request{
			Messages:  []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
			Tools:     []Tool{addTool()},
			MaxTokens: new(uint64(4096)),
		})
		if !reflect.DeepEqual(first, parityEvents()) {
			t.Fatalf("%s 第一轮事件序列不符：%+v", format, first)
		}
		// 内核把本轮全部原始输出项交给 ProviderItems：Responses 的 reasoning
		// 与 function_call 项、Anthropic 的 thinking / text / tool_use 块都
		// 原样回放（重复的 function_call 会被去重）。
		providerItems := firstItems
		request := Request{
			Messages: []Message{
				{Role: RoleUser, Text: "What is 2 + 3?"},
				{Role: RoleAssistant, Text: "你好，", ToolCalls: []ToolCall{
					{ID: "call_1", Name: "add", Arguments: `{"a":2,"b":3}`},
				}, ProviderItems: providerItems},
				{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
			},
			Tools:     []Tool{addTool()},
			MaxTokens: new(uint64(4096)),
		}
		if format == FormatChatCompletions {
			for _, event := range first {
				if event.Kind == EventReasoningDelta {
					request.Messages[1].Reasoning += event.Text
				}
			}
		}
		if format == FormatResponses {
			request.Store = new(false)
			request.Reasoning = &Reasoning{Effort: "medium"}
		}
		second, _ := round(request)
		if !reflect.DeepEqual(second, paritySecondEvents()) {
			t.Fatalf("%s 第二轮事件序列不符：%+v", format, second)
		}
		results[format] = [][]Event{first, second}
	}

	for _, format := range []Format{FormatChatCompletions, FormatResponses, FormatAnthropic} {
		if !reflect.DeepEqual(results[format][0], parityEvents()) ||
			!reflect.DeepEqual(results[format][1], paritySecondEvents()) {
			t.Fatalf("%s 与其它协议的事件序列不一致", format)
		}
	}

	mu.Lock()
	roundTwo := map[Format]map[string]any{}
	for format, path := range parityPaths {
		if len(bodies[path]) < 2 {
			t.Fatalf("%s 缺少第二轮请求", format)
		}
		roundTwo[format] = bodies[path][1]
	}
	mu.Unlock()

	chat := roundTwo[FormatChatCompletions]
	messages := asArray(chat["messages"])
	if len(messages) != 3 {
		t.Fatalf("Chat 第二轮消息数量不符：%v", messages)
	}
	assistant := asObject(messages[1])
	if assistant["reasoning_content"] != "plan" {
		t.Fatalf("Command Code 第二轮未原样回传思考文本：%v", assistant)
	}
	calls := asArray(assistant["tool_calls"])
	if len(calls) != 1 || asObject(calls[0])["id"] != "call_1" {
		t.Fatalf("Chat 第二轮未回传工具调用：%v", assistant)
	}
	if asObject(messages[2])["role"] != "tool" || asObject(messages[2])["tool_call_id"] != "call_1" {
		t.Fatalf("Chat 第二轮未回传工具结果：%v", messages[2])
	}

	responses := roundTwo[FormatResponses]
	if responses["store"] != false {
		t.Fatalf("Responses 第二轮未下发 store:false：%v", responses["store"])
	}
	include := asArray(responses["include"])
	seenCiphertext := false
	for _, item := range include {
		if item == "reasoning.encrypted_content" {
			seenCiphertext = true
		}
	}
	if !seenCiphertext {
		t.Fatalf("Responses 第二轮未注入 include：%v", responses["include"])
	}
	items := asArray(responses["input"])
	reasoningAt, callAt := -1, -1
	for index, raw := range items {
		item := asObject(raw)
		switch item["type"] {
		case "reasoning":
			if item["id"] != "rs_1" || item["encrypted_content"] != "enc-1" {
				t.Fatalf("Responses reasoning 项未原样回放：%v", item)
			}
			reasoningAt = index
		case "function_call":
			callAt = index
			if item["id"] != "fc_1" {
				t.Fatalf("Responses function_call provider item 未原样回放：%v", item)
			}
		}
	}
	if reasoningAt < 0 || callAt < 0 || reasoningAt >= callAt {
		t.Fatalf("Responses reasoning 项必须位于 function_call 之前：%v", items)
	}

	anthropic := roundTwo[FormatAnthropic]
	anthropicMessages := asArray(anthropic["messages"])
	if len(anthropicMessages) != 3 {
		t.Fatalf("Anthropic 第二轮消息数量不符：%v", anthropicMessages)
	}
	// 该脚本的思考块没有签名，Anthropic 不保留无签名的 thinking provider 项
	//（Rig 同规则），因此第二轮只剩 text + tool_use；分片签名与
	// redacted_thinking 的完整回放由 TestAnthropicRichTwoRoundToolLoop 覆盖。
	assistantBlocks := asArray(asObject(anthropicMessages[1])["content"])
	foundUse, foundResult := false, false
	seenText := false
	for _, raw := range assistantBlocks {
		block := asObject(raw)
		switch block["type"] {
		case "tool_use":
			foundUse = true
		case "thinking":
			t.Fatalf("无签名 thinking 不应作为 provider 项回放：%v", block)
		case "text":
			if block["text"] == "你好，" {
				seenText = true
			}
		}
	}
	for _, raw := range asArray(asObject(anthropicMessages[2])["content"]) {
		if asObject(raw)["type"] == "tool_result" {
			foundResult = true
		}
	}
	if !foundUse || !foundResult || !seenText {
		t.Fatalf("Anthropic 第二轮缺少 provider 项或工具块：%v", anthropicMessages)
	}
}

// TestStreamUsageMergesAnthropicFrames 保护 Anthropic 输入/输出分帧的最大合并
// 与缓存 token 口径（ADR 0030）。
func TestStreamUsageMergesAnthropicFrames(t *testing.T) {
	body := sseEvent("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":1}}}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
	events, err := decodeSSE(t, FormatAnthropic, body)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var usage *Usage
	for index := range events {
		if events[index].Kind == EventUsage {
			usage = &events[index].Usage
		}
	}
	if usage == nil || usage.Input != 15 || usage.Output != 7 || usage.Total != 22 {
		t.Fatalf("Anthropic 用量合并不符：%+v", usage)
	}
}
