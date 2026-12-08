package llm

import "strings"

// responsesDecoder 解析 OpenAI Responses 的 `response.*` 流事件。
type responsesDecoder struct {
	key        string
	calls      callTracker
	sawCall    bool
	usage      Usage
	hasUsage   bool
	stopReason StopReason
	completed  bool
}

func (d *responsesDecoder) terminal() bool { return d.completed }

func (d *responsesDecoder) decode(frame sseFrame) ([]Event, error) {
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
	case "response.created", "response.in_progress":
		// 元信息。
	case "response.output_item.added":
		if item := objectAt(object, "item"); item != nil {
			if kind, _ := stringAt(item, "type"); kind == "function_call" {
				index := intAt(object, "output_index", 0)
				callID, _ := stringAt(item, "call_id")
				if callID == "" {
					callID, _ = stringAt(item, "id")
				}
				name, _ := stringAt(item, "name")
				d.calls.start(index, callID, name, &events)
				d.sawCall = true
				if arguments, ok := stringAt(item, "arguments"); ok && arguments != "" {
					d.calls.appendArgs(index, arguments, &events)
				}
			}
		}
	case "response.output_text.delta", "response.refusal.delta":
		if delta, ok := stringAt(object, "delta"); ok && delta != "" {
			events = append(events, Event{Kind: EventTextDelta, Text: delta})
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if delta, ok := stringAt(object, "delta"); ok && delta != "" {
			events = append(events, Event{Kind: EventReasoningDelta, Text: delta})
		}
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		index := intAt(object, "output_index", 0)
		if delta, ok := stringAt(object, "delta"); ok && delta != "" {
			d.calls.appendArgs(index, delta, &events)
			d.sawCall = true
		}
	case "response.function_call_arguments.done":
		index := intAt(object, "output_index", 0)
		if call := d.calls.calls[index]; call != nil {
			if call.args.Len() == 0 {
				if arguments, ok := stringAt(object, "arguments"); ok && arguments != "" {
					call.args.WriteString(arguments)
				}
			}
		}
	case "response.output_item.done":
		if item := objectAt(object, "item"); item != nil {
			if itemType, _ := stringAt(item, "type"); itemType == "function_call" {
				index := intAt(object, "output_index", 0)
				callID, _ := stringAt(item, "call_id")
				if callID == "" {
					callID, _ = stringAt(item, "id")
				}
				name, _ := stringAt(item, "name")
				if call := d.calls.calls[index]; call == nil {
					d.calls.start(index, callID, name, &events)
				} else {
					if call.id == "" {
						call.id = callID
					}
					if call.name == "" {
						call.name = name
					}
				}
				d.sawCall = true
				arguments, _ := stringAt(item, "arguments")
				d.calls.finish(index, arguments, &events)
			}
		}
	case "response.completed":
		d.readResponseUsage(object)
		d.stopReason = StopEnd
		if d.sawCall {
			d.stopReason = StopToolUse
		}
		d.completed = true
	case "response.incomplete":
		d.readResponseUsage(object)
		reason := incompleteReason(object)
		if reason == "max_output_tokens" {
			d.stopReason = StopLength
		} else {
			d.stopReason = StopOther
		}
		d.completed = true
	case "response.failed":
		node := object["response"]
		if node == nil {
			node = object
		}
		return nil, streamError(node, d.key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	case "response.cancelled":
		return nil, streamError(object["response"], d.key, "模型请求被取消")
	case "error":
		node := object["error"]
		if node == nil {
			node = object
		}
		return nil, streamError(node, d.key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	}
	return events, nil
}

// incompleteReason 读取 response.incomplete 的截断原因。
func incompleteReason(object map[string]any) string {
	if details := objectAt(object, "incomplete_details"); details != nil {
		if reason, ok := stringAt(details, "reason"); ok {
			return reason
		}
	}
	if response := objectAt(object, "response"); response != nil {
		if details := objectAt(response, "incomplete_details"); details != nil {
			if reason, ok := stringAt(details, "reason"); ok {
				return reason
			}
		}
	}
	return ""
}

func (d *responsesDecoder) readResponseUsage(object map[string]any) {
	response := objectAt(object, "response")
	if response == nil {
		return
	}
	d.mergeUsage(response)
}

func (d *responsesDecoder) mergeUsage(holder map[string]any) {
	usage := objectAt(holder, "usage")
	if usage == nil {
		return
	}
	input, okInput := looseUint(usage["input_tokens"])
	output, okOutput := looseUint(usage["output_tokens"])
	if !okInput || !okOutput {
		return
	}
	d.usage.mergeMax(Usage{Input: input, Output: output})
	d.hasUsage = true
}

func (d *responsesDecoder) finalize() ([]Event, error) {
	if !d.completed {
		return nil, ErrStreamTruncated
	}
	var events []Event
	d.calls.finishAll(&events)
	if d.hasUsage {
		events = append(events, usageEvent(d.usage))
	}
	events = append(events, doneEvent(d.stopReason))
	d.completed = true
	return events, nil
}
