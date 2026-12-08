package llm

import (
	"bufio"
	"io"
	"strings"
)

// sseFrame 是一个完整 SSE 帧：event 名（可为空）与拼接后的 data。
type sseFrame struct {
	event string
	data  string
}

// sseReader 按 SSE 规范逐帧读取：data 行用 \n 拼接，空行分帧，注释行
// （:）忽略，CRLF/LF 混排兼容，行内容可以跨任意字节块。部分兼容网关会在
// 流中途直接追加无 data: 前缀的 JSON 错误体，这里按行兼容。
type sseReader struct {
	source  *bufio.Reader
	event   string
	data    []string
	hasData bool
	done    bool
}

func newSSEReader(source io.Reader) *sseReader {
	return &sseReader{source: bufio.NewReaderSize(source, 32*1024)}
}

// next 返回下一帧；流结束时返回 io.EOF。
func (s *sseReader) next() (sseFrame, error) {
	for {
		if s.done {
			return sseFrame{}, io.EOF
		}
		line, err := s.source.ReadString('\n')
		endOfStream := err == io.EOF
		if len(line) > 0 {
			if frame, ok := s.line(line); ok {
				return frame, nil
			}
		}
		if err != nil && !endOfStream {
			s.done = true
			return sseFrame{}, err
		}
		if endOfStream {
			s.done = true
			if s.hasData {
				return s.flush(), nil
			}
			return sseFrame{}, io.EOF
		}
	}
}

// line 处理一行；返回完整帧时 ok=true。
func (s *sseReader) line(raw string) (sseFrame, bool) {
	line := strings.TrimSuffix(raw, "\n")
	line = strings.TrimSuffix(line, "\r")
	if line == "" {
		if s.hasData {
			return s.flush(), true
		}
		return sseFrame{}, false
	}
	if strings.HasPrefix(line, ":") {
		return sseFrame{}, false
	}
	// 兼容直接追加的 JSON 错误体（没有 data: 前缀）。单独成帧，避免把两条
	// JSON 行用 \n 拼成非法载荷。
	if strings.HasPrefix(line, "{") {
		if s.hasData || s.event != "" {
			s.data = append(s.data, line)
			s.hasData = true
			return sseFrame{}, false
		}
		return sseFrame{data: line}, true
	}
	if colon := strings.IndexByte(line, ':'); colon >= 0 {
		field := line[:colon]
		value := line[colon+1:]
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "data":
			s.data = append(s.data, value)
			s.hasData = true
		case "event":
			s.event = value
		}
		return sseFrame{}, false
	}
	return sseFrame{}, false
}

func (s *sseReader) flush() sseFrame {
	frame := sseFrame{event: s.event, data: strings.Join(s.data, "\n")}
	s.event = ""
	s.data = s.data[:0]
	s.hasData = false
	return frame
}
