// 整篇翻译 Job 端到端验收的共享夹具（迁移自 Rust
// `src-tauri/tests/translation_job_e2e.rs`）。
//
// 全部走本机脚本化 HTTP 假模型：不访问真实模型 / Pixiv，不需要 Key。假模型在
// 每次请求里读回「已经发生的工具调用」，据此决定下一步调用哪个工具，从而驱动
// 主 Agent 完成 Pass 0～3、整体复核、合并与发布；翻译 / 审查 / 扫描子 Agent 由
// 同一套脚本按角色分支驱动。
//
// 反挂死约定（服务单元曾在此踩坑）：
//   - 所有会阻塞的脚本（gate / hang）都监听 `request.Context()`，客户端取消或
//     断开时立即返回，`httptest.Server.Close` 不会等待悬挂连接；
//   - 用例结束的清理顺序固定为「先取消任务并等待 supervisor 退出，再关闭服务端」，
//     由 t.Cleanup 的 LIFO 保证（服务器清理先注册，任务清理后注册）。
package translation_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gbandszxc/pixiv-tool/internal/agent"
	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/paths"
	"github.com/gbandszxc/pixiv-tool/internal/translate"
	"github.com/gbandszxc/pixiv-tool/internal/translation"
)

// e2eAPIKey 是测试凭据（只走请求头，不得进入请求体 / manifest / 日志）。
const e2eAPIKey = "e2e-test-key-5150"

// modelReply 是一次假模型响应：只填一个分支。
type modelReply struct {
	// sse 是完整的 SSE 响应体。
	sse string
	// json 是一次性 JSON 完成响应（非流式请求，如上下文压缩摘要）。
	json map[string]any
	// status/body 是错误响应。
	status int
	body   string
	// abort 只发响应头就断开（模拟流截断）。
	abort bool
	// hang 建立响应后持续写 keepalive，直到客户端断开。
	hang bool
	// gate 非空时先等待放行，再按同一请求重新计算回复。
	gate *testGate
}

// testGate 是并发用例的闸门：默认关闭，open 后放行所有等待中的请求。
type testGate struct {
	mu     sync.Mutex
	opened bool
	ch     chan struct{}
}

func newTestGate() *testGate {
	return &testGate{ch: make(chan struct{})}
}

func (g *testGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.opened {
		g.opened = true
		close(g.ch)
	}
}

func (g *testGate) isOpen() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.opened
}

// recordedRequest 是一次假模型请求（解码体 + 原文，原文用于凭据泄漏断言）。
type recordedRequest struct {
	body map[string]any
	raw  string
}

// translationModel 是脚本化假模型服务器。
type translationModel struct {
	mu       sync.Mutex
	handler  func(body map[string]any) modelReply
	requests []recordedRequest
	hangDone chan struct{}
	hangOnce sync.Once
	server   *httptest.Server
}

func newTranslationModel(t *testing.T, handler func(body map[string]any) modelReply) *translationModel {
	t.Helper()
	model := &translationModel{handler: handler, hangDone: make(chan struct{})}
	model.server = httptest.NewServer(http.HandlerFunc(model.serve))
	t.Cleanup(func() {
		// 先强制断开活动连接，再关闭：任何阻塞脚本都会随连接关闭而返回。
		model.server.CloseClientConnections()
		model.server.Close()
	})
	return model
}

