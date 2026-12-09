// 探测请求：v1 的「获取模型列表」与「连接检测」。
//
// 行为以 Rust `translation_legacy.rs` 的 `translation_models` /
// `translation_test`（及其 `probe_client`、`models_url`、`parse_models`、
// `parse_model_json` 辅助函数）为规格：请求形状、鉴权头、错误文案逐字一致。
// 绑定层（internal/api）只做设置草稿校验、凭据解析与传输注入，本文件承载全部
// 传输与解析逻辑。
package llm

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	// probeSessionSeed 是探测请求的固定会话种子（与 Rust 相同）。
	probeSessionSeed = "pixiv-tool-probe"
	// maxProbeTextBytes 是单次模型响应正文上限（与 Rust 相同，4 MB）。
	maxProbeTextBytes = 4_000_000
	// modelsTimeout 是获取模型列表的固定超时（与 Rust 相同，30 秒）。
	modelsTimeout = 30 * time.Second
	// maxModelListEntries 是 `/models` 允许的原始条目上限（Rust 同值）。
	maxModelListEntries = 2000
)

// ModelListOptions 是 ListModels 的请求参数；调用方已完成设置草稿校验与 API Key
// 解析（本函数只负责这次请求）。
type ModelListOptions struct {
	// Format 是协议；决定端点后缀与鉴权头。
	Format Format
	// BaseURL 是 API 基址（可含当前协议的完整端点后缀）。
	BaseURL string
	// APIKey 只用于本次请求，不写入日志或错误文本。
	APIKey string
}

// ListModels 请求 `<base>/models` 并返回可用模型 ID（排序去重）。
//
// 与 Rust 一致：使用普通 JSON 端点、固定 30 秒超时、禁跟重定向（由调用方注入
// 的 Doer 决定）；非 2xx 与解析失败都返回可直接展示的中文错误。
func ListModels(ctx context.Context, doer Doer, options ModelListOptions) ([]string, error) {
	modelsURL, err := modelsEndpoint(options.BaseURL, options.Format)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, modelsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, errors.New("翻译 API URL 无效")
	}
	applyProbeAuth(request, options.Format, options.APIKey, modelsURL)
	if doer == nil {
		doer = DefaultDoer()
	}
	response, err := doer.Do(request)
	if err != nil {
		return nil, errors.New("无法获取模型列表，请检查 URL 和网络，或手动填写模型 ID")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf(
			"翻译服务返回 HTTP %d：%s；部分服务不提供 /models 列表，可手动填写模型 ID",
			response.StatusCode, httpStatusHint(response.StatusCode),
		)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxProbeTextBytes+1))
	if err != nil {
		return nil, errors.New("读取翻译响应失败")
	}
	if len(raw) > maxProbeTextBytes {
		return nil, errors.New("翻译响应过大")
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, errors.New("翻译服务返回格式无效")
	}
	return parseModels(root)
}

// ConnectionOptions 是 TestConnection 的请求参数；调用方已完成设置草稿校验、
// 模型 ID 非空检查与 API Key 解析。
type ConnectionOptions struct {
	// Format 是协议。
	Format Format
	// BaseURL 是 API 基址（可含当前协议的完整端点后缀）。
	BaseURL string
	// Model 是模型 ID（调用方已去空白）。
	Model string
	// APIKey 只用于本次请求，不写入日志或错误文本。
	APIKey string
	// Timeout 是本次请求与流间空闲看门狗的超时（调用方已按设置收敛）。
	Timeout time.Duration
	// Extra 是已校验的高级 JSON 对象（字段逐字下发，应用保留字段由编码器覆盖）。
	Extra map[string]any
}

