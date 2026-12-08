package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// parityChunks 返回某协议的完整流（文本增量 + 一次工具调用 + usage）。
// 三份脚本承载相同语义，只有协议自身的帧形状不同。
func parityChunks(format Format) []string {
	switch format {
	case FormatChatCompletions:
		return []string{
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"你好，","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"2,\"b\":3}"}}]},"finish_reason":null}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
			sseEvent("", `{"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`),
			"data: [DONE]\n\n",
		}
	case FormatAnthropic:
		return []string{
			sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好，"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"add","input":{}}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`),
			sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"2,\"b\":3}"}}`),
			sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`),
			sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}`),
			sseEvent("message_stop", `{"type":"message_stop"}`),
		}
	case FormatResponses:
		return []string{
			sseEvent("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}`),
			sseEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`),
			sseEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"sequence_number":2,"delta":"你好，"}`),
			sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"sequence_number":3,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"你好，"}]}}`),
			sseEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"sequence_number":4,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":""}}`),
			sseEvent("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":1,"sequence_number":5,"delta":"{\"a\":"}`),
			sseEvent("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":1,"sequence_number":6,"delta":"2,\"b\":3}"}`),
			sseEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"sequence_number":7,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}}`),
			sseEvent("response.completed", `{"type":"response.completed","sequence_number":8,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"你好，"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}],"usage":{"input_tokens":3,"output_tokens":5},"tools":[]}}`),
		}
	default:
		return nil
	}
}

func parityEvents() []Event {
	return []Event{
		{Kind: EventTextDelta, Text: "你好，"},
		{Kind: EventToolCallStart, Index: 0, ToolID: "call_1", ToolName: "add"},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `{"a":`},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `2,"b":3}`},
		{Kind: EventToolCallStop, Index: 0, ToolID: "call_1", ToolName: "add", Args: `{"a":2,"b":3}`},
		{Kind: EventUsage, Usage: Usage{Input: 3, Output: 5, Total: 8}},
		{Kind: EventDone, StopReason: StopToolUse},
	}
}

func TestThreeProtocolsProduceSameEventSequence(t *testing.T) {
	formats := []Format{FormatChatCompletions, FormatResponses, FormatAnthropic}
	paths := map[Format]string{
		FormatChatCompletions: "/v1/chat/completions",
		FormatResponses:       "/responses",
		FormatAnthropic:       "/messages",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		format := FormatChatCompletions
		for candidate, path := range paths {
			if r.URL.Path == path {
				format = candidate
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		for _, frame := range parityChunks(format) {
			_, _ = w.Write([]byte(frame))
			flusher.Flush()
			time.Sleep(2 * time.Millisecond)
		}
	}))
	defer server.Close()

	results := make(map[Format][]Event, len(formats))
	for _, format := range formats {
		client, err := New(Options{
			Format: format, Endpoint: server.URL + paths[format], Model: "mock-model",
			APIKey: "test-key", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", format, err)
		}
		stream, err := client.Stream(context.Background(), Request{
			Messages:  []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
			Tools:     []Tool{addTool()},
			MaxTokens: new(uint64(4096)),
		})
		if err != nil {
			t.Fatalf("%s: Stream: %v", format, err)
		}
		events, err := collectStream(t, stream)
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		results[format] = events
	}
	want := parityEvents()
	for _, format := range formats {
		t.Logf("%s 事件序列：%+v", format, results[format])
		if !reflect.DeepEqual(results[format], want) {
			t.Fatalf("%s 事件序列与协议无关期望不一致：%+v", format, results[format])
		}
	}
	if len(results[FormatChatCompletions]) != len(results[FormatResponses]) ||
		!reflect.DeepEqual(results[FormatChatCompletions], results[FormatAnthropic]) {
		t.Fatalf("三协议事件序列不相同")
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
