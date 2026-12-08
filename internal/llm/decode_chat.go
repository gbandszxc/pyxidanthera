package llm

import (
	"encoding/json/jsontext"
	"strings"
)

// chatDecoder 解析 Chat Completions 的 `chat.completion.chunk` 流。
type chatDecoder struct {
	key          string
	calls        callTracker
	usage        Usage
	hasUsage     bool
	finishReason string
	done         bool
}

func (d *chatDecoder) terminal() bool { return d.done }

func (d *chatDecoder) outputItems() []jsontext.Value { return nil }

func (d *chatDecoder) decode(frame sseFrame) ([]Event, error) {
	data := strings.TrimSpace(frame.data)
	if data == "[DONE]" {
		d.done = true
		return nil, nil
	}
	if data == "" {
		return nil, nil
	}
	payload := parseJSONValue([]byte(data))
	object := asObject(payload)
	if object == nil {
		// 解析不了的载荷忽略：部分网关在流里插保活文本。
		return nil, nil
	}
	if errValue, present := object["error"]; present && errValue != nil {
		return nil, streamError(errValue, d.key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	}
	var events []Event
	if usage, ok := object["usage"].(map[string]any); ok {
		d.mergeUsage(usage)
	}
	choices := arrayAt(object, "choices")
	if len(choices) > 0 {
		choice := asObject(choices[0])
		if choice != nil {
			if delta := objectAt(choice, "delta"); delta != nil {
				d.decodeDelta(delta, &events)
			}
			if reason, ok := stringAt(choice, "finish_reason"); ok && reason != "" {
				d.finishReason = reason
			}
		}
	}
	return events, nil
}

func (d *chatDecoder) decodeDelta(delta map[string]any, events *[]Event) {
	if text, ok := stringAt(delta, "content"); ok && text != "" {
		*events = append(*events, Event{Kind: EventTextDelta, Text: text})
	}
	reasoning := ""
	if value, ok := stringAt(delta, "reasoning_content"); ok && value != "" {
		reasoning = value
	} else if value, ok := stringAt(delta, "reasoning"); ok && value != "" {
		reasoning = value
	}
	if reasoning != "" {
		*events = append(*events, Event{Kind: EventReasoningDelta, Text: reasoning})
	}
	for _, rawCall := range arrayAt(delta, "tool_calls") {
		call := asObject(rawCall)
		if call == nil {
			continue
		}
		index := intAt(call, "index", 0)
		id, _ := stringAt(call, "id")
		wire := objectAt(call, "function")
		name, _ := stringAt(wire, "name")
		d.calls.start(index, id, name, events)
		if arguments, ok := stringAt(wire, "arguments"); ok && arguments != "" {
			d.calls.appendArgs(index, arguments, events)
		}
	}
}

func (d *chatDecoder) mergeUsage(usage map[string]any) {
	prompt, okPrompt := looseUint(usage["prompt_tokens"])
	completion, okCompletion := looseUint(usage["completion_tokens"])
	if !okPrompt || !okCompletion {
		return
	}
	d.usage.mergeMax(Usage{Input: prompt, Output: completion})
	d.hasUsage = true
}

func (d *chatDecoder) finalize() ([]Event, error) {
	if !d.done && d.finishReason == "" {
		return nil, ErrStreamTruncated
	}
	var events []Event
	d.calls.finishAll(&events)
	if d.hasUsage {
		events = append(events, usageEvent(d.usage))
	}
	events = append(events, doneEvent(chatStopReason(d.finishReason)))
	d.done = true
	return events, nil
}
