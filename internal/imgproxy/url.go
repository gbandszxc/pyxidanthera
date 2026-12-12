package imgproxy

import (
	"strings"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// percentDecode 单次 percent-decode（`%XX` → 字节，不做表单 `+`→空格转换）。
// 非法转义或结果非 UTF-8 返回 false；pximg URL 恒为 ASCII。
func percentDecode(input string) (string, bool) {
	if !strings.Contains(input, "%") {
		return input, true
	}
	out := make([]byte, 0, len(input))
	for i := 0; i < len(input); i++ {
		b := input[i]
		if b != '%' {
			out = append(out, b)
			continue
		}
		if i+2 >= len(input) {
			return "", false
		}
		hi, ok := hexValue(input[i+1])
		if !ok {
			return "", false
		}
		lo, ok := hexValue(input[i+2])
		if !ok {
			return "", false
		}
		out = append(out, hi<<4|lo)
		i += 2
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

// hexValue 解析单个十六进制字符（大小写均可）。
func hexValue(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// pathToPximgURL 把协议请求路径解析为目标 pximg URL，兼容两种形态：
// Windows 编码态（`/https%3A%2F%2Fi.pximg.net%2F...`）与 macOS/Linux 未编码态。
// 只解码一次；解析失败或白名单外返回 false（调用方回 403）。
func pathToPximgURL(path string) (string, bool) {
	raw := strings.TrimLeft(path, "/")
	if raw == "" {
		return "", false
	}
	if decoded, ok := percentDecode(raw); ok && pixiv.IsAllowedPximgURL(decoded) {
		return decoded, true
	}
	if pixiv.IsAllowedPximgURL(raw) {
		return raw, true
	}
	return "", false
}

// urlExtension 取 URL 末段最后一个 `.` 之后的扩展名：1..=8 位字母数字才可信
// （小写化），否则默认 jpg；查询串与锚点先剥离。
func urlExtension(raw string) string {
	path := raw
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		path = raw[:i]
	}
	segment := path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		segment = path[i+1:]
	}
	if i := strings.LastIndexByte(segment, '.'); i >= 0 {
		ext := segment[i+1:]
		if len(ext) > 0 && len(ext) <= 8 && allASCIIAlnum(ext) {
			return strings.ToLower(ext)
		}
	}
	return "jpg"
}

// allASCIIAlnum 判断是否全为 ASCII 字母数字（扩展名规则）。
func allASCIIAlnum(s string) bool {
	for i := range s {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9') {
			return false
		}
	}
	return true
}

// mimeForExtension 把扩展名映射为 Content-Type。
func mimeForExtension(ext string) string {
	switch ext {
	case "jpg", "jpeg":
		return "image/jpeg"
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
	case "zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}

// mimeForFilename 是缓存键/文件名 → Content-Type（取最后一个 `.` 之后）。
func mimeForFilename(filename string) string {
	i := strings.LastIndexByte(filename, '.')
	if i < 0 {
		return mimeForExtension(filename)
	}
	return mimeForExtension(filename[i+1:])
}
