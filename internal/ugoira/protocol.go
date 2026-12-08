package ugoira

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FrameHandler 实现 `pixiv-ugoira`：读取 `<cache_img_root>/ugoira/<id>/<file>`。
// 第 1 段必须是正整数作品 id；文件名取最后一段并走与写入侧同一个
// SanitizeFrameName——`..` / 多段 / 控制字符 / Windows 非法字符一律 400。
// 帧目录会因重新解包被清空重写，响应一律 `no-store`。
func (u *Ugoira) FrameHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uriPath := r.URL.EscapedPath()
		segments := strings.Split(strings.TrimLeft(uriPath, "/"), "/")
		id, err := strconv.ParseInt(segments[0], 10, 64)
		if err != nil || id <= 0 {
			slog.Warn("动图协议拒绝可疑请求", "path", uriPath)
			writeNoStore(w, http.StatusBadRequest, "", nil)
			return
		}
		name, ok := lastPathSegment(uriPath)
		if !ok {
			slog.Warn("动图协议拒绝可疑请求", "path", uriPath)
			writeNoStore(w, http.StatusBadRequest, "", nil)
			return
		}
		name, ok = SanitizeFrameName(name)
		if !ok {
			slog.Warn("动图协议拒绝可疑请求", "path", uriPath)
			writeNoStore(w, http.StatusBadRequest, "", nil)
			return
		}

		root := filepath.Join(u.cacheRoot, "ugoira", strconv.FormatInt(id, 10))
		path := filepath.Join(root, name)
		if filepath.Dir(path) != root {
			slog.Warn("动图协议拒绝越界路径", "path", uriPath)
			writeNoStore(w, http.StatusBadRequest, "", nil)
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("动图协议 404", "id", id, "name", name, "err", err)
			writeNoStore(w, http.StatusNotFound, "", nil)
			return
		}
		writeNoStore(w, http.StatusOK, frameMIME(name), data)
	})
}

// lastPathSegment 复刻 Rust `Path::file_name`：按 `/` 与 `\` 切分，拒绝空串、
// `.`、`..` 与控制字符；只取最后一段，天然免疫路径穿越。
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

// frameMIME 按扩展名映射帧 MIME（含 bmp/avif，未知扩展名按 jpeg，与 Rust 一致）。
func frameMIME(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	switch ext {
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	case "bmp":
		return "image/bmp"
	case "avif":
		return "image/avif"
	default:
		return "image/jpeg"
	}
}

// writeNoStore 写出本地协议响应：Content-Type 为空时不设置，统一禁缓存。
func writeNoStore(w http.ResponseWriter, status int, contentType string, data []byte) {
	h := w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if len(data) > 0 {
		_, _ = w.Write(data)
	}
}
