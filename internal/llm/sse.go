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
	source *bufio.Reader
	bare   string // 紧跟上一条 data 的无前缀 JSON，留到下一帧
	err    error
}

func newSSEReader(source io.Reader) *sseReader {
	return &sseReader{source: bufio.NewReaderSize(source, 32*1024)}
}

func (s *sseReader) next() (sseFrame, error) {
	if s.bare != "" {
		data := s.bare
		s.bare = ""
		return sseFrame{data: data}, nil
	}
	var event string
	data := make([]string, 0, 1)
	for s.err == nil {
		var line string
		line, s.err = s.source.ReadString('\n')
		if s.err != nil && s.err != io.EOF {
			return sseFrame{}, s.err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if len(data) > 0 {
				break
			}
			event = ""
			continue
		}
		if strings.HasPrefix(line, "{") {
			if len(data) == 0 {
				return sseFrame{event: event, data: line}, nil
			}
			s.bare = line
			break
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		}
	}
	if len(data) == 0 {
		return sseFrame{}, s.err
	}
	return sseFrame{event: event, data: strings.Join(data, "\n")}, nil
}

// payload 统一处理结束标记、保活及失败。兼容网关的裸错误可以没有 event 和 type。
func (f sseFrame) payload(key string, done *bool) (string, map[string]any, error) {
	data := strings.TrimSpace(f.data)
	if data == "[DONE]" {
		*done = true
		return "", nil, nil
	}
	object := asObject(parseJSONValue([]byte(data)))
	if object == nil {
		return "", nil, nil
	}
	kind := f.event
	if kind == "" {
		kind, _ = stringAt(object, "type")
	}
	if node := object["error"]; kind == "error" || node != nil {
		if node == nil {
			node = object
		}
		return "", nil, streamError(node, key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	}
	return kind, object, nil
}
