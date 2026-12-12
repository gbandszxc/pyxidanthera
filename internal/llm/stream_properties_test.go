package llm

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// 网关可能在正常增量后直接写 JSON 错误，缺一行分隔符也不能把失败当成成功。
func TestInBandErrorBoundaries(t *testing.T) {
	for _, format := range []Format{FormatChatCompletions, FormatResponses, FormatAnthropic} {
		for _, nl := range []string{"\n", "\r\n"} {
			for _, gap := range []string{"", nl} {
				for _, prefix := range []string{"", "data: ", "event: error" + nl + "data: "} {
					body := "data: {}" + nl + gap + prefix + `{"error":{"code":"1301","message":"blocked"}}` + nl + nl + "data: [DONE]" + nl + nl
					// 连续 data 行属于一个合法的多行 SSE 帧，不能猜测在哪里拆开。
					if gap == "" && prefix != "" {
						continue
					}
					for _, width := range []int{1, 7, len(body)} {
						events, err := decodeSSEChunked(t, format, body, width)
						var remote *Error
						if !errors.As(err, &remote) || remote.Code != "1301" || len(events) != 0 {
							t.Fatalf("%s，gap=%q，prefix=%q，width=%d，错误被吞掉或改写，err=%v", format, gap, prefix, width, err)
						}
					}
				}
			}
		}
	}
}

// 一些网关只在起始块给出完整 input。实际调用与原生回放必须看到同一个对象。
func TestAnthropicToolArguments(t *testing.T) {
	for _, field := range []string{"0", "42", "12345"} {
		input := `{"a":` + field + "}"
		for _, split := range []bool{false, true} {
			start, delta := input, ""
			if split {
				start = "{}"
				delta = sseEvent("content_block_delta", `{"index":3,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`) +
					sseEvent("content_block_delta", `{"index":3,"delta":{"type":"input_json_delta","partial_json":"`+field+`}"}}`)
			}
			body := sseEvent("content_block_start", `{"index":3,"content_block":{"type":"tool_use","id":"c","name":"add","input":`+start+`}}`) + delta +
				sseEvent("content_block_stop", `{"index":3}`) + sseEvent("message_stop", `{}`)
			decoder := newWireDecoder(FormatAnthropic, "")
			events, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(body)))
			if err != nil || len(decoder.outputItems()) != 1 {
				t.Fatalf("回放块缺失，%v", err)
			}
			replay := rawObject(decoder.outputItems()[0])
			if !reflect.DeepEqual(replay["input"], parseJSONValue([]byte(input))) {
				t.Fatal("回放参数错误")
			}
			checkCompletedCall(t, events, input)
		}
	}
}

// Responses 最终参数可以补全先前的片段，同一索引重复结束不能重复执行。
func TestResponsesToolArguments(t *testing.T) {
	for _, delta := range []string{"", `{\"a\":`, `{\"a\":0}`} {
		for _, final := range []string{"response.function_call_arguments.done", "response.output_item.done"} {
			for _, times := range []int{1, 2, 4} {
				body := sseEvent("response.output_item.added", `{"output_index":5,"item":{"type":"function_call","call_id":"c","name":"add"}}`)
				if delta != "" {
					body += sseEvent("response.function_call_arguments.delta", `{"output_index":5,"delta":"`+delta+`"}`)
				}
				args := `"arguments":"{\"a\":1}"`
				if final == "response.function_call_arguments.done" {
					body += sseEvent(final, `{"output_index":5,`+args+`}`)
					args = `"arguments":""`
				}
				item := sseEvent("response.output_item.done", `{"output_index":5,"item":{"type":"function_call","call_id":"c","name":"add",`+args+`}}`)
				body += strings.Repeat(item, times) + sseEvent("response.completed", `{"response":{"output":[{"type":"function_call","call_id":"c","name":"add","arguments":""}]}}`)
				d := newWireDecoder(FormatResponses, "")
				events, err := decodeSSEWith(t, d, newSSEReader(&byteChunkReader{data: []byte(body), size: 3}))
				if err != nil {
					t.Fatal(err)
				}
				checkCompletedCall(t, events, `{"a":1}`)
				if items := d.outputItems(); len(items) != 1 || rawObject(items[0])["arguments"] != `{"a":1}` {
					t.Errorf("重复的终态覆盖了实际执行参数，%s，%d 次", final, times)
				}
			}
		}
	}
}