func (m *translationModel) serve(writer http.ResponseWriter, request *http.Request) {
	raw, err := io.ReadAll(request.Body)
	if err != nil {
		return
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	m.mu.Lock()
	m.requests = append(m.requests, recordedRequest{body: body, raw: string(raw)})
	m.mu.Unlock()

	reply := m.handler(body)
	if reply.gate != nil {
		select {
		case <-reply.gate.ch:
			reply = m.handler(body)
		case <-request.Context().Done():
			return
		}
	}
	if reply.hang {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		flusher, _ := writer.(http.Flusher)
		write := func(payload string) bool {
			if _, err := io.WriteString(writer, payload); err != nil {
				return false
			}
			if flusher != nil {
				flusher.Flush()
			}
			return true
		}
		if !write(": ready\n\n") {
			m.markHangDone()
			return
		}
		for {
			select {
			case <-request.Context().Done():
				m.markHangDone()
				return
			case <-time.After(10 * time.Millisecond):
				if !write(": keepalive\n\n") {
					m.markHangDone()
					return
				}
			}
		}
	}
	if reply.abort {
		// 只发响应头就返回：客户端读到 EOF 而没有结束帧（流截断）。
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if reply.status >= 400 {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(reply.status)
		_, _ = io.WriteString(writer, reply.body)
		return
	}
	if reply.json != nil {
		encoded, err := json.Marshal(reply.json)
		if err != nil {
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write(encoded)
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(writer, reply.sse)
}

func (m *translationModel) markHangDone() {
	m.hangOnce.Do(func() { close(m.hangDone) })
}

func (m *translationModel) snapshot() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]recordedRequest(nil), m.requests...)
}

// translatorRequestsFor 统计指定块收到的翻译子 Agent 请求数。
func (m *translationModel) translatorRequestsFor(chunkID string) int {
	count := 0
	for _, request := range m.snapshot() {
		view := parseRequest(request.body)
		if view.role == "translator" && chunkHint(view.userText) == chunkID {
			count++
		}
	}
	return count
}

// translatorRunsFor 统计指定块被「派发」了几次（新会话的首个请求没有工具调用）。
func (m *translationModel) translatorRunsFor(chunkID string) int {
	count := 0
	for _, request := range m.snapshot() {
		view := parseRequest(request.body)
		if view.role != "translator" || chunkHint(view.userText) != chunkID {
			continue
		}
		if len(view.calls) == 0 {
			count++
		}
	}
	return count
}

// translatorRequests 统计全部翻译子 Agent 请求数。
func (m *translationModel) translatorRequests() int {
	count := 0
	for _, request := range m.snapshot() {
		if parseRequest(request.body).role == "translator" {
			count++
		}
	}
	return count
}

// containing 统计请求（含请求体文本）包含某个标记的次数。
func (m *translationModel) containing(needle string) int {
	count := 0
	for _, request := range m.snapshot() {
		if strings.Contains(request.raw, needle) {
			count++
		}
	}
	return count
}

// toolCallEntry 是请求历史里的一次工具调用。
type toolCallEntry struct {
	name string
	args map[string]any
}

// requestView 是一次请求的可观察摘要。
type requestView struct {
	body           map[string]any
	role           string
	calls          []toolCallEntry
	results        map[string]map[string]any
	userText       string
	lastRole       string
	callsSinceUser int
}

func (v requestView) called(name string) bool {
	for _, call := range v.calls {
		if call.name == name {
			return true
		}
	}
	return false
}

func (v requestView) callCount(name string) int {
	count := 0
	for _, call := range v.calls {
		if call.name == name {
			count++
		}
	}
	return count
}

func contentText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []any:
		parts := make([]string, 0, len(typed))
		for _, raw := range typed {
			part, _ := raw.(map[string]any)
			if text, ok := part["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// parseRequest 从请求体还原角色、工具调用与工具结果。
func parseRequest(body map[string]any) requestView {
	view := requestView{body: body, results: map[string]map[string]any{}}
	messages, _ := body["messages"].([]any)
	systemParts := make([]string, 0, 1)
	userParts := make([]string, 0, 2)
	callNames := map[string]string{}
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		role, _ := message["role"].(string)
		view.lastRole = role
		content := contentText(message["content"])
		switch role {
		case "system":
			systemParts = append(systemParts, content)
		case "user":
			userParts = append(userParts, content)
			view.callsSinceUser = 0
		}
		calls, _ := message["tool_calls"].([]any)
		for _, rawCall := range calls {
			call, _ := rawCall.(map[string]any)
			function, _ := call["function"].(map[string]any)
			name, _ := function["name"].(string)
			arguments, _ := function["arguments"].(string)
			var args map[string]any
			_ = json.Unmarshal([]byte(arguments), &args)
			if id, _ := call["id"].(string); id != "" {
				callNames[id] = name
			}
			view.calls = append(view.calls, toolCallEntry{name: name, args: args})
			view.callsSinceUser++
		}
		if role == "tool" {
			id, _ := message["tool_call_id"].(string)
			name, known := callNames[id]
			if !known {
				continue
			}
			var result map[string]any
			if err := json.Unmarshal([]byte(content), &result); err == nil {
				view.results[name] = result
			}
		}
	}
	view.userText = strings.Join(userParts, "\n")
	joined := strings.Join(systemParts, "\n") + "\n" + view.userText
	switch {
	case strings.Contains(joined, "# 角色：翻译子 Agent（translator）"):
		view.role = "translator"
	case strings.Contains(joined, "# 角色：审查子 Agent（reviewer）"):
		view.role = "reviewer"
	case strings.Contains(joined, "# 角色：扫描子 Agent（scanner）"):
		view.role = "scanner"
	default:
		view.role = "main"
	}
	return view
}

// chunkHint 从用户提示里的 `chunk_id: cXXXX` 取块 ID。
func chunkHint(text string) string {
	const marker = "chunk_id: "
	index := strings.Index(text, marker)
	if index < 0 {
		return ""
	}
	rest := text[index+len(marker):]
	end := 0
	for end < len(rest) {
		ch := rest[end]
		if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' {
			end++
			continue
		}
		break
	}
	return rest[:end]
}

func stringField(record map[string]any, key string) string {
	value, _ := record[key].(string)
	return value
}

func stringList(value any) []string {
	raw, _ := value.([]any)
	list := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			list = append(list, text)
		}
	}
	return list
}