// TestConnection 发送一次真实生成请求，要求模型返回 `{"ok":true}`。
//
// 与 Rust `translation_test` 一致：流式请求（ADR 0025）、Chat/Responses 显式
// `store:false`、连接检测提示词固定；失败文案按传输 / HTTP / 流内错误 /
// 非预期 JSON 分类。
func TestConnection(ctx context.Context, doer Doer, options ConnectionOptions) error {
	endpoint, err := CompletionEndpoint(options.BaseURL, options.Format)
	if err != nil {
		return err
	}
	if doer == nil {
		doer = DefaultDoer()
	}
	client, err := New(Options{
		Format:      options.Format,
		Endpoint:    endpoint,
		Model:       options.Model,
		APIKey:      options.APIKey,
		Timeout:     options.Timeout,
		IdleTimeout: options.Timeout,
		Session:     SessionID(probeSessionSeed),
		HTTPClient:  doer,
	})
	if err != nil {
		return err
	}

	// 提示词与用户输入逐字对照 Rust `translation_test`；`json!("…").to_string()`
	// 会把用户文本包成带引号的 JSON 字符串，故这里同样保留首尾引号。
	const systemPrompt = `这是连接检测。仅返回 JSON 对象 {"ok":true}，不输出其他文字。`
	userText := `"请确认服务可用。"`
	defaults := RequestDefaults(options.Extra, options.Format, len([]rune(systemPrompt))+len([]rune(userText)))
	storeFalse := false
	request := Request{
		System:           systemPrompt,
		Messages:         []Message{{Role: RoleUser, Text: userText}},
		MaxTokens:        defaults.MaxTokens,
		AdditionalParams: defaults.AdditionalParams,
	}
	if options.Format != FormatAnthropic {
		// Rust request_body 对 Chat / Responses 显式下发 store:false。
		request.Store = &storeFalse
	}
	stream, err := client.Stream(ctx, request)
	if err != nil {
		return connectionError(err, options.Timeout)
	}
	defer stream.Close()

	var text strings.Builder
	var usage Usage
	hasUsage := false
	done := false
	for {
		event, nextErr := stream.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return connectionError(nextErr, options.Timeout)
		}
		switch event.Kind {
		case EventTextDelta:
			if text.Len()+len(event.Text) > maxProbeTextBytes {
				return errors.New("翻译响应过大")
			}
			text.WriteString(event.Text)
		case EventUsage:
			usage = event.Usage
			hasUsage = true
		case EventDone:
			done = true
		}
	}
	if !done {
		return errors.New("翻译响应流中断（长请求可能被网络切断），请重试本页翻译")
	}
	if hasUsage {
		slog.Info("连接检测 token 用量",
			"input", usage.Input, "output", usage.Output, "total", usage.Input+usage.Output)
	}
	result, err := parseModelJSON(text.String())
	if err != nil {
		return err
	}
	object, _ := result.(map[string]any)
	if ok, _ := object["ok"].(bool); !ok {
		return errors.New("服务已响应，但未返回预期 JSON，请调整高级配置或更换模型")
	}
	return nil
}

// modelsEndpoint 由完成端点推导 `/models`（Rust `models_url`）：剥掉当前协议的
// 端点后缀，再拼 `/models`。
func modelsEndpoint(baseURL string, format Format) (string, error) {
	endpoint, err := CompletionEndpoint(baseURL, format)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.New("翻译 API URL 无效")
	}
	suffix := format.EndpointSuffix()
	if suffix == "" || !strings.HasSuffix(parsed.Path, suffix) {
		return "", errors.New("翻译 API URL 无效")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, suffix) + "/models"
	parsed.RawPath = ""
	return parsed.String(), nil
}

// applyProbeAuth 按协议设置鉴权头（Rust `authorized`），opencode 系网关额外带
// 稳定会话标识。
func applyProbeAuth(request *http.Request, format Format, key, endpoint string) {
	if format == FormatAnthropic {
		request.Header.Set("x-api-key", key)
		request.Header.Set("anthropic-version", AnthropicVersion)
	} else {
		request.Header.Set("authorization", "Bearer "+key)
	}
	if name, value, ok := SessionHeaderFor(endpoint, SessionID(probeSessionSeed)); ok {
		request.Header.Set(name, value)
	}
}

