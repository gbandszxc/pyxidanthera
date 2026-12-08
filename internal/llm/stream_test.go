package llm

import (
	"reflect"
	"strings"
	"testing"
)

const chatToolStream = `data: {"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]},"finish_reason":null}]}

data: {"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"2,\"b\":3}"}}]},"finish_reason":null}]}

data: {"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`

const chatTextStream = `data: {"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"2 + 3 = 5"},"finish_reason":null}]}

data: {"id":"chatcmpl-mock","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`

const anthropicToolStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"add","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":2,"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"b\":3}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`

const anthropicTextStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"2 + 3 = 5"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`

const responsesToolStream = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":""}}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","output_index":0,"sequence_number":2,"delta":"{\"a\":2,"}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","output_index":0,"sequence_number":3,"delta":"\"b\":3}"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"sequence_number":4,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}}

event: response.completed
data: {"type":"response.completed","sequence_number":5,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add","arguments":"{\"a\":2,\"b\":3}","status":"completed"}],"tools":[]}}

`

const responsesTextStream = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"in_progress","model":"mock-model","output":[],"tools":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"sequence_number":2,"delta":"2 + 3 = 5"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"sequence_number":3,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"2 + 3 = 5"}]}}

event: response.completed
data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_mock","object":"response","created_at":0,"status":"completed","model":"mock-model","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"2 + 3 = 5"}]}],"tools":[]}}