func listOfMaps(value any) []map[string]any {
	raw, _ := value.([]any)
	list := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if record, ok := item.(map[string]any); ok {
			list = append(list, record)
		}
	}
	return list
}

func numberField(record map[string]any, key string) float64 {
	value, _ := record[key].(float64)
	return value
}

// sseLine 编码一条 `data:` 行。
func sseLine(payload map[string]any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "data: " + string(encoded) + "\n\n"
}

func chatChunk(delta map[string]any, finish any) map[string]any {
	return map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
}

// toolCallReply 构造一次工具调用流。
func toolCallReply(callID, tool string, args map[string]any) modelReply {
	encoded, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	first := chatChunk(map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"index": 0, "id": callID, "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(encoded)},
		}},
	}, nil)
	finish := chatChunk(map[string]any{}, "tool_calls")
	return modelReply{sse: sseLine(first) + sseLine(finish) + "data: [DONE]\n\n"}
}

// textReply 构造一次文本回答流（带用量）。
func textReply(text string) modelReply {
	first := chatChunk(map[string]any{"role": "assistant", "content": text}, nil)
	finish := chatChunk(map[string]any{}, "stop")
	usage := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{}, "usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25},
	}
	return modelReply{sse: sseLine(first) + sseLine(finish) + sseLine(usage) + "data: [DONE]\n\n"}
}

// jsonReply 构造一次非流式完成响应（上下文压缩摘要）。
func jsonReply(text string) modelReply {
	return modelReply{json: map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 30, "total_tokens": 130},
	}}
}

// scriptFns 允许用例替换协调者 / 审查子 Agent 的脚本。
type scriptFns struct {
	main     func(requestView) modelReply
	reviewer func(requestView) modelReply
}

// scriptedReply 是默认脚本：按角色分派；无工具定义（压缩摘要）返回 JSON。
func scriptedReply(body map[string]any) modelReply {
	return scriptedWith(body, scriptFns{})
}

func scriptedWith(body map[string]any, fns scriptFns) modelReply {
	tools, _ := body["tools"].([]any)
	if len(tools) == 0 {
		return jsonReply("1. 目标：完成整篇翻译；2. 约束：已冻结；3. 产物：见块产物；4. 进度：按检查点；5. 未决：无；6. 下一步：继续派发待办块。")
	}
	view := parseRequest(body)
	switch view.role {
	case "translator":
		return translatorNext(view)
	case "scanner":
		return scannerNext(view)
	case "reviewer":
		if fns.reviewer != nil {
			return fns.reviewer(view)
		}
		return reviewerNext(view)
	default:
		if fns.main != nil {
			return fns.main(view)
		}
		return mainNext(view)
	}
}

