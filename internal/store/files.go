// files.go 收拢删除记录时附带的文件清理与历史列表的文件探测。
// Rust 版把这些逻辑内联在 db.rs 的删除/行映射里，行为要点一致：
// 文件缺失不算错误（不打断删除），其它删除错误只记日志。

package store

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"unicode/utf8"
)

// removeFile 删除单个文件；不存在时静默，其它错误记警告（Rust `remove_file` 语义）。
func removeFile(path string) {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("删除文件失败", "path", path, "error", err)
	}
}

// fileExists 判断路径是否已存在（文件或目录，等价 Rust `Path::exists()`）。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pathExtension 返回小写扩展名；Rust `Path::extension()` 的 None 情形
// （无点、点结尾、点开头）一律返回空串。
func pathExtension(p string) string {
	base := p
	if i := strings.LastIndexAny(base, `\/`); i >= 0 {
		base = base[i+1:]
	}
	i := strings.LastIndex(base, ".")
	if i <= 0 || i == len(base)-1 {
		return ""
	}
	return strings.ToLower(base[i+1:])
}

// isImagePath 判断是否为历史封面可用的图片扩展名。
func isImagePath(p string) bool {
	switch pathExtension(p) {
	case "jpg", "jpeg", "png", "webp", "gif":
		return true
	}
	return false
}

// readNovelPreview 读取小说文件开头 1024 字节，取前 6 个非空行拼成最多 180 字符的预览；
// 文件不可读、为空或无有效行时返回 nil（Rust `read_novel_preview` 语义）。
func readNovelPreview(path string) *string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	buf := make([]byte, 1024)
	n, err := f.Read(buf)
	if err != nil || n == 0 {
		return nil
	}
	// Rust 用 from_utf8_lossy：非法 UTF-8 以 U+FFFD 取代，避免把坏字节原样带出。
	text := strings.ToValidUTF8(string(buf[:n]), "\uFFFD")

	cleaned := make([]string, 0, 8)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}

	combined := ""
	for i, line := range cleaned {
		if i == 6 {
			break
		}
		if combined != "" {
			combined += "\n"
		}
		combined += line
		if utf8.RuneCountInString(combined) >= 180 {
			break
		}
	}
	if r := []rune(combined); len(r) > 180 {
		combined = string(r[:180])
	}
	return &combined
}
