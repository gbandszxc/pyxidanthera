package llm

import "encoding/json/jsontext"

// responsesDecoder 解析 OpenAI Responses 的 `response.*` 流事件。
type responsesDecoder struct {
	key        string
	calls      callTracker
	byID       map[string]*openCall // 稀疏 output_index 与终态数组下标可能不同，按 call_id 关联。
	sawCall    bool
	usage      Usage
	hasUsage   bool
	stopReason StopReason
	completed  bool
	// items 是已结束（output_item.done / 终态 output）的原始输出项，按输出
	// 顺序；itemIndex 按 id 去重并允许终态回填 encrypted_content。
	items     []jsontext.Value
	itemIndex map[string]int
}

func (d *responsesDecoder) terminal() bool { return d.completed }

// outputItems 只在协议正常结束时返回原始输出项：Rig 对提前截断的流不保留
// provider item，这里保持一致。
func (d *responsesDecoder) outputItems() []jsontext.Value {
	if !d.completed {
		return nil
	}
	return d.items
}

func (d *responsesDecoder) decode(frame sseFrame) ([]Event, error) {
	kind, object, err := frame.payload(d.key, &d.completed)
	if object == nil {
		return nil, err
	}
	var events []Event
	switch kind {
	case "response.created", "response.in_progress":
		// 元信息。
	case "response.output_item.added", "response.output_item.done":
		d.outputItem(intAt(object, "output_index", 0), objectAt(object, "item"), kind == "response.output_item.done", &events)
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
			d.calls.get(index).appendArgs(delta, &events)
			d.sawCall = true
		}
	case "response.function_call_arguments.done":
		index := intAt(object, "output_index", 0)
		if args, ok := stringAt(object, "arguments"); ok && args != "" {
			if call := d.calls.get(index); !call.closed {
				call.final = args
			}
		}
	case "response.completed":
		d.readResponseUsage(object)
		for i, raw := range arrayAt(objectAt(object, "response"), "output") {
			d.outputItem(i, asObject(raw), true, &events)
		}
		d.stopReason = StopEnd
		if d.sawCall {
			d.stopReason = StopToolUse
		}
		d.completed = true
	case "response.incomplete":
		d.readResponseUsage(object)
		for _, raw := range arrayAt(objectAt(object, "response"), "output") {
			d.recordItem(asObject(raw))
		}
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

// recordItem 记录一个原始输出项；同 id 的项原位更新（终态回填密文）。
func (d *responsesDecoder) recordItem(item map[string]any) {
	if item == nil {
		return
	}
	raw := rawJSON(item)
	if raw == nil {
		return
	}
	if id, ok := stringAt(item, "id"); ok && id != "" {
		if d.itemIndex == nil {
			d.itemIndex = make(map[string]int)
		}
		if position, present := d.itemIndex[id]; present {
			d.items[position] = raw
			return
		}
		d.itemIndex[id] = len(d.items)
	}
	d.items = append(d.items, raw)
}

// outputItem 接受增量项和完整终态。调用只结束一次，回放沿用已执行的参数。
func (d *responsesDecoder) outputItem(index int, item map[string]any, done bool, events *[]Event) {
	if item["type"] != "function_call" {
		if done {
			d.recordItem(item)
		}
		return
	}
	id, _ := stringAt(item, "call_id")
	if id == "" {
		id, _ = stringAt(item, "id")
	}
	call := d.byID[id]
	if call == nil {
		call = d.calls.get(index)
		if id != "" {
			if call.id != "" && call.id != id {
				// 终态才出现的独立调用不能复用其他增量的参数。
				call = d.calls.add()
			}
			if d.byID == nil {
				d.byID = make(map[string]*openCall)
			}
			d.byID[id] = call
		}
	}
	name, _ := stringAt(item, "name")
	call.start(id, name, events)
	if call.closed {
		return
	}
	d.sawCall = true
	args, _ := stringAt(item, "arguments")
	if !done {
		if args != "" {
			call.appendArgs(args, events)
		}
		return
	}
	if args != "" {
		call.final = args
	}
	call.finish(events)
	item["arguments"] = call.final
	d.recordItem(item)
}
