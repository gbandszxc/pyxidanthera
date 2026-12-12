package agent

import (
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

// 走完整的请求编码、SSE 解码和 Run 循环，响应只从内存读取。
type chatStream string

func (s chatStream) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(string(s))),
	}, nil
}

func streamRequest(t testing.TB, stream string, sink *fakeSink) RunRequest {
	t.Helper()
	client, err := llm.New(llm.Options{Format: llm.FormatChatCompletions, Endpoint: "https://example.invalid/v1/chat/completions",
		Model: "mock", APIKey: "test", HTTPClient: &http.Client{Transport: chatStream(stream)}})
	if err != nil {
		t.Fatal(err)
	}
	return runRequest(client, sink, nil)
}

func FuzzStreamPrivacyAndReplay(f *testing.F) {
	f.Add("一段推理", "生成文本")
	f.Add("思考", "")
	f.Add("多字节", strings.Repeat("春𠀋", 240))
	f.Fuzz(func(t *testing.T, reasoning, text string) {
		if len(text)+len(reasoning) > 16384 || !utf8.ValidString(text) || !utf8.ValidString(reasoning) {
			t.Skip()
		}
		const marker = "PRIVATE_OUTPUT_"
		reasoning = marker + reasoning
		if text != "" {
			text = marker + text
		}
		start := sseLine(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": reasoning, "content": ""}}}})
		sink := &fakeSink{}
		result, err := Run(t.Context(), streamRequest(t, start+chatTextScript(text), sink))
		if err != nil {
			t.Fatal(err)
		}
		for _, log := range sink.logs {
			for key, value := range log.fields {
				if strings.Contains(value, marker) {
					t.Errorf("日志字段 %s 不得携带回答或思考", key)
				}
			}
		}
		last := result.History[len(result.History)-1]
		if last.Role != llm.RoleAssistant || last.Text != text || last.Reasoning != reasoning {
			t.Fatal("续跑必须保留最终助手的全部推理和正文")
		}
		runes := []rune(text)
		if event, ok := sink.last(); !ok || event.Preview.Summary != string(runes[max(0, len(runes)-previewTailChars):]) {
			t.Fatal("完成事件必须精确保留末尾 240 字符")
		}
	})
}

func BenchmarkAgentStream(b *testing.B) {
	delta := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"文字\"}}]}\n\n"
	request := streamRequest(b, strings.Repeat(delta, 4096)+chatTextScript("完成"), &fakeSink{})
	b.ReportAllocs()
	for b.Loop() {
		request.Sink = &fakeSink{}
		if _, err := Run(b.Context(), request); err != nil {
			b.Fatal(err)
		}
	}
}

// 独立以十分之一 token 的四分之一为单位计费。输入为解码后的 UTF-8 模型文本。
func FuzzTokenWindows(f *testing.F) {
	f.Add(strings.Repeat("字", 50), uint32(55))
	f.Add(strings.Repeat("ab中文𠀋", 1000), uint32(128))
	f.Add("小窗口", uint32(0))
	f.Fuzz(func(t *testing.T, text string, limit uint32) {
		if !utf8.ValidString(text) {
			t.Skip()
		}
		var cost uint64
		end := 0
		for i, r := range text {
			cost += 11
			if r > 127 {
				cost += 33
			}
			if cost <= uint64(limit)*40 {
				end = i + utf8.RuneLen(r)
			}
		}
		if got := EstimateTokens(text); uint64(got) != (cost+39)/40 {
			t.Errorf("估算为 %d，精确向上取整为 %d", got, (cost+39)/40)
		}
		if got := TruncateToTokens(text, limit); got != text[:end] {
			t.Errorf("最长可用前缀应为 %d 字节，得到 %d", end, len(got))
		}
		clipped := clipMiddle(text, limit)
		if !utf8.ValidString(clipped) || EstimateTokens(clipped) > limit || (end == len(text) && clipped != text) {
			t.Error("压缩历史必须计入省略标记且保留完整字符，未超限时保持原文")
		}
	})
}

func FuzzBudgetBounds(f *testing.F) {
	f.Add(uint32(134217726), uint32(0), uint32(math.MaxUint32))
	f.Add(uint32(134217727), uint32(512), uint32(768))
	f.Add(uint32(3), uint32(1024), uint32(32768))
	f.Fuzz(func(t *testing.T, chunks, output, window uint32) {
		want := min(64+uint64(chunks)*32, math.MaxUint32)
		if got := AutoCallBudget(chunks); uint64(got) != want {
			t.Fatalf("自动预算回绕，块数 %d，预算 %d，期望 %d", chunks, got, want)
		}
		n := AvailableInput(window, output)
		if n > 0 && !RequestFits(n, output, window) || RequestFits(n+1, output, window) {
			t.Fatal("可用输入必须是计入输出上限和安全余量后的最大值")
		}
	})
}

func BenchmarkTokenWindows(b *testing.B) {
	text := strings.Repeat("これは長い文章です。ID=12345\n", 8192)
	b.Run("summary", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			TruncateToTokens(text, 1200)
		}
	})
	b.Run("history", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			clipMiddle(text, 8192)
		}
	})
}

// 旧实现若首轮没有单条超出 512 就提前结束，遗漏下一轮能压缩的结果。
func TestEmergencyTruncateBelowInitialCap(t *testing.T) {
	for _, size := range []int{60, 128, 255, 400, 8192} {
		text := strings.Repeat("文", size)
		input := []llm.Message{
			{Role: llm.RoleAssistant, Text: text},
			{Role: llm.RoleTool, ToolCallID: "ok", Text: text},
			{Role: llm.RoleTool, ToolCallID: "failed", ToolError: true, Text: text},
		}
		current := EstimateTokens(text)
		got, count := (&Compactor{}).EmergencyTruncate(input, current, 64, 512)
		if count != 1 || EstimateTokens(got[1].Text) > 64 || strings.Count(got[1].Text, "已截断") != 1 {
			t.Errorf("%d 字，截断了 %d 条，结果占 %d tokens", size, count, EstimateTokens(got[1].Text))
		}
		if input[1].Text != text || got[1].ToolCallID != "ok" || got[0].Text != text || got[2].Text != text || !got[2].ToolError {
			t.Fatal("不得原地修改历史、错误结果或调用配对")
		}
	}
}
