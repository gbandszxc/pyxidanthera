package pixiv

import "strings"

// isAllowedPximgURL 复刻 Rust image_proxy 的下载白名单：仅 ASCII、无控制字符/
// 反斜杠、https、无 userinfo/percent authority、端口 443、主机名以
// `.pximg.net` 结尾（DNS 标签边界，防 evilpximg.net）。
func isAllowedPximgURL(raw string) bool {
	if len(raw) < 8 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b < 0x21 || b == 0x7f || b == '\\' || b >= 0x80 {
			return false
		}
	}
	if !strings.EqualFold(raw[:8], "https://") {
		return false
	}
	rest := raw[8:]
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if strings.ContainsAny(authority, "@%") {
		return false
	}
	if i := strings.LastIndexByte(authority, ':'); i >= 0 && authority[i+1:] != "443" {
		return false
	}
	host := authority
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	return strings.HasSuffix(strings.ToLower(host), ".pximg.net")
}

// IsPixivCookieDomain 判断 Cookie 域是否属于 pixiv.net（含前导点的子域形式）。
// 按 DNS 标签边界匹配，避免把 evilpixiv.net / pixiv.net.evil.com 的 Cookie
// 带入登录会话。供 auth 包从 CDP Storage.getCookies 提取 Cookie 时复用。
func IsPixivCookieDomain(domain string) bool {
	d := strings.TrimLeft(domain, ".")
	if strings.EqualFold(d, "pixiv.net") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(d), ".pixiv.net")
}
