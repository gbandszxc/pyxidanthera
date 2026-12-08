package imgproxy

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"strings"
)

// AvatarHandler 实现 `pixiv-avatar`：从 `<data>/cache` 读取后端代下的头像。
// 只取路径最后一段（天然免疫路径穿越），MIME 按扩展名，一律 `no-store`。
func (p *ImageProxy) AvatarHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := lastPathSegment(r.URL.EscapedPath())
		if !ok || p.dataDir == "" {
			slog.Warn("头像协议拒绝可疑请求", "path", r.URL.EscapedPath())
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		path := filepath.Join(p.dataDir, "cache", name)
		slog.Info("头像协议请求", "name", name, "path", path)
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("头像协议 404", "name", name, "err", err)
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		writeStatic(w, http.StatusOK, avatarMIME(name), "no-store", data)
	})
}

// DownloadHandler 实现 `pixiv-download`：回显本地已下载的图片文件。
// 路径单次 percent-decode；Windows 剥掉协议 URL 自带的盘符前导斜杠；
// 仅 jpg/jpeg/png/webp/gif 可读，其余 403；成功缓存一天。
func (p *ImageProxy) DownloadHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := r.URL.EscapedPath()
		decoded, ok := percentDecode(rawPath)
		if !ok {
			decoded = rawPath
		}
		s := strings.TrimSpace(decoded)
		if p.windowsPaths {
			s = stripWindowsLeadingSeparators(s)
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(s), "."))
		mime := downloadMIME(ext)
		if mime == "" {
			slog.Warn("pixiv-download 协议拒绝非图片请求", "path", s)
			writeStatic(w, http.StatusForbidden, "", "no-store", nil)
			return
		}
		path := filepath.FromSlash(s)
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("pixiv-download 本地图片读取失败", "path", path, "err", err)
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		writeStatic(w, http.StatusOK, mime, "public, max-age=86400", data)
	})
}

// stripWindowsLeadingSeparators 复刻 Rust 的盘符修正循环：`/C:/x` → `C:/x`，
// 已无前导分隔符或遇到 `C:x` 形态时停止。
func stripWindowsLeadingSeparators(s string) string {
	for len(s) > 0 && (s[0] == '/' || s[0] == '\\') {
		if len(s) >= 3 {
			if c, ok := runeAt(s, 2); ok && c == ':' {
				s = s[1:]
				break
			}
		}
		if len(s) >= 2 {
			if c, ok := runeAt(s, 1); ok && c == ':' {
				break
			}
		}
		s = s[1:]
	}
	return s
}

// runeAt 返回第 idx 个 rune（从 0 起）；越界返回 false。避免为判断盘符分配切片。
func runeAt(s string, idx int) (rune, bool) {
	count := 0
	for _, r := range s {
		if count == idx {
			return r, true
		}
		count++
	}
	return 0, false
}

// lastPathSegment 复刻 Rust `Path::file_name`：按 `/` 与 `\` 切分，拒绝空串、
// `.`、`..` 与控制字符（只取最后一段，天然免疫路径穿越）。
func lastPathSegment(path string) (string, bool) {
	path = strings.TrimRight(path, "/\\")
	if path == "" {
		return "", false
	}
	if i := strings.LastIndexAny(path, "/\\"); i >= 0 {
		path = path[i+1:]
	}
	if path == "" || path == "." || path == ".." {
		return "", false
	}
	for i := range path {
		if path[i] < 0x20 || path[i] == 0x7f {
			return "", false
		}
	}
	return path, true
}

// avatarMIME 按扩展名映射头像 MIME；未知扩展名按 jpeg（与 Rust 一致）。
func avatarMIME(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	switch ext {
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

// downloadMIME 是本地已下载文件的允许类型；空串表示拒绝（403）。
func downloadMIME(ext string) string {
	switch ext {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	default:
		return ""
	}
}