// parseModels 解析 `/models` 响应（Rust `parse_models`）：data 必须是数组、至多
// 2000 项；id 过滤后排序去重，空列表报错。
func parseModels(root any) ([]string, error) {
	object, _ := root.(map[string]any)
	data, ok := object["data"].([]any)
	if !ok {
		return nil, errors.New("服务未返回兼容的模型列表，可手动填写模型 ID")
	}
	if len(data) > maxModelListEntries {
		return nil, errors.New("模型列表超过 2000 项，请手动填写模型 ID")
	}
	models := make([]string, 0, len(data))
	for _, item := range data {
		entry, _ := item.(map[string]any)
		id, ok := entry["id"].(string)
		if !ok || strings.TrimSpace(id) == "" || len(id) > 256 || hasControlRune(id) {
			continue
		}
		models = append(models, id)
	}
	sort.Strings(models)
	models = slices.Compact(models)
	if len(models) == 0 {
		return nil, errors.New("服务未返回可选模型，可手动填写模型 ID")
	}
	return models, nil
}

// parseModelJSON 解析模型输出：去掉可选 ``` 围栏后要求合法 JSON
// （Rust `parse_model_json`）。
func parseModelJSON(text string) (any, error) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") {
		index := strings.Index(trimmed, "\n")
		if index < 0 {
			return nil, errors.New("模型 JSON 代码块不完整")
		}
		tail, ok := strings.CutSuffix(trimmed[index+1:], "```")
		if !ok {
			return nil, errors.New("模型 JSON 代码块不完整")
		}
		trimmed = strings.TrimSpace(tail)
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return nil, errors.New("模型未返回合法 JSON，请重试或更换模型")
	}
	return value, nil
}

// connectionError 把模型客户端错误映射为 Rust v1 探测命令的中文文案。
func connectionError(err error, timeout time.Duration) error {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		switch apiErr.Kind {
		case ErrorHTTP:
			return fmt.Errorf("翻译服务返回 HTTP %d：%s", apiErr.Status, httpStatusHint(apiErr.Status))
		case ErrorStream:
			if apiErr.Code == "1301" {
				return errors.New("翻译服务因内容审核拒绝本页（错误码 1301），未保存本次译文")
			}
			return errors.New("模型请求失败，请检查模型 ID 与高级 JSON 后重试")
		case ErrorProtocol:
			return errors.New("模型未返回合法 JSON，请重试或更换模型")
		}
	}
	if isTimeout(err) {
		return fmt.Errorf("翻译请求超时（%d 秒），可降低思考深度或调大设置里的翻译超时", int64(timeout/time.Second))
	}
	if errors.Is(err, ErrStreamTruncated) {
		return errors.New("翻译响应流中断（长请求可能被网络切断），请重试本页翻译")
	}
	if errors.As(err, &apiErr) {
		return fmt.Errorf("无法连接翻译服务（%s），请检查 URL 与网络/代理设置", transportHint(err))
	}
	return err
}

// isTimeout 判定超时：ctx 截止或底层 net 错误超时。
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}

// transportHint 把连接失败归类为可排查的成因（Rust `transport_hint`）。
func transportHint(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "no such host"), strings.Contains(text, "dns"):
		return "域名解析失败"
	case strings.Contains(text, "proxy"):
		return "代理连接失败"
	case strings.Contains(text, "connection reset"), strings.Contains(text, "reset by peer"):
		return "连接被重置"
	case strings.Contains(text, "tls"), strings.Contains(text, "x509"),
		strings.Contains(text, "certificate"), strings.Contains(text, "handshake"):
		return "TLS 握手失败"
	case strings.Contains(text, "connection refused"), strings.Contains(text, "connect"):
		return "无法建立连接"
	default:
		return "连接失败"
	}
}

// httpStatusHint 是状态码 → 排查方向（Rust `http_status_hint`）。
func httpStatusHint(status int) string {
	switch {
	case status == 401 || status == 403:
		return "请检查 API Key 是否有效"
	case status == 404:
		return "请检查 API URL 与模型 ID"
	case status == 429:
		return "请求过于频繁或额度不足，请稍后重试"
	case status >= 400 && status <= 499:
		return "请检查模型 ID、高级 JSON 与请求参数"
	default:
		return "服务端暂时不可用，请稍后重试"
	}
}

// hasControlRune 报告字符串是否含控制字符（Rust `char::is_control`）。
func hasControlRune(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
