package llm

import (
	"encoding/json/jsontext"
	"strings"
)

// anthropicDecoder 解析 Anthropic Messages 的 SSE 事件（message_start /
// content_block_* / message_delta / message_stop / ping / error）。
//
// 除协议无关事件外，它按 content block 原样捕获 provider 项（thinking /
// redacted_thinking / text / tool_use），供下一轮 assistant 消息原样回放：
// Anthropic 要求把带签名的思考块与其签名一并回传，而签名在流里**分片到达**，
// 因此逐块累积拼接而非逐帧覆盖（Rig anthropic/streaming.rs:386-418）。
type anthropicDecoder struct {
	key        string
	calls      callTracker
	usage      Usage
	hasUsage   bool
	stopReason string
	completed  bool
	open       map[int]*anthropicBlock
	items      []jsontext.Value
}

// anthropicBlock 是一个 content block 的累积状态。
type anthropicBlock struct {
	kind      string
	id        string
	name      string
	started   bool
	text      strings.Builder
	thinking  strings.Builder
	signature strings.Builder
	data      strings.Builder
	input     strings.Builder
}

func (d *anthropicDecoder) terminal() bool { return d.completed }

// outputItems 返回每个完整 content block 的原样 JSON（按块序）。协议未正常
// 结束时返回 nil（Rig 对截断的轮次不保留 provider item）。
func (d *anthropicDecoder) outputItems() []jsontext.Value {
	if !d.completed {
		return nil
	}
	return d.items
}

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
		if block == nil {
			break
		}
		state := d.beginBlock(index)
		state.kind, _ = stringAt(block, "type")
		switch state.kind {
		case "tool_use":
			state.id, _ = stringAt(block, "id")
			state.name, _ = stringAt(block, "name")
			d.calls.start(index, state.id, state.name, &events)
			if input := objectAt(block, "input"); input != nil && len(input) > 0 {
				if raw := rawJSON(input); raw != nil {
					state.input.Write(raw)
				}
			}
		case "text":
			if text, ok := stringAt(block, "text"); ok && text != "" {
				state.text.WriteString(text)
				events = append(events, Event{Kind: EventTextDelta, Text: text})
			}
		case "thinking":
			if thinking, ok := stringAt(block, "thinking"); ok && thinking != "" {
				state.thinking.WriteString(thinking)
				events = append(events, Event{Kind: EventReasoningDelta, Text: thinking})
			}
		case "redacted_thinking":
			state.data.WriteString(redactedData(block))
		}
	case "content_block_delta":
		index := intAt(object, "index", 0)
		delta := objectAt(object, "delta")
		if delta == nil {
			break
		}
		state := d.open[index]
		deltaType, _ := stringAt(delta, "type")
		switch deltaType {
		case "text_delta":
			if text, ok := stringAt(delta, "text"); ok && text != "" {
				if state != nil {
					state.text.WriteString(text)
				}
				events = append(events, Event{Kind: EventTextDelta, Text: text})
			}
		case "thinking_delta":
			if thinking, ok := stringAt(delta, "thinking"); ok && thinking != "" {
				if state != nil {
					state.thinking.WriteString(thinking)
				}
				events = append(events, Event{Kind: EventReasoningDelta, Text: thinking})
			}
		case "signature_delta":
			if piece, ok := stringAt(delta, "signature"); ok && piece != "" {
				accumulated := piece
				if state != nil {
					state.signature.WriteString(piece)
					accumulated = state.signature.String()
				}
				// 签名分片累积：事件携带截至当前的完整签名，调用方可直接覆盖。
				events = append(events, Event{Kind: EventReasoningSignature, Text: accumulated})
			}
		case "input_json_delta":
			if partial, ok := stringAt(delta, "partial_json"); ok && partial != "" {
				if state != nil {
					state.input.WriteString(partial)
				}
				d.calls.appendArgs(index, partial, &events)
			}
		}
	case "content_block_stop":
		d.stopBlock(intAt(object, "index", 0), &events)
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

func (d *anthropicDecoder) beginBlock(index int) *anthropicBlock {
	if d.open == nil {
		d.open = make(map[int]*anthropicBlock)
	}
	state := d.open[index]
	if state == nil {
		state = &anthropicBlock{}
		d.open[index] = state
	}
	return state
}

// stopBlock 结束一个 block：按 Rig 的保留规则（文本非空白、thinking 有签名、
// redacted 有 data、tool_use 的 input 是对象）决定是否输出 provider 项。
func (d *anthropicDecoder) stopBlock(index int, events *[]Event) {
	state := d.open[index]
	d.calls.finish(index, "", events)
	if state == nil {
		return
	}
	delete(d.open, index)
	item, keep := state.item()
	if !keep {
		return
	}
	if raw := rawJSON(item); raw != nil {
		d.items = append(d.items, raw)
	}
}

// item 把累积状态还原为原始块 JSON；keep 报告 Rig 是否保留该块的 provider 项。
func (b *anthropicBlock) item() (map[string]any, bool) {
	switch b.kind {
	case "text":
		text := b.text.String()
		if strings.TrimSpace(text) == "" {
			return nil, false
		}
		return map[string]any{"type": "text", "text": text}, true
	case "thinking":
		signature := b.signature.String()
		thinking := b.thinking.String()
		if thinking == "" && signature == "" {
			return nil, false
		}
		if signature == "" {
			// 无签名 thinking 在官方方言下不保留 provider 项；Rig 回放时按
			// Rebuild 规则发成普通 text 块（pi 的规则）。这里直接在 item 层
			// 归一到「可原样回放」的形态，调用方无需再区分。
			return map[string]any{"type": "text", "text": thinking}, true
		}
		return map[string]any{"type": "thinking", "thinking": thinking, "signature": signature}, true
	case "redacted_thinking":
		data := b.data.String()
		if data == "" {
			return nil, false
		}
		return map[string]any{"type": "redacted_thinking", "data": data}, true
	case "tool_use":
		input := map[string]any{}
		if raw := strings.TrimSpace(b.input.String()); raw != "" {
			parsed := asObject(parseJSONValue([]byte(raw)))
			if parsed == nil {
				// input 不是 JSON 对象：Rig 让该调用不保留 provider 项。
				return nil, false
			}
			input = parsed
		}
		return map[string]any{"type": "tool_use", "id": b.id, "name": b.name, "input": input}, true
	default:
		return nil, false
	}
}

// redactedData 读取 redacted_thinking 块的 data。该字段是 Anthropic 的 opaque
// 密文，计数器只在事件层做文本拼接；非字符串形态按原值序列化后原样回放，
// 保证回传数据与收到的字节一致。
func redactedData(block map[string]any) string {
	value, present := block["data"]
	if !present || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	if raw := rawJSON(value); raw != nil {
		return string(raw)
	}
	return ""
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
	// 没有 content_block_stop 的残块不输出：Rig 只保留已完成的块。
	if d.hasUsage {
		events = append(events, usageEvent(d.usage))
	}
	events = append(events, doneEvent(anthropicStopReason(d.stopReason)))
	d.completed = true
	return events, nil
}
