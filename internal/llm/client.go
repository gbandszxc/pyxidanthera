package llm

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"sync"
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
	defer cancel()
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
		cancel:   cancel,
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
	cancel   context.CancelFunc

	pending []Event
	err     error
	done    bool
	release sync.Once
}

// Next 返回下一个事件；io.EOF 表示正常结束。
func (s *Stream) Next() (Event, error) {
	for {
		if len(s.pending) > 0 {
			event := s.pending[0]
			s.pending = s.pending[1:]
			return event, nil
		}
		if s.done {
			if s.err != nil {
				return Event{}, s.err
			}
			return Event{}, io.EOF
		}
		frame, err := s.sse.next()
		if err != nil {
			if err == io.EOF {
				events, finalErr := s.decoder.finalize()
				s.pending = append(s.pending, events...)
				s.done = true
				if finalErr != nil {
					s.err = finalErr
				}
				s.releaseOnce()
				continue
			}
			s.err = readError(s.ctx, err, s.key)
			s.done = true
			s.releaseOnce()
			continue
		}
		events, decodeErr := s.decoder.decode(frame)
		s.pending = append(s.pending, events...)
		if decodeErr != nil {
			s.err = decodeErr
			s.done = true
			s.releaseOnce()
			continue
		}
		if s.decoder.terminal() {
			events, finalErr := s.decoder.finalize()
			s.pending = append(s.pending, events...)
			s.done = true
			if finalErr != nil {
				s.err = finalErr
			}
			s.releaseOnce()
		}
	}
}

// OutputItems 返回本轮原始输出项（仅 Responses 协议；流正常结束后可用）。
// 调用方可在收到 Done 事件或 Next 返回 io.EOF 后取用；提前断流时为空。
func (s *Stream) OutputItems() []jsontext.Value {
	return s.decoder.outputItems()
}

// Close 关闭响应体、取消请求并释放连接；可重复调用。
func (s *Stream) Close() error {
	s.done = true
	return s.releaseOnce()
}

func (s *Stream) releaseOnce() error {
	var err error
	s.release.Do(func() {
		err = s.watchdog.Close()
	})
	return err
}
