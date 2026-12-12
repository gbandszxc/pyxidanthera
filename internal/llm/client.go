package llm

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"sync/atomic"
)

// Complete 发送一次非流式请求并解码完整响应。
func (c *Client) Complete(ctx context.Context, req Request) (*Response, error) {
	body, err := encodeRequestBody(c.format, c.model, req, false)
	if err != nil {
		return nil, err
	}
	response, cancel, err := c.post(ctx, body, false)
	if err != nil {
		return nil, err
	}
	watchdog := NewIdleReader(response.Body, c.idleTimeout, cancel)
	defer watchdog.Close()
	data, err := io.ReadAll(watchdog)
	if err != nil {
		return nil, readError(ctx, err, c.apiKey)
	}
	return decodeResponse(c.format, data, c.apiKey)
}

// Stream 发送一次流式请求并返回拉取式事件流；调用方必须 Close。
func (c *Client) Stream(ctx context.Context, req Request) (*Stream, error) {
	body, err := encodeRequestBody(c.format, c.model, req, true)
	if err != nil {
		return nil, err
	}
	response, cancel, err := c.post(ctx, body, true)
	if err != nil {
		return nil, err
	}
	watchdog := NewIdleReader(response.Body, c.idleTimeout, cancel)
	decoder := newWireDecoder(c.format, c.apiKey)
	return &Stream{
		ctx:      ctx,
		watchdog: watchdog,
		sse:      newSSEReader(watchdog),
		decoder:  decoder,
		key:      c.apiKey,
	}, nil
}

// Stream 是协议无关的拉取式事件流。Next 在收到 Done 事件后返回 io.EOF；
// 协议错误、流内服务端错误与看门狗超时都以 *Error 返回。一个 Stream 只允许
// 单个 goroutine 消费。
type Stream struct {
	ctx      context.Context
	watchdog *IdleReader
	sse      *sseReader
	decoder  wireDecoder
	key      string

	pending []Event
	err     error
	done    atomic.Bool
}

// Next 返回下一个事件；io.EOF 表示正常结束。
func (s *Stream) Next() (Event, error) {
	for len(s.pending) == 0 {
		if s.done.Load() {
			if s.err != nil {
				return Event{}, s.err
			}
			return Event{}, io.EOF
		}
		frame, err := s.sse.next()
		if err != nil && err != io.EOF {
			s.err = readError(s.ctx, err, s.key)
		} else if err == nil {
			s.pending, s.err = s.decoder.decode(frame)
			if s.err == nil && !s.decoder.terminal() {
				continue
			}
		}
		if s.err == nil {
			tail, finalErr := s.decoder.finalize()
			s.pending = append(s.pending, tail...)
			s.err = finalErr
		}
		_ = s.Close()
	}
	event := s.pending[0]
	s.pending = s.pending[1:]
	return event, nil
}

// OutputItems 返回本轮原始输出项（仅 Responses 协议；流正常结束后可用）。
// 调用方可在收到 Done 事件或 Next 返回 io.EOF 后取用；提前断流时为空。
func (s *Stream) OutputItems() []jsontext.Value {
	return s.decoder.outputItems()
}

// Close 关闭响应体、取消请求并释放连接；可重复调用。
func (s *Stream) Close() error {
	s.done.Store(true)
	return s.watchdog.Close()
}
