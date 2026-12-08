// cookies.go 是登录 Cookie 的纯过滤逻辑，逐条对齐 Rust
// `auth/browser_login.rs` 与 `auth/webview_login.rs` 的同名函数（离线可测）。
package auth

import (
	"net/url"
	"strings"
)

// sessionCookie 是 CDP Storage.getCookies 与 MyGo Session 快照共用的最小字段集。
type sessionCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
}

// cookieKey 是 PHPSESSID 的精确身份 (name, domain, path)；
// 过期覆盖删除必须逐字段匹配原条目。
type cookieKey struct {
	Name   string
	Domain string
	Path   string
}

// isPixivCookieDomain 按 DNS 标签边界匹配 pixiv.net 及其子域，并剥掉前导点。
// 避免把 evilpixiv.net / pixiv.net.evil.com 的同名 Cookie 带入会话。
func isPixivCookieDomain(domain string) bool {
	domain = strings.TrimLeft(domain, ".")
	domain = strings.ToLower(domain)
	return domain == "pixiv.net" || strings.HasSuffix(domain, ".pixiv.net")
}

// extractPixivCookies 从全量 Cookie 快照提取 pixiv 域的非空 Cookie。
func extractPixivCookies(cookies []sessionCookie) map[string]string {
	out := make(map[string]string)
	for _, cookie := range cookies {
		if isPixivCookieDomain(cookie.Domain) && cookie.Name != "" && cookie.Value != "" {
			out[cookie.Name] = cookie.Value
		}
	}
	return out
}

// pixivSessionCookieKeys 提取 pixiv 域 PHPSESSID 的精确身份；缺/空 path 视为 "/"。
func pixivSessionCookieKeys(cookies []sessionCookie) []cookieKey {
	keys := make([]cookieKey, 0, len(cookies))
	for _, cookie := range cookies {
		if cookie.Name != "PHPSESSID" || cookie.Domain == "" || !isPixivCookieDomain(cookie.Domain) {
			continue
		}
		path := cookie.Path
		if path == "" {
			path = "/"
		}
		keys = append(keys, cookieKey{Name: cookie.Name, Domain: cookie.Domain, Path: path})
	}
	return keys
}

// cdpTargetInfo 是 Target.getTargets 的 targetInfos 元素。
type cdpTargetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
}

// hasPixivMainTarget 判断页面目标是否已跳回 pixiv 主站（page 类型；
// host ∈ {pixiv.net, www.pixiv.net}）。accounts.pixiv.net 登录/验证码阶段不算。
func hasPixivMainTarget(targets []cdpTargetInfo) bool {
	for _, target := range targets {
		if target.Type != "page" {
			continue
		}
		if host, ok := urlHost(target.URL); ok && isPixivMainHost(host) {
			return true
		}
	}
	return false
}

// isPixivMainHost 报告 host 是否为 pixiv 主站（webview 登录轮询门禁复用）。
func isPixivMainHost(host string) bool {
	return host == "pixiv.net" || host == "www.pixiv.net"
}

// urlHost 把 URL 归一为小写主机名（剥 scheme / 用户信息段 / 端口），
// 等价 Python urlparse().hostname；无 scheme 或空主机返回 false。
func urlHost(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", false
	}
	return host, true
}

// allowPixivNavigation 是登录 / reCAPTCHA 未受信任窗口的导航放行规则：
// 只允许 https 的 pixiv.net 域（含子域），其余导航一律取消。
// 登录流程需要 accounts.pixiv.net → pixiv.net 的跳转；第三方页面不能把用户带离 pixiv。
func allowPixivNavigation(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "pixiv.net" || strings.HasSuffix(host, ".pixiv.net")
}
