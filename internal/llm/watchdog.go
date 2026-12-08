package llm

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// ErrStreamIdle 是流间空闲看门狗触发时的可识别错误（ADR 0050）。判定用
// errors.Is；错误文本含 "timeout"，便于既有错误分类落 UnknownOutcome。
var ErrStreamIdle = errors.New("llm: 流空闲 timeout")

// errStreamClosed 表示流已被调用方关闭。
var errStreamClosed = errors.New("llm: 流已关闭")

// chunkResult 是后台读 goroutine 交给 Read 的一块数据或错误。
type chunkResult struct {
	data []byte
	err  error
}

// IdleReader 是可复用的流空闲看门狗包装：每次 Read 都以 idle 为上限，
// 超时即取消请求上下文并返回 ErrStreamIdle（ADR 0050）。读操作放在独立
// goroutine，保证即使底层实体不响应 context 取消（测试注入的 Doer）也能
// 按期返回。
type IdleReader struct {
	body   io.ReadCloser
	idle   time.Duration
	cancel context.CancelFunc

	chunks  chan chunkResult
	stop    chan struct{}
	closeMu sync.Once

	timer   *time.Timer
	mu      sync.Mutex
	pending []byte
	err     error
}

// NewIdleReader 包装一个响应体；cancel 必须是该请求的取消函数。
func NewIdleReader(body io.ReadCloser, idle time.Duration, cancel context.CancelFunc) *IdleReader {
	reader := &IdleReader{
		body:   body,
		idle:   idle,
		cancel: cancel,
		chunks: make(chan chunkResult),
		stop:   make(chan struct{}),
	}
	go reader.pump()
	return reader
}

func (w *IdleReader) pump() {
	buffer := make([]byte, 32*1024)
	for {
		count, err := w.body.Read(buffer)
		if count > 0 {
			data := make([]byte, count)
			copy(data, buffer[:count])
			select {
			case w.chunks <- chunkResult{data: data}:
			case <-w.stop:
				return
			}
		}
		if err != nil {
			select {
			case w.chunks <- chunkResult{err: err}:
			case <-w.stop:
				return
			}
			return
		}
	}
}

// Read 实现 io.Reader；空闲超时后所有后续读取都返回同一错误。
func (w *IdleReader) Read(into []byte) (int, error) {
	w.mu.Lock()
	if len(w.pending) > 0 {
		count := copy(into, w.pending)
		w.pending = w.pending[count:]
		w.mu.Unlock()
		return count, nil
	}
	existing := w.err
	w.mu.Unlock()
	if existing != nil {
		return 0, existing
	}
	if !w.armTimer() {
		return 0, errStreamClosed
	}
	select {
	case chunk := <-w.chunks:
		w.stopTimer()
		if chunk.err != nil {
			w.mu.Lock()
			w.err = chunk.err
			w.mu.Unlock()
			return 0, chunk.err
		}
		if len(chunk.data) <= len(into) {
			return copy(into, chunk.data), nil
		}
		count := copy(into, chunk.data)
		w.mu.Lock()
		w.pending = chunk.data[count:]
		w.mu.Unlock()
		return count, nil
	case <-w.timer.C:
		w.mu.Lock()
		w.err = ErrStreamIdle
		w.mu.Unlock()
		w.cancel()
		_ = w.body.Close()
		return 0, ErrStreamIdle
	case <-w.stop:
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.err != nil {
			return 0, w.err
		}
		return 0, errStreamClosed
	}
}

func (w *IdleReader) armTimer() bool {
	select {
	case <-w.stop:
		return false
	default:
	}
	if w.idle <= 0 {
		w.idle = DefaultStreamIdleTimeout
	}
	if w.timer == nil {
		w.timer = time.NewTimer(w.idle)
		return true
	}
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
	w.timer.Reset(w.idle)
	return true
}

func (w *IdleReader) stopTimer() {
	if w.timer != nil && !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
}

// Close 关闭底层响应体并取消请求上下文；可重复调用。
func (w *IdleReader) Close() error {
	var err error
	w.closeMu.Do(func() {
		close(w.stop)
		w.stopTimer()
		w.cancel()
		err = w.body.Close()
	})
	return err
}