// mainNext 是协调者的自适应脚本：只依据会话里已发生的工具调用与结果推进。
func mainNext(view requestView) modelReply {
	if !view.called("prepare_source") {
		return toolCallReply("m1", "prepare_source", map[string]any{})
	}
	// 内容拒绝：如实上报（先刷新状态，再以文本收尾），交给运行层收敛为
	// needs_attention / content_refused，而不是空转或冒充完成。
	if dispatch, ok := view.results["dispatch_translation"]; ok {
		for _, chunk := range listOfMaps(dispatch["chunks"]) {
			if chunk["status"] == "content_refused" {
				if view.callsSinceUser == 0 || view.calls[len(view.calls)-1].name != "job_status" {
					return toolCallReply("m5", "job_status", map[string]any{})
				}
				return textReply("内容被拒绝，停止派发，等待用户跳过该块")
			}
		}
	}
	// 动作轮次上限：待办永远清不空时（例如被拒块）也要收敛，不能空转。
	actions := view.callCount("dispatch_scan") + view.callCount("dispatch_translation") +
		view.callCount("dispatch_review")
	finishing := view.called("read_review_summary") || view.called("merge_drafts") ||
		view.called("record_global_review") || view.called("publish")
	if !finishing && actions < 6 {
		// 每个动作前都刷新一次 job_status（待办直接取自磁盘产物）。
		if len(view.calls) == 0 || view.calls[len(view.calls)-1].name != "job_status" {
			return toolCallReply("m5", "job_status", map[string]any{})
		}
		status, ok := view.results["job_status"]
		if !ok {
			return toolCallReply("m5", "job_status", map[string]any{})
		}
		if awaiting, _ := status["awaiting_confirmation"].(bool); awaiting {
			return textReply("术语与风格等待用户确认")
		}
		if pending := stringList(status["pending_scan"]); len(pending) > 0 {
			return toolCallReply("m2", "dispatch_scan", map[string]any{"chunk_ids": pending})
		}
		if numberField(status, "constraint_version") == 0 {
			return toolCallReply("m4", "freeze_constraints", map[string]any{})
		}
		if pending := stringList(status["pending_translate"]); len(pending) > 0 {
			return toolCallReply("m6", "dispatch_translation", map[string]any{"chunk_ids": pending})
		}
		if pending := stringList(status["pending_rework"]); len(pending) > 0 {
			return toolCallReply("m6", "dispatch_translation", map[string]any{"chunk_ids": pending})
		}
		if pending := stringList(status["pending_review"]); len(pending) > 0 {
			return toolCallReply("m7", "dispatch_review", map[string]any{"chunk_ids": pending})
		}
	}
	if !view.called("read_review_summary") {
		return toolCallReply("m9", "read_review_summary", map[string]any{})
	}
	if !view.called("merge_drafts") {
		return toolCallReply("m10", "merge_drafts", map[string]any{})
	}
	if !view.called("record_global_review") {
		sample := stringList(view.results["job_status"]["chunk_ids"])
		if len(sample) == 0 {
			sample = stringList(view.results["prepare_source"]["chunk_ids"])
		}
		if len(sample) > 8 {
			sample = sample[:8]
		}
		if len(sample) == 0 {
			sample = []string{"c0001"}
		}
		return toolCallReply("m11", "record_global_review", map[string]any{
			"sample_chunk_ids": sample,
			"notes":            "术语、风格、对白、纯净度、标记五项已核",
			"passed":           true,
		})
	}
	if !view.called("publish") {
		return toolCallReply("m12", "publish", map[string]any{})
	}
	return textReply("done")
}