`

func TestChatStreamToolCallMerge(t *testing.T) {
	for _, size := range []int{1, 5, 4096} {
		events, err := decodeSSEChunked(t, FormatChatCompletions, chatToolStream, size)
		if err != nil {
			t.Fatalf("size=%d: %v", size, err)
		}
		want := []Event{
			{Kind: EventToolCallStart, Index: 0, ToolID: "call_1", ToolName: "add"},
			{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `{"a":`},
			{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `2,"b":3}`},
			{Kind: EventToolCallStop, Index: 0, ToolID: "call_1", ToolName: "add", Args: `{"a":2,"b":3}`},
			{Kind: EventDone, StopReason: StopToolUse},
		}
		if len(events) != len(want) {
			t.Fatalf("size=%d: 事件数 = %d, want %d: %+v", size, len(events), len(want), events)
		}
		for index := range want {
			if !reflect.DeepEqual(events[index], want[index]) {
				t.Fatalf("size=%d: 事件 %d = %+v, want %+v", size, index, events[index], want[index])
			}
		}
	}
}

func TestAnthropicStreamToolCallMerge(t *testing.T) {
	events, err := decodeSSEChunked(t, FormatAnthropic, anthropicToolStream, 1)
	if err != nil {
		t.Fatalf("%v", err)
	}
	want := []Event{
		{Kind: EventToolCallStart, Index: 0, ToolID: "call_1", ToolName: "add"},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `{"a":2,`},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `"b":3}`},
		{Kind: EventToolCallStop, Index: 0, ToolID: "call_1", ToolName: "add", Args: `{"a":2,"b":3}`},
		{Kind: EventUsage, Usage: Usage{Input: 3, Output: 5, Total: 8}},
		{Kind: EventDone, StopReason: StopToolUse},
	}
	assertEvents(t, events, want)
}

func TestResponsesStreamToolCallMerge(t *testing.T) {
	events, err := decodeSSEChunked(t, FormatResponses, responsesToolStream, 3)
	if err != nil {
		t.Fatalf("%v", err)
	}
	want := []Event{
		{Kind: EventToolCallStart, Index: 0, ToolID: "call_1", ToolName: "add"},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `{"a":2,`},
		{Kind: EventToolCallDelta, Index: 0, ArgsDelta: `"b":3}`},
		{Kind: EventToolCallStop, Index: 0, ToolID: "call_1", ToolName: "add", Args: `{"a":2,"b":3}`},
		{Kind: EventDone, StopReason: StopToolUse},
	}
	assertEvents(t, events, want)
}

func TestTextStreamsAcrossProtocols(t *testing.T) {
	cases := []struct {
		format Format
		body   string
		want   []Event
	}{
		{
			FormatChatCompletions,
			chatTextStream,
			[]Event{
				{Kind: EventTextDelta, Text: "2 + 3 = 5"},
				{Kind: EventDone, StopReason: StopEnd},
			},
		},
		{
			FormatAnthropic,
			anthropicTextStream,
			[]Event{
				{Kind: EventTextDelta, Text: "2 + 3 = 5"},
				{Kind: EventUsage, Usage: Usage{Input: 3, Output: 5, Total: 8}},
				{Kind: EventDone, StopReason: StopEnd},
			},
		},
		{
			FormatResponses,
			responsesTextStream,
			[]Event{
				{Kind: EventTextDelta, Text: "2 + 3 = 5"},
				{Kind: EventDone, StopReason: StopEnd},
			},
		},
	}
	for _, testcase := range cases {
		events, err := decodeSSEChunked(t, testcase.format, testcase.body, 1)
		if err != nil {
			t.Fatalf("%s: %v", testcase.format, err)
		}
		assertEvents(t, events, testcase.want)
	}
}

func TestChatStreamUTF8AcrossChunks(t *testing.T) {
	body := `data: {"choices":[{"index":0,"delta":{"content":"你好，世界"},"finish_reason":null}]}` + "\n\n" +
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	events, err := decodeSSEChunked(t, FormatChatCompletions, body, 1)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(events) != 2 || events[0].Text != "你好，世界" || events[1].StopReason != StopEnd {
		t.Fatalf("跨字节块 UTF-8 解析不符：%+v", events)
	}
}

func TestStreamEarlyEndReportsTruncation(t *testing.T) {
	body := `data: {"choices":[{"index":0,"delta":{"content":"半截"},"finish_reason":null}]}` + "\n\n"
	_, err := decodeSSEChunked(t, FormatChatCompletions, body, 1)
	if err != ErrStreamTruncated {
		t.Fatalf("提前结束应报 ErrStreamTruncated，got %v", err)
	}
}

func TestChatStreamInBandError(t *testing.T) {
	body := `data: {"error":{"code":"1301","message":"审核失败 secret-key","api_key":"secret-key"}}` + "\n\n"
	_, err := decodeSSEChunked(t, FormatChatCompletions, body, 1)
	structured, ok := err.(*Error)
	if !ok {
		t.Fatalf("流内错误不是 *Error：%v", err)
	}
	if structured.Code != "1301" {
		t.Fatalf("错误码丢失：%+v", structured)
	}
	if strings.Contains(err.Error(), "secret-key") || strings.Contains(structured.Body, "secret-key") {
		t.Fatalf("流内错误泄漏凭据：%v", err)
	}
}

func TestAnthropicStreamThinkingIsSeparate(t *testing.T) {
	body := `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":2,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先算加法"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"答案是 5"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}

event: message_stop
data: {"type":"message_stop"}

`
	events, err := decodeSSEChunked(t, FormatAnthropic, body, 2)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var text, reasoning string
	for _, event := range events {
		if event.Kind == EventTextDelta {
			text += event.Text
		}
		if event.Kind == EventReasoningDelta {
			reasoning += event.Text
		}
	}
	if text != "答案是 5" || reasoning != "先算加法" {
		t.Fatalf("思考与正文未分离：text=%q reasoning=%q", text, reasoning)
	}
}

func decodeSSEChunked(t *testing.T, format Format, body string, size int) ([]Event, error) {
	t.Helper()
	decoder := newWireDecoder(format, "secret-key")
	return decodeSSEWith(t, decoder, newSSEReader(&byteChunkReader{data: []byte(body), size: size}))
}

func assertEvents(t *testing.T, events, want []Event) {
	t.Helper()
	if len(events) != len(want) {
		t.Fatalf("事件数 = %d, want %d: %+v", len(events), len(want), events)
	}
	for index := range want {
		if !reflect.DeepEqual(events[index], want[index]) {
			t.Fatalf("事件 %d = %+v, want %+v", index, events[index], want[index])
		}
	}
}
