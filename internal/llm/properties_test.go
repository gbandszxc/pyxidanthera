package llm

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// 在穷举完整帧前缀的同时变换字节分片。没有协议结束信号时，不发布部分回放项。
func TestStreamPrefixes(t *testing.T) {
	for _, sample := range []struct {
		format Format
		body   string
	}{
		{FormatChatCompletions, chatTextStream}, {FormatChatCompletions, chatToolStream},
		{FormatAnthropic, anthropicTextStream}, {FormatAnthropic, anthropicRichStream},
		{FormatResponses, responsesTextStream}, {FormatResponses, reasoningReplayStream},
	} {
		frames := strings.Split(strings.TrimSpace(sample.body), "\n\n")
		terminal := len(frames)
		// Chat 的 finish_reason 与 Anthropic 的 stop_reason 都早于最后一帧。
		if sample.format == FormatChatCompletions || sample.format == FormatAnthropic {
			terminal--
		}
		for n := 0; n <= len(frames); n++ {
			payload := strings.Join(frames[:n], "\n\n") + "\n\n"
			decoder := newWireDecoder(sample.format, "")
			events, err := decodeSSEWith(t, decoder, newSSEReader(&byteChunkReader{data: []byte(payload), size: 1 + n%17}))
			done := 0
			for _, event := range events {
				if event.Kind == EventDone {
					done++
				}
			}
			if n < terminal {
				if err != ErrStreamTruncated || done != 0 || len(decoder.outputItems()) != 0 {
					t.Fatalf("%s 的前 %d 帧错误地完成，%v", sample.format, n, err)
				}
			} else if err != nil || done != 1 {
				t.Fatalf("%s 的前 %d 帧缺少唯一结束事件，%v", sample.format, n, err)
			}
		}
	}
}

func FuzzStreamPartitions(f *testing.F) {
	for i := range 3 {
		f.Add(uint8(i), uint16(1), true)
		f.Add(uint8(i), uint16(37), false)
	}
	f.Fuzz(func(t *testing.T, which uint8, width uint16, crlf bool) {
		sample := []struct {
			format Format
			body   string
			items  int
		}{
			{FormatChatCompletions, chatToolStream, 0},
			{FormatAnthropic, anthropicRichStream, 4},
			{FormatResponses, reasoningReplayStream, 2},
		}[which%3]
		decode := func(body string, size int) ([]Event, []map[string]any) {
			d := newWireDecoder(sample.format, "")
			events, err := decodeSSEWith(t, d, newSSEReader(&byteChunkReader{data: []byte(body), size: size}))
			if err != nil {
				t.Fatal(err)
			}
			var items []map[string]any
			for _, item := range d.outputItems() {
				items = append(items, rawObject(item))
			}
			return events, items
		}
		want, reference := decode(sample.body, len(sample.body))
		payload := sample.body
		if crlf {
			payload = strings.ReplaceAll(payload, "\n", "\r\n")
		}
		got, items := decode(payload, 1+int(width)%len(payload))
		if len(items) != sample.items || !reflect.DeepEqual(items, reference) || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s 分片改变工具、推理或结束事件", sample.format)
		}
	})
}

// Reflection 要求每条助手消息都带推理字段，包括空推理与工具调用。
func FuzzChatReasoningHistory(f *testing.F) {
	f.Add("", "", false)
	f.Add("仅推理", "", false)
	f.Add("", "", true)
	f.Add("推理", "回答", true)
	f.Fuzz(func(t *testing.T, reasoning, content string, withTool bool) {
		if len(reasoning)+len(content) > 8192 || !utf8.ValidString(reasoning) || !utf8.ValidString(content) {
			t.Skip()
		}
		assistant := Message{Role: RoleAssistant, Text: content, Reasoning: reasoning}
		if withTool {
			assistant.ToolCalls = []ToolCall{{ID: "call_1", Name: "add", Arguments: "{}"}}
		}
		for _, field := range []string{"", "reasoning_content", "reasoning"} {
			req := Request{ReasoningField: field, Messages: []Message{{Role: RoleUser, Text: "q"}, assistant}}
			for _, model := range []string{"commandcode/reflection/mock", "ordinary"} {
				body := encodedBody(t, FormatChatCompletions, model, req)
				messages := asArray(body["messages"])
				required := model != "ordinary"
				sendReasoning := required || field != "" && reasoning != ""
				if content == "" && !withTool && (!sendReasoning || reasoning == "") {
					if len(messages) != 1 {
						t.Fatal("不应下发完全空白的助手消息")
					}
					continue
				}
				if len(messages) != 2 {
					t.Fatal("助手消息丢失")
				}
				key := field
				if key == "" {
					key = "reasoning_content"
				}
				v, ok := asObject(messages[1])[key]
				if ok != sendReasoning || ok && v != reasoning {
					t.Fatal("推理回放与模型约定不符")
				}
				if _, ok := asObject(messages[0])[key]; ok {
					t.Fatal("用户消息带入推理")
				}
			}
		}
	})
}