// translatorNext：read_chunk → submit_translation → 结束。
func translatorNext(view requestView) modelReply {
	chunkID := chunkHint(view.userText)
	if read, ok := view.results["read_chunk"]; ok && chunkID == "" {
		chunkID = stringField(read, "chunk_id")
	}
	if !view.called("read_chunk") {
		return toolCallReply("t1", "read_chunk", map[string]any{"chunk_id": chunkID, "include_context": true})
	}
	if !view.called("submit_translation") {
		segments := listOfMaps(view.results["read_chunk"]["segments"])
		translated := make([]any, 0, len(segments))
		for _, segment := range segments {
			id := stringField(segment, "id")
			source := stringField(segment, "text")
			kind := stringField(segment, "kind")
			output := "这是本段的中文译文"
			switch kind {
			case "markup":
				output = source
			case "chapter":
				output = "[chapter:中文标题]"
			case "ruby":
				output = "[rb:汉字>hanzi]呀"
			}
			translated = append(translated, map[string]any{"id": id, "text": output})
		}
		return toolCallReply("t2", "submit_translation", map[string]any{
			"chunk_id": chunkID,
			"segments": translated,
		})
	}
	return textReply("translated")
}

// scannerNext：read_chunk → submit_scan → 结束。
func scannerNext(view requestView) modelReply {
	chunkID := chunkHint(view.userText)
	if read, ok := view.results["read_chunk"]; ok && chunkID == "" {
		chunkID = stringField(read, "chunk_id")
	}
	if !view.called("read_chunk") {
		return toolCallReply("s1", "read_chunk", map[string]any{"chunk_id": chunkID, "include_context": true})
	}
	if !view.called("submit_scan") {
		return toolCallReply("s2", "submit_scan", map[string]any{
			"chunk_id": chunkID,
			"terms": []any{map[string]any{
				"source_term":        "勇者",
				"locked_translation": "勇士",
				"term_type":          "character",
				"notes":              "主角称谓",
			}},
			"style":      map[string]any{"text_type": "小说", "formality": "书面语，对白偏口语"},
			"notes":      "叙述视角为第三人称",
			"confidence": "high",
		})
	}
	return textReply("scanned")
}

// reviewerNext：read_chunk → read_translation → submit_review(pass) → 结束。
func reviewerNext(view requestView) modelReply {
	return reviewerWith(view, func(chunkID string) modelReply {
		return toolCallReply("r3", "submit_review", map[string]any{
			"chunk_id": chunkID,
			"verdict":  "pass",
			"issues":   []any{},
			"notes":    "逐片段对照通过",
		})
	})
}

// reviewerWith 是审查子 Agent 的公共读取序列；verdict 决定最终提交内容。
func reviewerWith(view requestView, verdict func(chunkID string) modelReply) modelReply {
	chunkID := chunkHint(view.userText)
	if read, ok := view.results["read_chunk"]; ok && chunkID == "" {
		chunkID = stringField(read, "chunk_id")
	}
	if !view.called("read_chunk") {
		return toolCallReply("r1", "read_chunk", map[string]any{"chunk_id": chunkID, "include_context": true})
	}
	if !view.called("read_translation") {
		return toolCallReply("r2", "read_translation", map[string]any{"chunk_id": chunkID})
	}
	if !view.called("submit_review") {
		return verdict(chunkID)
	}
	return textReply("reviewed")
}

// reviewTargetSegment 优先取普通文本片段（补丁可安全整体替换），否则取首个片段。
func reviewTargetSegment(view requestView) string {
	segments := listOfMaps(view.results["read_chunk"]["segments"])
	for _, segment := range segments {
		if segment["kind"] == "text" {
			return stringField(segment, "id")
		}
	}
	if len(segments) > 0 {
		return stringField(segments[0], "id")
	}
	return ""
}

