// avatar.go 负责 auth_status 的头像缓存：i.pximg.net 有 Referer 防盗链，
// webview 直连会 403，故后端用登录态客户端代下到 `<data>/cache/`，再经
// pixiv-avatar 自定义协议给前端显示。
package auth

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// avatarFilename 取头像 URL 最后一段做缓存文件名，白名单字符过滤防路径穿越；
// 空 / 非法（含空格、百分号编码、查询串）返回 false。
func avatarFilename(rawURL string) (string, bool) {
	name := strings.TrimSpace(rawURL[strings.LastIndexByte(rawURL, '/')+1:])
	if name == "" || len(name) > 128 {
		return "", false
	}
	for i := range len(name) {
		b := name[i]
		valid := b >= 'a' && b <= 'z' ||
			b >= 'A' && b <= 'Z' ||
			b >= '0' && b <= '9' ||
			b == '.' || b == '_' || b == '-'
		if !valid {
			return "", false
		}
	}
	return name, true
}

// avatarSchemeURL 把缓存文件名转成前端可用的自定义协议 URL。
//
// Windows：WebView2 把自定义协议映射为 http://<scheme>.localhost/，必须是
// http 形态（https 会漏拦走真实 DNS）；macOS / Linux 直接注册 scheme。
func avatarSchemeURL(goos, filename string) string {
	if goos == "windows" {
		return "http://pixiv-avatar.localhost/" + filename
	}
	return "pixiv-avatar://localhost/" + filename
}

// ensureAvatarFile 确保 `<data>/cache/` 有头像缓存：有则直接返回文件名，
// 无则用登录态客户端代下（DownloadBytes 自带 pixiv Referer 过防盗链）。
func (s *Service) ensureAvatarFile(ctx context.Context, client *pixiv.Client, rawURL string) (string, bool) {
	filename, ok := avatarFilename(rawURL)
	if !ok {
		return "", false
	}
	dir := s.paths.AvatarCacheDir()
	path := filepath.Join(dir, filename)
	if _, err := os.Stat(path); err == nil {
		return filename, true
	}

	downloadCtx, cancel := context.WithTimeout(ctx, avatarDownloadTimeout)
	defer cancel()
	bytes, err := client.DownloadBytes(downloadCtx, rawURL)
	if err != nil {
		slog.Warn("头像下载失败（前端回退首字母）", "url", rawURL, "err", err)
		return "", false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Warn("头像缓存目录创建失败", "err", err)
		return "", false
	}
	if err := os.WriteFile(path, bytes, 0o644); err != nil {
		slog.Warn("头像缓存写入失败", "err", err)
		return "", false
	}
	return filename, true
}
