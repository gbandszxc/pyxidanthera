// HTTP 请求构造与文件预检：端点查询串、multipart 字节流、百分号编码与
// 错误文本脱敏。所有函数离线可测；只有 perform 会真正发出请求。
package saucenao

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/gbandszxc/Pyxidanthera/internal/fingerprint"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// RequestTimeout 是单请求总超时（Rust `REQUEST_TIMEOUT_SECS = 30`）。
const RequestTimeout = 30 * time.Second

// MaxFileBytes 是本地文件大小上限 10MB（保守预检值，服务端真实上限未公开）。
const MaxFileBytes int64 = 10 * 1024 * 1024

// allowedExts 是扩展名白名单及对应的 multipart Content-Type
// （webp 未验证但放行，服务端报错走错误分类）。
var allowedExts = map[string]string{
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
}

// client 返回底层 HTTP 客户端：未注入时惰性构造 Chrome147 指纹客户端
// （无 cookie、系统代理，30s 总超时）；构造失败的错误被缓存复用。
func (s *Service) client() (*http.Client, error) {
	s.clientOnce.Do(func() {
		if s.httpClient != nil {
			return
		}
		client, err := fingerprint.New()
		if err != nil {
			s.clientErr = fmt.Errorf("创建 HTTP 客户端失败: %w", err)
			return
		}
		client.Timeout = RequestTimeout
		s.httpClient = client
	})
	if s.clientErr != nil {
		return nil, s.clientErr
	}
	return s.httpClient, nil
}