// e2eSettings 是测试设置：本机假模型端点、中文目标、快速退避、充足轮次。
func e2eSettings(serverURL, outputDir string) *config.Settings {
	settings := config.Default()
	settings.OutputDir = outputDir
	settings.TranslationAPIURL = serverURL + "/v1"
	settings.TranslationAPIFormat = "chat_completions"
	settings.TranslationModel = "mock-model"
	settings.TranslationTargetLanguage = "zh-CN"
	settings.TranslationTimeoutSeconds = 30
	settings.TranslationStreamIdleSeconds = 30
	settings.TranslationExtra = jsontext.Value("{}")
	settings.TranslationAgentMaxTurns = 64
	settings.TranslationAgentStallLimit = 32
	settings.TranslationAgentRetryLimit = 2
	settings.TranslationAgentBackoffBaseMS = 10
	settings.TranslationAgentBackoffMaxSeconds = 10
	settings.TranslationAgentContextWindow = 200_000
	settings.TranslationAgentOutputCap = 16_384
	settings.TranslationAgentRecentHistoryTokens = 131_072
	settings.TranslationAgentGlobalConcurrency = 4
	settings.TranslationAgentNovelConcurrency = 4
	return settings
}

// novelText 是两页原文：章节、ruby、图片标记、超长单行（会被拆成多个片段）。
func novelText() string {
	longLine := strings.Repeat("あ", 2_000)
	return "[chapter:序章]\n[rb:漢字>かんじ]の勇者が現れた\n[pixivimage:12345]\n" + longLine +
		"\n[newpage]\n第二頁の本文です\n終わりの行"
}

// novel 返回端到端夹具小说。
func novel() contract.NovelInput {
	return contract.NovelInput{
		NovelID:     5150,
		Title:       "测试小说",
		Tags:        []string{"测试"},
		Description: "离线端到端",
		Content:     novelText(),
	}
}

// novelA / novelB 是内容、页数都不同的小说，用于并行与隔离断言。
func novelA() contract.NovelInput {
	return contract.NovelInput{
		NovelID: 6001,
		Title:   "并行甲",
		Content: "[chapter:甲章]\n甲の勇者が現れた\n甲の二行目\n[newpage]\n甲の第二頁です\n甲の最後の行",
	}
}

func novelB() contract.NovelInput {
	return contract.NovelInput{
		NovelID: 6002,
		Title:   "并行乙",
		Content: "[chapter:乙章]\n乙の剣士が笑った\n乙の最後の行",
	}
}

// harness 是一个隔离的测试服务实例（临时目录 + 临时假模型）。
type harness struct {
	t        *testing.T
	paths    paths.Paths
	settings *config.Settings
	sink     *agent.RecordingSink
	model    *translationModel
	service  *translation.TranslationService

	mu       sync.Mutex
	services []*translation.TranslationService
	jobs     []string
}

// newHarness 装配假模型与服务；mutate 可调整设置。
func newHarness(t *testing.T, handler func(body map[string]any) modelReply, mutate func(*config.Settings)) *harness {
	t.Helper()
	model := newTranslationModel(t, handler)
	dir := t.TempDir()
	appPaths := paths.Paths{
		DataDir:   dir,
		ConfigDir: filepath.Join(dir, "config"),
		LogsDir:   filepath.Join(dir, "logs"),
	}
	settings := e2eSettings(model.server.URL, filepath.Join(dir, "out"))
	if mutate != nil {
		mutate(settings)
	}
	key := e2eAPIKey
	sink := agent.NewRecordingSink()
	service := translation.ForTests(appPaths, settings, sink, &key, nil)
	h := &harness{t: t, paths: appPaths, settings: settings, model: model, sink: sink, service: service}
	h.track(service)
	t.Cleanup(h.shutdown)
	return h
}

// track 登记服务实例，清理时统一停止其任务。
func (h *harness) track(service *translation.TranslationService) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.services = append(h.services, service)
}

// restartService 模拟「应用重启」：同一数据目录上的全新服务实例与记录出口。
func (h *harness) restartService() (*translation.TranslationService, *agent.RecordingSink) {
	h.t.Helper()
	key := e2eAPIKey
	sink := agent.NewRecordingSink()
	service := translation.ForTests(h.paths, h.settings, sink, &key, nil)
	h.track(service)
	h.mu.Lock()
	h.service = service
	h.mu.Unlock()
	return service, sink
}

