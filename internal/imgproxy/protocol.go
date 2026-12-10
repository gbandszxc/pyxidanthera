package imgproxy

import (
	"io"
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

// AllowLocalImage 登记历史记录、原生文件选择或拖放提供的本地图片。
func (p *ImageProxy) AllowLocalImage(path string) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || localImageMIME(path) == "" {
		return
	}
	metadata, err := os.Stat(path)
	if err != nil || !metadata.Mode().IsRegular() {
		return
	}
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
		p.localImages.Store(path, info)
	}
}

// DownloadHandler 仅回显本次会话已登记的本地图片。
func (p *ImageProxy) DownloadHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if p.windowsPaths {
			path = strings.TrimPrefix(path, "/")
		}
		path = filepath.Clean(path)
		mime := localImageMIME(path)
		if mime == "" {
			writeStatic(w, http.StatusForbidden, "", "no-store", nil)
			return
		}
		approved, ok := p.localImages.Load(path)
		if !ok {
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		defer file.Close()
		// 确认打开的还是登记时的文件，避免路径事后替换或改指向其他文件。
		info, err := file.Stat()
		if err != nil || !os.SameFile(approved.(os.FileInfo), info) {
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		data, err := io.ReadAll(file)
		if err != nil {
			writeStatic(w, http.StatusNotFound, "", "no-store", nil)
			return
		}
		writeStatic(w, http.StatusOK, mime, "no-store", data)
	})
}

func localImageMIME(path string) string {
	return downloadMIME(strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")))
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
