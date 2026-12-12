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
	// outputItems 返回本轮原始输出项（Responses / Anthropic；流提前结束时为空）。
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

// 一个协议序号在一轮中只分配一次连续序号，结束后保留标记以忽略重复帧。
type openCall struct {
	index           int
	id, name        string
	args            strings.Builder
	final           string
	started, closed bool
}

type callTracker struct {
	calls map[int]*openCall
	order []*openCall
}

func (t *callTracker) get(index int) *openCall {
	if call := t.calls[index]; call != nil {
		return call
	}
	if t.calls == nil {
		t.calls = make(map[int]*openCall)
	}
	call := t.add()
	t.calls[index] = call
	return call
}

func (t *callTracker) add() *openCall {
	call := &openCall{index: len(t.order)}
	t.order = append(t.order, call)
	return call
}

func (c *openCall) emitStart(out *[]Event) {
	if c.started {
		return
	}
	c.started = true
	*out = append(*out, Event{Kind: EventToolCallStart, Index: c.index, ToolID: c.id, ToolName: c.name})
}

func (c *openCall) start(id, name string, out *[]Event) {
	if c.closed {
		return
	}
	if c.id == "" {
		c.id = id
	}
	if c.name == "" {
		c.name = name
	}
	if c.id != "" || c.name != "" {
		c.emitStart(out)
	}
}

func (c *openCall) appendArgs(delta string, out *[]Event) {
	if c.closed {
		return
	}
	c.emitStart(out)
	c.args.WriteString(delta)
	*out = append(*out, Event{Kind: EventToolCallDelta, Index: c.index, ArgsDelta: delta})
}

// 显式结束帧提供的完整参数优先，完整值同时用于执行和协议回放。
func (c *openCall) finish(out *[]Event) {
	if c == nil || c.closed {
		return
	}
	c.emitStart(out)
	if c.final == "" {
		c.final = c.args.String()
	}
	c.args.Reset()
	c.closed = true
	*out = append(*out, Event{Kind: EventToolCallStop, Index: c.index, ToolID: c.id, ToolName: c.name, Args: c.final})
}

func (t *callTracker) finishAll(out *[]Event) {
	for _, call := range t.order {
		call.finish(out)
	}
}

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
