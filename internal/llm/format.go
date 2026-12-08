package llm

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"
)

// AnthropicVersion 是 Anthropic Messages API 要求的版本头（当前稳定值）。
const AnthropicVersion = "2023-06-01"

// OpenCodeSessionHeader 是 opencode zen 系网关（Go 档）要求的会话标识头。
const OpenCodeSessionHeader = "x-opencode-session"

// completionPathSuffixes 是三种协议已知的端点后缀，用于把「其它协议的完整
// 端点」剥成基址后按当前协议重新拼接（ADR 0020）。
var completionPathSuffixes = []string{
	FormatChatCompletions.EndpointSuffix(),
	FormatResponses.EndpointSuffix(),
	FormatAnthropic.EndpointSuffix(),
}

// CompletionEndpoint 推导当前协议的完整端点。
//
// 输入可以是 API 基址或当前协议的完整端点；HTTP 仅允许本机模型。规则与
// Rust 侧 translation::completion_url 一致：先剥掉已知端点后缀，再按当前
// 协议拼接；基址路径为空时补 /v1。
func CompletionEndpoint(baseURL string, format Format) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || !u.IsAbs() || u.Host == "" {
		return "", fmt.Errorf("翻译 API URL 无效")
	}
	host := strings.ToLower(u.Hostname())
	local := host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]"
	scheme := strings.ToLower(u.Scheme)
	if !(scheme == "https" || scheme == "http" && local) ||
		u.Host == "" ||
		u.User != nil ||
		u.RawQuery != "" ||
		u.ForceQuery ||
		u.Fragment != "" {
		return "", fmt.Errorf("翻译 URL 须为 HTTPS（本机可用 HTTP），不能包含凭据、查询参数或片段")
	}
	path := strings.TrimRight(u.Path, "/")
	suffix := format.EndpointSuffix()
	if suffix == "" {
		return "", fmt.Errorf("翻译接口协议无效，请在设置中选择")
	}
	if !strings.HasSuffix(path, suffix) {
		for _, known := range completionPathSuffixes {
			if strings.HasSuffix(path, known) {
				path = path[:len(path)-len(known)]
				break
			}
		}
		if path == "" {
			path = "/v1" + suffix
		} else {
			path += suffix
		}
	}
	u.Path = path
	u.RawPath = ""
	return u.String(), nil
}

// NeedsSessionHeader 判定端点是否属于 opencode zen 系网关；只有这些主机
// 需要（且应当收到）会话标识头。
func NeedsSessionHeader(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(u.Hostname()), "opencode")
}

// SessionID 把种子映射为稳定 UUID 形态：SHA-256 前 16 字节转
// 8-4-4-4-12 十六进制。同一 seed 跨进程与重启恒定——网关的 prompt 缓存与
// 路由依赖这种稳定性（ADR 0021）。
func SessionID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	hex := fmt.Sprintf("%x", sum[:16])
	return hex[0:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:32]
}

// SessionHeaderFor 仅当端点 host 含 opencode 时返回会话头，其它 host 返回
// ok=false（不发送无用头）。
func SessionHeaderFor(endpoint, session string) (name, value string, ok bool) {
	if !NeedsSessionHeader(endpoint) {
		return "", "", false
	}
	return OpenCodeSessionHeader, session, true
}
