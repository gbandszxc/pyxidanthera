package llm

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
)

// ErrStreamTruncated 表示 SSE 在协议完成信号之前结束：连接被中断、网关断流
// 或服务端没有下发终态帧。归类为 UnknownOutcome，重放前需要保留现场。
var ErrStreamTruncated = errors.New("llm: 流在完成信号前结束")

// wireDecoder 把一个 SSE 帧翻译成协议无关事件。
type wireDecoder interface {
	// decode 处理一帧；返回本次产生的事件。
	decode(frame sseFrame) ([]Event, error)
	// terminal 报告是否已收到协议完成信号（[DONE] / message_stop /
	// response.completed 等）。
	terminal() bool
	// finalize 在流结束时收尾：输出工具调用结束、usage 与 Done；没有完成
	// 信号时返回 ErrStreamTruncated。
	finalize() ([]Event, error)
	// outputItems 返回本轮原始输出项（仅 Responses 有；流提前结束时为空）。
	outputItems() []jsontext.Value
}

func newWireDecoder(format Format, key string) wireDecoder {
	switch format {
	case FormatChatCompletions:
		return &chatDecoder{key: key}
	case FormatResponses:
		return &responsesDecoder{key: key}
	case FormatAnthropic:
		return &anthropicDecoder{key: key}
	default:
		return &chatDecoder{key: key}
	}
}

// openCall 是一个正在流式累积的工具调用。
type openCall struct {
	id      string
	name    string
	args    strings.Builder
	started bool
	closed  bool
}

// callTracker 按协议序号（Chat tool_calls.index / Anthropic content block
// index / Responses output_index）累积工具调用分片，并把事件里的 Index 归一
// 为「流内第几个工具调用」（从 0 递增），让三协议产出相同的事件序列。
type callTracker struct {
	calls    map[int]*openCall
	order    []int
	ordinals map[int]int
	next     int
}

func (t *callTracker) ordinal(index int) int {
	if t.ordinals == nil {
		t.ordinals = make(map[int]int)
	}
	ordinal, present := t.ordinals[index]
	if !present {
		ordinal = t.next
		t.next++
		t.ordinals[index] = ordinal
	}
	return ordinal
}

func (t *callTracker) get(index int) *openCall {
	if t.calls == nil {
		t.calls = make(map[int]*openCall)
	}
	call := t.calls[index]
	if call == nil {
		call = &openCall{}
		t.calls[index] = call
		t.order = append(t.order, index)
	}
	return call
}

func (t *callTracker) has(index int) bool {
	_, present := t.calls[index]
	return present
}

// start 首次看到某个序号时登记调用；一旦拿到 id/name 就发出 Start 事件。
func (t *callTracker) start(index int, id, name string, out *[]Event) *openCall {
	call := t.get(index)
	if id != "" && call.id == "" {
		call.id = id
	}
	if name != "" && call.name == "" {
		call.name = name
	}
	t.emitStart(call, index, out)
	return call
}

func (t *callTracker) emitStart(call *openCall, index int, out *[]Event) {
	if call.started || call.id == "" && call.name == "" {
		return
	}
	call.started = true
	*out = append(*out, Event{
		Kind:     EventToolCallStart,
		Index:    t.ordinal(index),
		ToolID:   call.id,
		ToolName: call.name,
	})
}

// appendArgs 追加一段参数 JSON 并发出增量事件；序号尚未 Start 时先补 Start。
func (t *callTracker) appendArgs(index int, delta string, out *[]Event) *openCall {
	call := t.get(index)
	call.args.WriteString(delta)
	if !call.started {
		call.started = true
		*out = append(*out, Event{
			Kind:     EventToolCallStart,
			Index:    t.ordinal(index),
			ToolID:   call.id,
			ToolName: call.name,
		})
	}
	*out = append(*out, Event{Kind: EventToolCallDelta, Index: t.ordinal(index), ArgsDelta: delta})
	return call
}

// finish 结束一个调用；完整参数来自累积值（或调用方给出的 authoritative）。
func (t *callTracker) finish(index int, authoritative string, out *[]Event) {
	call := t.calls[index]
	if call == nil {
		return
	}
	if !call.started {
		call.started = true
		*out = append(*out, Event{
			Kind:     EventToolCallStart,
			Index:    t.ordinal(index),
			ToolID:   call.id,
			ToolName: call.name,
		})
	}
	args := call.args.String()
	if args == "" && authoritative != "" {
		args = authoritative
	}
	*out = append(*out, Event{
		Kind:     EventToolCallStop,
		Index:    t.ordinal(index),
		ToolID:   call.id,
		ToolName: call.name,
		Args:     args,
	})
	call.closed = true
	delete(t.calls, index)
}

// finishAll 收尾仍打开的调用（Chat 没有逐调用结束帧）。
func (t *callTracker) finishAll(out *[]Event) {
	for _, index := range t.order {
		t.finish(index, "", out)
	}
	t.order = t.order[:0]
}

func (t *callTracker) count() int { return len(t.order) }

// usageEvent 把累积用量包装成事件。
func usageEvent(usage Usage) Event {
	return Event{Kind: EventUsage, Usage: usage.WithTotal()}
}

// doneEvent 构造结束事件。
func doneEvent(reason StopReason) Event {
	return Event{Kind: EventDone, StopReason: reason}
}

func chatStopReason(reason string) StopReason {
	switch reason {
	case "stop", "":
		return StopEnd
	case "tool_calls", "function_call":
		return StopToolUse
	case "length":
		return StopLength
	case "content_filter":
		return StopContentFilter
	default:
		return StopOther
	}
}

// anthropicStopReason 按 Rig 的 finish_of 映射停止原因
// （anthropic/streaming.rs:133-155）：`pause_turn` 是服务端工具循环到达上限、
// 该轮应原样重放以续跑，归 Stop；`model_context_window_exceeded` 与
// `max_tokens` 同属输出被截断，归 Length（缩块 / 压缩恢复）。
func anthropicStopReason(reason string) StopReason {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn", "":
		return StopEnd
	case "tool_use":
		return StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		return StopLength
	case "refusal":
		return StopContentFilter
	default:
		return StopOther
	}
}