// 终态可能是唯一完整序列，也可能在稀疏索引、乱序结束的增量之后到达。
func TestResponsesTerminalCalls(t *testing.T) {
	calls := []string{
		`{"type":"function_call","id":"fc_1","call_id":"a","name":"read","arguments":"1"}`,
		`{"type":"function_call","id":"fc_2","call_id":"b","name":"read","arguments":"2"}`,
	}
	for _, index := range [][2]string{{"0", "1"}, {"4", "9"}, {"1", "0"}} {
		for mask := range 16 {
			var body string
			for i, call := range calls {
				if mask&(1<<i) != 0 {
					body += sseEvent("response.output_item.added", `{"output_index":`+index[i]+`,"item":`+strings.Split(call, `,"arguments"`)[0]+`}}`)
				}
			}
			for _, i := range []int{1, 0} {
				if mask&(4<<i) != 0 {
					body += sseEvent("response.output_item.done", `{"output_index":`+index[i]+`,"item":`+calls[i]+`}`)
				}
			}
			body += sseEvent("response.completed", `{"response":{"output":[`+strings.Join(calls, ",")+`]}}`)
			d := newWireDecoder(FormatResponses, "")
			events, err := decodeSSEWith(t, d, newSSEReader(strings.NewReader(body)))
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]string{}
			count := 0
			for _, e := range events {
				if e.Kind == EventToolCallStop {
					seen[e.ToolID] = e.Args
					count++
				}
			}
			if count != 2 || seen["a"] != "1" || seen["b"] != "2" || len(d.outputItems()) != 2 {
				t.Errorf("索引 %v，mask=%04b，实际调用 %d，参数 %v", index, mask, count, seen)
			}
		}
	}
}

func checkCompletedCall(t *testing.T, events []Event, want string) {
	t.Helper()
	starts, stops := 0, 0
	for _, e := range events {
		switch e.Kind {
		case EventToolCallStart:
			starts++
		case EventToolCallStop:
			stops++
			if e.Index != 0 || e.ToolID != "c" || e.ToolName != "add" || e.Args != want {
				t.Fatalf("工具调用不完整，index=%d，参数 %q，应为 %q", e.Index, e.Args, want)
			}
		}
	}
	if starts != 1 || stops != 1 {
		t.Fatalf("工具调用开始 %d 次，结束 %d 次", starts, stops)
	}
}

func TestEventNameEndsAtBlankLine(t *testing.T) {
	for _, end := range []string{"\n", "\r\n"} {
		r := newSSEReader(strings.NewReader("event: error" + end + end + "data: {}" + end + end))
		if frame, err := r.next(); err != nil || frame.event != "" || frame.data != "{}" {
			t.Fatalf("无数据的 event 污染了下一帧，%+v %v", frame, err)
		}
	}
}

type countedBody struct {
	io.ReadCloser
	closes atomic.Int32
}

func (b *countedBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

func TestIdleReaderLifetime(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			reader, writer := io.Pipe()
			defer writer.Close()
			body := &countedBody{ReadCloser: reader}
			var cancels atomic.Int32
			r := NewIdleReader(body, time.Second, func() { cancels.Add(1) })
			done := make(chan error, 1)
			go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
			synctest.Wait()
			if timeout {
				time.Sleep(2 * time.Second)
			} else {
				_ = r.Close()
			}
			err := <-done
			if err == nil || timeout && !errors.Is(err, ErrStreamIdle) {
				t.Fatalf("等待返回 %v，timeout=%t", err, timeout)
			}
			for range 3 {
				_ = r.Close()
			}
			if body.closes.Load() != 1 || cancels.Load() != 1 {
				t.Fatalf("关闭 %d 次，取消 %d 次", body.closes.Load(), cancels.Load())
			}
		})
	}
}

func TestIdleReaderTransfer(t *testing.T) {
	data := strings.Repeat("粒度/stream", 8193)
	for _, width := range []int{1, 257, 1 << 15, 1 << 16} {
		source := &byteChunkReader{data: []byte(data), size: width}
		r := NewIdleReader(io.NopCloser(source), time.Minute, func() {})
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || string(got) != data {
			t.Fatalf("截断或改写了响应，width=%d，err=%v", width, err)
		}
	}
}

func BenchmarkIdleReader(b *testing.B) {
	data := strings.Repeat("模型增量", 1<<16)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		r := NewIdleReader(io.NopCloser(strings.NewReader(data)), time.Minute, func() {})
		n, err := io.Copy(io.Discard, r)
		_ = r.Close()
		if err != nil || n != int64(len(data)) {
			b.Fatalf("读取 %d，%v", n, err)
		}
	}
}
