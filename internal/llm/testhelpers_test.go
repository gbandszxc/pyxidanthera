package llm

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// capturedRequest 是 fakeDoer 记录的请求快照。
type capturedRequest struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

// fakeDoer 是可注入的测试传输：记录请求并返回脚本化响应。
type fakeDoer struct {
	mu       sync.Mutex
	requests []capturedRequest
	respond  func(request *http.Request, body []byte) (*http.Response, error)
}

func (d *fakeDoer) Do(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	record := capturedRequest{
		Method: request.Method,
		URL:    request.URL.String(),
		Header: request.Header.Clone(),
		Body:   body,
	}
	d.mu.Lock()
	d.requests = append(d.requests, record)
	d.mu.Unlock()
	if d.respond == nil {
		return jsonResponse(200, `{}`), nil
	}
	return d.respond(request, body)
}

func (d *fakeDoer) request(t *testing.T, index int) capturedRequest {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if index >= len(d.requests) {
		t.Fatalf("请求数量不足：want >=%d, got %d", index+1, len(d.requests))
	}
	return d.requests[index]
}

func (d *fakeDoer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func sseResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: 200,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// sseFrame 构造一个标准 SSE 帧。
func sseEvent(event, data string) string {
	if event == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + event + "\ndata: " + data + "\n\n"
}

// decodeSSE 直接从原始 SSE 文本解码事件，用于逐协议解码测试。
func decodeSSE(t *testing.T, format Format, body string) ([]Event, error) {
	t.Helper()
	decoder := newWireDecoder(format, "test-key")
	return decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(body)))
}

func decodeSSEWith(t *testing.T, decoder wireDecoder, reader *sseReader) ([]Event, error) {
	t.Helper()
	var events []Event
	for {
		frame, err := reader.next()
		if err == io.EOF {
			tail, finalErr := decoder.finalize()
			events = append(events, tail...)
			return events, finalErr
		}
		if err != nil {
			return events, err
		}
		decoded, decodeErr := decoder.decode(frame)
		events = append(events, decoded...)
		if decodeErr != nil {
			return events, decodeErr
		}
		if decoder.terminal() {
			tail, finalErr := decoder.finalize()
			events = append(events, tail...)
			return events, finalErr
		}
	}
}

// collectStream 消费一个客户端流并返回事件与结束错误。
func collectStream(t *testing.T, stream *Stream) ([]Event, error) {
	t.Helper()
	defer stream.Close()
	var events []Event
	for {
		event, err := stream.Next()
		if err == io.EOF {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
}

// byteChunkReader 每次只给出一小块，验证解析器不依赖整块到达。
type byteChunkReader struct {
	data []byte
	size int
}

func (r *byteChunkReader) Read(into []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	size := r.size
	if size <= 0 {
		size = 1
	}
	if size > len(r.data) {
		size = len(r.data)
	}
	if size > len(into) {
		size = len(into)
	}
	copy(into, r.data[:size])
	r.data = r.data[size:]
	return size, nil
}