// perform 构造并发送请求，返回 HTTP 状态码与响应体文本。
// 日志只记来源通道 / 字节数与状态码，绝不记带 api_key 的 URL。
func (s *Service) perform(ctx context.Context, client *http.Client, sourceType, source string, numres int64, apiKey string) (int, string, error) {
	query := fmt.Sprintf("?output_type=2&db=999&numres=%d&api_key=%s",
		numres, percentEncode(apiKey))

	var (
		req     *http.Request
		err     error
		fileLen int
	)
	switch sourceType {
	case "url":
		// url 通道：公网图片直链，GET `url=`（percent-encoded）。
		target := s.endpoint + query + "&url=" + percentEncode(source)
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	case "file":
		// file 通道：本地文件字节，POST multipart `file` 字段（api_key 等在 query）。
		ext, precheckErr := precheckFile(source)
		if precheckErr != nil {
			return 0, "", precheckErr
		}
		contents, readErr := os.ReadFile(source)
		if readErr != nil {
			return 0, "", fmt.Errorf("读取图片文件失败: %w", readErr)
		}
		boundary, boundaryErr := newBoundary()
		if boundaryErr != nil {
			return 0, "", fmt.Errorf("创建 multipart 边界失败: %w", boundaryErr)
		}
		payload := buildMultipartBody("upload."+ext, mimeForExt(ext), contents, boundary)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+query, bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("content-type", "multipart/form-data; boundary="+boundary)
		}
		fileLen = len(contents)
	default:
		return 0, "", fmt.Errorf("不支持的来源类型: %s（仅 file|url）", sourceType)
	}
	if err != nil {
		return 0, "", fmt.Errorf("SauceNAO 请求失败: %s", sanitizeErrorText(err.Error()))
	}
	req.Header.Set("user-agent", pixiv.UserAgent)
	req.Header.Set("accept-language", pixiv.AcceptLanguage)

	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("SauceNAO 请求失败: %s", sanitizeErrorText(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	status := resp.StatusCode
	if sourceType == "file" {
		slog.Info("SauceNAO search(file)", "bytes", fileLen, "status", status)
	} else {
		slog.Info("SauceNAO search(url)", "status", status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", fmt.Errorf("SauceNAO 请求失败: %s", sanitizeErrorText(err.Error()))
	}
	return status, string(data), nil
}

// precheckFile 校验存在性 / 普通文件 / 扩展名白名单 / 大小上限，返回小写扩展名。
func precheckFile(source string) (string, error) {
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("图片文件不存在: %s", source)
	}
	ext := extensionOf(source)
	if _, ok := allowedExts[ext]; !ok {
		shown := ext
		if shown == "" {
			shown = "<无扩展名>"
		}
		return "", fmt.Errorf("不支持的图片格式: %s（仅 png/jpg/jpeg/gif/webp）", shown)
	}
	if info.Size() > MaxFileBytes {
		return "", errors.New("图片文件超过 10MB 上限")
	}
	return ext, nil
}

// extensionOf 取小写扩展名（不含点），对齐 Rust `Path::extension`：
// 文件名为 `.png` 这类单点隐藏文件时视为无扩展名。
func extensionOf(source string) string {
	base := filepath.Base(source)
	if base == "." || base == string(filepath.Separator) || base == "/" || base == `\` {
		return ""
	}
	if strings.HasPrefix(base, ".") && !strings.Contains(base[1:], ".") {
		return ""
	}
	ext := filepath.Ext(base)
	if ext == "" {
		return ""
	}
	return strings.ToLower(ext[1:])
}

// mimeForExt 返回扩展名对应的 multipart Content-Type。
func mimeForExt(ext string) string {
	if mime, ok := allowedExts[ext]; ok {
		return mime
	}
	return "application/octet-stream"
}

// percentEncode 是 RFC 3986 query 值百分号编码：unreserved 字符
// （字母数字 `-_.~`）保留，其余按 UTF-8 字节转 `%XX`（大写十六进制）。
// 与 net/url.QueryEscape 的差异：空格编码为 %20 而不是 +，覆盖 api_key 与图片 URL。
func percentEncode(input string) string {
	const hexDigits = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(input))
	for i := range len(input) {
		b := input[i]
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z',
			b >= '0' && b <= '9',
			b == '-', b == '_', b == '.', b == '~':
			builder.WriteByte(b)
		default:
			builder.WriteByte('%')
			builder.WriteByte(hexDigits[b>>4])
			builder.WriteByte(hexDigits[b&0x0f])
		}
	}
	return builder.String()
}

// newBoundary 返回随机 multipart boundary（128-bit，小写十六进制）。
// 前缀与 Rust 一致，总长 40（RFC 2046 上限 70）。
func newBoundary() (string, error) {
	var seed [16]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return "", err
	}
	return "pixivtool" + hex.EncodeToString(seed[:]), nil
}

// buildMultipartBody 手动构造 single `file` 字段的 multipart/form-data 字节流；
// filename 固定 ASCII 名（原文件名可能含非 ASCII / 引号，规避 header 转义问题）。
func buildMultipartBody(filename, mime string, contents []byte, boundary string) []byte {
	body := make([]byte, 0, len(contents)+256)
	body = append(body, fmt.Sprintf(
		"--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n",
		boundary, filename, mime,
	)...)
	body = append(body, contents...)
	body = append(body, fmt.Sprintf("\r\n--%s--\r\n", boundary)...)
	return body
}

// sanitizeErrorText 剥掉错误文本中首个 `?` 之后的查询串：wreq/Go 的网络错误
// 可能内嵌完整请求 URL（query 含 api_key），安全边界是报错不出现凭据原文。
func sanitizeErrorText(text string) string {
	if i := strings.IndexByte(text, '?'); i >= 0 {
		text = text[:i]
	}
	return strings.TrimRightFunc(text, unicode.IsSpace)
}

// recordHistory 在成功搜索后写入历史（同 source 覆写置顶）；数据库未注入或
// 写入失败都只降级打日志，不阻断已成功的搜索结果。
func (s *Service) recordHistory(ctx context.Context, sourceType, source string, resultCount int) {
	if s.db == nil {
		return
	}
	entry := &store.SaucenaoSearchHistoryEntry{
		SourceType:  sourceType,
		Source:      source,
		Label:       historyLabel(sourceType, source),
		ResultCount: int64(resultCount),
		SearchedAt:  store.NowISO(),
	}
	if err := s.db.RecordSaucenaoSearchHistory(ctx, entry); err != nil {
		slog.Warn("记录以图识图搜索历史失败", "err", err)
	}
}

// historyLabel 是历史条目展示标签：file 取文件名（含扩展名，取不到回退原路径），
// url 原样。
func historyLabel(sourceType, source string) string {
	if sourceType != "file" {
		return source
	}
	base := filepath.Base(source)
	if base == "" || base == "." || base == string(filepath.Separator) || base == "/" || base == `\` {
		return source
	}
	return base
}