// start 启动一个任务并登记其 ID。
func (h *harness) start(input contract.NovelInput, force bool) contract.TranslationJobSnapshot {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	snapshot, err := h.service.Start(ctx, input, force)
	if err != nil {
		h.t.Fatalf("启动翻译任务失败：%v", err)
	}
	if snapshot.JobID != "" {
		h.mu.Lock()
		h.jobs = append(h.jobs, snapshot.JobID)
		h.mu.Unlock()
	}
	return snapshot
}

// shutdown 先取消全部在跑任务并等待 supervisor 退出，再交给服务器清理。
func (h *harness) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h.mu.Lock()
	services := append([]*translation.TranslationService(nil), h.services...)
	jobs := append([]string(nil), h.jobs...)
	h.mu.Unlock()
	for _, service := range services {
		for _, jobID := range jobs {
			snapshot, err := service.Snapshot(ctx, jobID)
			if err != nil {
				continue
			}
			switch snapshot.State {
			case contract.JobStateCompleted, contract.JobStateCancelled, contract.JobStateDeleted:
				continue
			}
			_ = service.Cancel(ctx, jobID)
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		active := 0
		for _, service := range services {
			active += service.ActiveJobs()
		}
		if active == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Logf("清理提示：仍有 %d 个活动任务未退出", h.activeJobs())
}

func (h *harness) activeJobs() int {
	total := 0
	h.mu.Lock()
	services := append([]*translation.TranslationService(nil), h.services...)
	h.mu.Unlock()
	for _, service := range services {
		total += service.ActiveJobs()
	}
	return total
}

// waitState 等待任务达到任一目标状态（有界，避免挂住）。
func (h *harness) waitState(jobID string, timeout time.Duration, wanted ...contract.JobState) contract.TranslationJobSnapshot {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var snapshot contract.TranslationJobSnapshot
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		current, err := h.service.Snapshot(ctx, jobID)
		cancel()
		if err == nil {
			snapshot = current
			for _, state := range wanted {
				if current.State == state {
					return current
				}
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("等待任务状态超时：当前 %+v（消息=%q 错误码=%v）", snapshot,
				snapshot.Message, snapshot.ErrorCode)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// jobDir 返回任务的 v2 目录。
func (h *harness) jobDir(novelID int64, jobID string) string {
	return filepath.Join(h.paths.DataDir, "translations", "v2",
		strconv.FormatInt(novelID, 10), jobID)
}

// readManifest 读取任务 manifest（磁盘）。
func (h *harness) readManifest(novelID int64, jobID string) *agent.Manifest {
	h.t.Helper()
	manifest, ok := translation.ReadManifestAt(h.jobDir(novelID, jobID))
	if !ok {
		h.t.Fatalf("读取 manifest 失败：%s", jobID)
	}
	return manifest
}

// readArtifacts 读取任务的块 / 草稿 / 审查产物。
func (h *harness) readArtifacts(novelID int64, jobID string) ([]translate.Chunk, []translate.Draft, []translate.Review) {
	h.t.Helper()
	manifest := h.readManifest(novelID, jobID)
	chunks, drafts, reviews, ok := translation.ReadJobArtifacts(h.paths, manifest)
	if !ok {
		h.t.Fatal("读取任务产物失败")
	}
	return chunks, drafts, reviews
}

// jobArtifacts 打开任务的产物读写器（测试写审查结论等）。
func (h *harness) jobArtifacts(novelID int64, jobID string) *translate.JobArtifacts {
	h.t.Helper()
	manifest := h.readManifest(novelID, jobID)
	store, err := agent.OpenJobStore(h.paths, agent.JobScope{
		NovelID:    novelID,
		JobID:      jobID,
		Generation: manifest.Generation,
	})
	if err != nil {
		h.t.Fatalf("打开任务存储失败：%v", err)
	}
	return translate.NewJobArtifacts(translation.NewStoreIo(store))
}

// readConstraints 读取任务的冻结约束。
func (h *harness) readConstraints(novelID int64, jobID string) translate.Constraints {
	h.t.Helper()
	constraints, found, err := h.jobArtifacts(novelID, jobID).ReadConstraints()
	if err != nil || !found {
		h.t.Fatalf("读取约束失败：found=%v err=%v", found, err)
	}
	return constraints
}
