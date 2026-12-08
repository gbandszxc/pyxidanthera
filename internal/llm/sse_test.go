package llm

import (
	"io"
	"strings"
	"testing"
)

func TestSSEReaderFrames(t *testing.T) {
	body := ": keepalive\n\n" +
		"data: {\"first\":1}\r\n\r\n" +
		"event: custom\ndata: {\"multi\":\n" +
		"data: \"line\"}\n\n" +
		"data: [DONE]\n\n" +
		"{\"bare\":true}\n\n"
	for _, size := range []int{1, 3, 7, 64} {
		reader := newSSEReader(&byteChunkReader{data: []byte(body), size: size})
		var frames []sseFrame
		for {
			frame, err := reader.next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("size=%d: %v", size, err)
			}
			frames = append(frames, frame)
		}
		if len(frames) != 4 {
			t.Fatalf("size=%d: 帧数 = %d, want 4 (%v)", size, len(frames), frames)
		}
		if frames[0].event != "" || frames[0].data != `{"first":1}` {
			t.Fatalf("size=%d: 第一帧不符：%+v", size, frames[0])
		}
		if frames[1].event != "custom" || frames[1].data != "{\"multi\":\n\"line\"}" {
			t.Fatalf("size=%d: 多行 data 未拼接：%+v", size, frames[1])
		}
		if frames[2].data != "[DONE]" {
			t.Fatalf("size=%d: DONE 帧不符：%+v", size, frames[2])
		}
		if frames[3].data != `{"bare":true}` || frames[3].event != "" {
			t.Fatalf("size=%d: 裸 JSON 帧不符：%+v", size, frames[3])
		}
	}
}

func TestSSEReaderTrailingDataWithoutBlankLine(t *testing.T) {
	body := "data: {\"tail\":true}"
	reader := newSSEReader(strings.NewReader(body))
	frame, err := reader.next()
	if err != nil {
		t.Fatalf("末行没有换行也应成帧：%v", err)
	}
	if frame.data != `{"tail":true}` {
		t.Fatalf("尾帧内容不符：%+v", frame)
	}
	if _, err := reader.next(); err != io.EOF {
		t.Fatalf("流结束应为 io.EOF：%v", err)
	}
}
