package llm

import (
	"encoding/json/jsontext"
	"strings"
)

// anthropicDecoder 解析 Anthropic Messages 的 SSE 事件（message_start /
// content_block_* / message_delta / message_stop / ping / error）。
type anthropicDecoder struct {
	key        string
	calls      callTracker
	usage      Usage
	hasUsage   bool
	stopReason string
	completed  bool
}

func (d *anthropicDecoder) terminal() bool { return d.completed }

func (d *anthropicDecoder) outputItems() []jsontext.Value { return nil }

func (d *anthropicDecoder) decode(frame sseFrame) ([]Event, error) {
	data := strings.TrimSpace(frame.data)
	if data == "[DONE]" {
		d.completed = true
		return nil, nil
	}
	if data == "" {
		return nil, nil
	}
	object := asObject(parseJSONValue([]byte(data)))
	if object == nil {
		return nil, nil
	}
	kind := frame.event
	if kind == "" {
		kind, _ = stringAt(object, "type")
	}
	var events []Event
	switch kind {
	case "message_start":
		if message := objectAt(object, "message"); message != nil {
			if usage, ok := message["usage"].(map[string]any); ok {
				d.mergeUsage(usage)
			}
		}
	case "content_block_start":
		index := intAt(object, "index", 0)
		block := objectAt(object, "content_block")
		if block != nil {
			blockType, _ := stringAt(block, "type")
			switch blockType {
			case "tool_use":
				id, _ := stringAt(block, "id")
				name, _ := stringAt(block, "name")
				d.calls.start(index, id, name, &events)
			case "text":
				if text, ok := stringAt(block, "text"); ok && text != "" {
					events = append(events, Event{Kind: EventTextDelta, Text: text})
				}
			case "thinking":
				if thinking, ok := stringAt(block, "thinking"); ok && thinking != "" {
					events = append(events, Event{Kind: EventReasoningDelta, Text: thinking})
				}
			}
		}
	case "content_block_delta":
		index := intAt(object, "index", 0)
		delta := objectAt(object, "delta")
		if delta == nil {
			break
		}
		deltaType, _ := stringAt(delta, "type")
		switch deltaType {
		case "text_delta":
			if text, ok := stringAt(delta, "text"); ok && text != "" {
				events = append(events, Event{Kind: EventTextDelta, Text: text})
			}
		case "thinking_delta":
			if thinking, ok := stringAt(delta, "thinking"); ok && thinking != "" {
				events = append(events, Event{Kind: EventReasoningDelta, Text: thinking})
			}
		case "signature_delta":
			if signature, ok := stringAt(delta, "signature"); ok && signature != "" {
				events = append(events, Event{Kind: EventReasoningSignature, Text: signature})
			}
		case "input_json_delta":
			if partial, ok := stringAt(delta, "partial_json"); ok && partial != "" {
				d.calls.appendArgs(index, partial, &events)
			}
		}
	case "content_block_stop":
		d.calls.finish(intAt(object, "index", 0), "", &events)
	case "message_delta":
		if usage, ok := object["usage"].(map[string]any); ok {
			d.mergeUsage(usage)
		}
		if delta := objectAt(object, "delta"); delta != nil {
			if reason, ok := stringAt(delta, "stop_reason"); ok && reason != "" {
				d.stopReason = reason
				d.completed = true
			}
		}
	case "message_stop":
		d.completed = true
	case "ping", "":
		// 保活。
	case "error":
		node := object["error"]
		if node == nil {
			node = object
		}
		return nil, streamError(node, d.key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	default:
		// 未知事件忽略（网关可能插入自定义事件）。
	}
	return events, nil
}

func (d *anthropicDecoder) mergeUsage(usage map[string]any) {
	inputTokens, hasInput := looseUint(usage["input_tokens"])
	cacheCreation, hasCacheCreation := looseUint(usage["cache_creation_input_tokens"])
	cacheRead, hasCacheRead := looseUint(usage["cache_read_input_tokens"])
	output, hasOutput := looseUint(usage["output_tokens"])
	if !hasInput && !hasCacheCreation && !hasCacheRead && !hasOutput {
		return
	}
	input := inputTokens + cacheCreation + cacheRead
	d.usage.mergeMax(Usage{Input: input, Output: output})
	d.hasUsage = true
}

func (d *anthropicDecoder) finalize() ([]Event, error) {
	if !d.completed {
		return nil, ErrStreamTruncated
	}
	var events []Event
	d.calls.finishAll(&events)
	if d.hasUsage {
		events = append(events, usageEvent(d.usage))
	}
	events = append(events, doneEvent(anthropicStopReason(d.stopReason)))
	d.completed = true
	return events, nil
}
