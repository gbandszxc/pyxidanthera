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
	body      io.ReadCloser
	idle      time.Duration
	cancel    context.CancelFunc
	chunks    chan chunkResult
	stop      chan struct{}
	closeOnce sync.Once

	// 只有 Read 使用定时器和未消费的字节，Close 可并发唤醒它。
	readMu  sync.Mutex
	timer   *time.Timer
	pending []byte
	err     error
}

func NewIdleReader(body io.ReadCloser, idle time.Duration, cancel context.CancelFunc) *IdleReader {
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	reader := &IdleReader{
		body: body, idle: idle, cancel: cancel,
		chunks: make(chan chunkResult), stop: make(chan struct{}),
	}
	go reader.pump()
	return reader
}

func (w *IdleReader) pump() {
	// 无缓冲交接。读方消费完 A 才会接收 B，发送 B 返回后才可覆盖 A。
	// 一个缓冲区供读方消费，另一个供底层连接预取。
	var buffers [2][32 * 1024]byte
	i := 0
	for {
		select {
		case <-w.stop:
			return
		default:
		}
		buf := buffers[i][:]
		n, err := w.body.Read(buf)
		if n == 0 && err == nil {
			continue
		}
		select {
		case w.chunks <- chunkResult{data: buf[:n], err: err}:
			i ^= 1
		case <-w.stop:
			return
		}
		if err != nil {
			return
		}
	}
}

// Read 优先交付本次读取的全部字节，再返回同批错误。
func (w *IdleReader) Read(into []byte) (int, error) {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	if len(into) == 0 {
		return 0, nil
	}
	if len(w.pending) == 0 && w.err == nil {
		if w.timer == nil {
			w.timer = time.NewTimer(w.idle)
		} else {
			w.timer.Reset(w.idle)
		}
		defer w.timer.Stop()
		select {
		case chunk := <-w.chunks:
			w.pending, w.err = chunk.data, chunk.err
		case <-w.timer.C:
			w.err = ErrStreamIdle
			_ = w.Close()
		case <-w.stop:
			w.err = errStreamClosed
		}
	}
	if len(w.pending) == 0 {
		return 0, w.err
	}
	n := copy(into, w.pending)
	w.pending = w.pending[n:]
	return n, nil
}

// Close 关闭底层响应体并取消请求上下文，超时和主动关闭共用一次释放。
func (w *IdleReader) Close() error {
	var err error
	w.closeOnce.Do(func() {
		close(w.stop)
		w.cancel()
		err = w.body.Close()
	})
	return err
}
