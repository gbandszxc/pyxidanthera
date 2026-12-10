// Package imgproxy 实现 `pixiv-img` 自定义协议：pximg CDN 图片代理 + 磁盘缓存，
// 以及 `pixiv-avatar` / `pixiv-download` 两个本地文件回显协议。
//
// 契约见 `docs/SPEC.md` §3.4 与 ADR 0028 / 0045：单次 percent-decode、pximg
// 白名单、同 URL 在途合并（单飞）、`<data>/cache/img` 磁盘缓存、按设置实时
// 读取上限的三档分区淘汰（ADR 0028）、成功响应
// `Cache-Control: public, max-age=31536000, immutable`。
//
// 设计约束：
//   - 本包不依赖 AppState：缓存目录、数据目录、HTTP 客户端与上限函数全部由
//     选项注入，纯逻辑可离线单测；
//   - CDN 下载使用 `pixiv.Client.DownloadBytesUngated`（不带凭据、自带 Referer），
//     由本包的并发闸门限制到 10；同一 URL 的并发冷启动只回源一次；
//   - 响应先于缓存落盘返回，落盘在后台完成；磁盘维护与写入串行，临时文件
//     rename 原子提交，淘汰永不删除刚写入的文件；
//   - 日志不打印 cookie / token；URL 只经 `maskURL` 去掉查询串后进日志。
package imgproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
)

const (
	// DefaultMaxCacheBytes 是图片磁盘缓存上限缺省值（512 MiB）：设置层未就绪
	// 时的兜底，正常运行时上限来自设置 `image_cache_max_mib`。
	DefaultMaxCacheBytes int64 = config.DefaultImageCacheMaxMiB << 20

	// cdnMaxConcurrentDownloads 是 CDN 图片并发上限（独立于 ajax 限速）。
	cdnMaxConcurrentDownloads = 10
	// downloadTimeout 是单张图片逻辑下载的总预算（覆盖全部重试与退避）。
	downloadTimeout = 15 * time.Second
	// cachePendingLimit 是慢磁盘时最多保留的后台缓存响应数；满后跳过缓存。
	cachePendingLimit = 10
)

// retryDelays 是首次失败后的重试退避，长度即额外重试次数（对齐 Rust）。
var retryDelays = [...]time.Duration{200 * time.Millisecond, 500 * time.Millisecond}

// Option 注入图片代理的依赖。
type Option func(*ImageProxy)

// WithCacheDir 设置图片磁盘缓存目录（通常为 `<data>/cache/img`）。
func WithCacheDir(dir string) Option {
	return func(p *ImageProxy) {
		if dir != "" {
			p.cacheDir = dir
		}
	}
}

// WithDataDir 设置用户数据目录：`pixiv-avatar` 从 `<data>/cache` 读取，
// 且未显式设置缓存目录时默认使用 `<data>/cache/img`。
func WithDataDir(dir string) Option {
	return func(p *ImageProxy) {
		if dir != "" {
			p.dataDir = dir
		}
	}
}

// WithClient 注入 pixiv 客户端（默认惰性构造无 cookie 客户端，与 Rust 一致）。
func WithClient(client *pixiv.Client) Option {
	return func(p *ImageProxy) {
		if client != nil {
			p.client = client
		}
	}
}

// WithMaxBytes 注入缓存上限读取函数，每次请求实时调用（跟随设置变更）。
func WithMaxBytes(maxBytes func() int64) Option {
	return func(p *ImageProxy) {
		if maxBytes != nil {
			p.maxBytes = maxBytes
		}
	}
}

// WithCDNConcurrency 设置 CDN 下载并发上限（测试或受限环境用）。
func WithCDNConcurrency(n int) Option {
	return func(p *ImageProxy) {
		if n > 0 {
			p.cdnGate = make(chan struct{}, n)
		}
	}
}

// ImageProxy 持有四个自定义协议处理器共享的缓存配置与在途下载表。
type ImageProxy struct {
	cacheDir string
	dataDir  string

	client    *pixiv.Client
	clientOnc sync.Once
	clientErr error
	// newClient 是惰性客户端构造器；默认构造无 cookie 客户端，测试可替换以
	// 覆盖「并发首次请求只初始化一次」的路径（WithClient 注入时不会调用）。
	newClient func() (*pixiv.Client, error)

	maxBytes func() int64

	// windowsPaths 表示按 Windows 路径语义修正盘符（默认取运行时平台）。
	windowsPaths bool
	localImages  sync.Map // 绝对路径 → 授权时的 os.FileInfo

	cdnGate chan struct{}
	pending chan struct{}
	writeMu sync.Mutex

	inflightMu sync.Mutex
	inflight   map[string]*inflightEntry
}

// inflightEntry 是同 URL 在途下载的合并点：data/err 在 close(done) 前一次性
// 写入，等待者通过 channel close 的 happens-before 读取，无需额外锁。
type inflightEntry struct {
	done chan struct{}
	data []byte
	err  error
}

// New 构造图片代理。零参调用合法：缓存目录回落到临时目录、上限为默认值、
// HTTP 客户端在首次需要时惰性构造。
func New(opts ...Option) *ImageProxy {
	p := &ImageProxy{
		cdnGate:      make(chan struct{}, cdnMaxConcurrentDownloads),
		pending:      make(chan struct{}, cachePendingLimit),
		inflight:     make(map[string]*inflightEntry),
		windowsPaths: runtime.GOOS == "windows",
		newClient:    func() (*pixiv.Client, error) { return pixiv.NewClient(nil) },
	}
	for _, opt := range opts {
		opt(p)
	}
	if p.cacheDir == "" {
		if p.dataDir != "" {
			p.cacheDir = filepath.Join(p.dataDir, "cache", "img")
		} else {
			p.cacheDir = filepath.Join(os.TempDir(), "pixiv-tool-img-cache")
		}
	}
	p.cacheDir = filepath.Clean(p.cacheDir)
	return p
}

// MaxCacheBytes 把设置值（MiB）换算为字节；越界值夹回合法区间。
func MaxCacheBytes(mib int64) int64 {
	return min(max(mib, config.ImageCacheMinMiB), config.ImageCacheMaxMiB) << 20
}

// ServeHTTP 实现 `pixiv-img`：解析单次编码的路径 → 白名单校验 → 磁盘命中 /
// 在途合并回源 → 统一响应头。403 白名单外、404 CDN 无此文件、502 下载失败。
func (p *ImageProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target, ok := pathToPximgURL(r.URL.EscapedPath())
	if !ok {
		slog.Warn("pixiv-img 403：目标不在 pximg 白名单")
		writeStatic(w, http.StatusForbidden, "text/plain; charset=utf-8", "no-store", nil)
		return
	}
	slog.Debug("pixiv-img 目标", "url", maskURL(target))

	key := cacheKey(target)
	cachePath := filepath.Join(p.cacheDir, key)
	if data, err := os.ReadFile(cachePath); err == nil {
		slog.Info("图片缓存命中", "path", cachePath)
		writeStatic(w, http.StatusOK, mimeForFilename(key), "public, max-age=31536000, immutable", data)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("图片缓存读取失败（回源）", "err", err)
	}

	data, err := p.coalesce(r.Context(), target, cachePath, p.currentMaxBytes())
	if err != nil {
		if errors.Is(err, context.Canceled) {
			slog.Debug("pixiv-img 请求已取消", "url", maskURL(target))
			return
		}
		if errors.Is(err, pixiv.ErrNotFound) {
			slog.Warn("pixiv-img 404：CDN 无此文件")
			writeStatic(w, http.StatusNotFound, "text/plain; charset=utf-8", "no-store", nil)
			return
		}
		slog.Warn("pixiv-img 502：图片下载失败", "err", err)
		writeStatic(w, http.StatusBadGateway, "text/plain; charset=utf-8", "no-store", nil)
		return
	}
	writeStatic(w, http.StatusOK, mimeForFilename(key), "public, max-age=31536000, immutable", data)
}

// coalesce 把同一 URL 的并发请求合并为一次下载；所有调用者共享同一字节切片。
// 缓存写入在后台完成，期间新请求仍合并到同一条目（避免重复回源）。
func (p *ImageProxy) coalesce(ctx context.Context, target, cachePath string, maxBytes int64) ([]byte, error) {
	p.inflightMu.Lock()
	entry, ok := p.inflight[target]
	if !ok {
		entry = &inflightEntry{done: make(chan struct{})}
		p.inflight[target] = entry
	}
	p.inflightMu.Unlock()
	if !ok {
		go p.fetchAndCache(entry, target, cachePath, maxBytes)
	}

	select {
	case <-entry.done:
		return entry.data, entry.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchAndCache 执行一次逻辑下载（含重试与退避），成功后尽量落盘并修剪缓存。
// 先发布结果再落盘：调用者立即拿到字节，等待者共享同一结果；条目在落盘结束
// 后才从在途表移除，因此写盘期间的新请求不会再触发下载。
func (p *ImageProxy) fetchAndCache(entry *inflightEntry, target, cachePath string, maxBytes int64) {
	data, err := p.downloadWithRetry(target)
	entry.data, entry.err = data, err
	close(entry.done)

	if err == nil && p.tryAcquirePending() {
		p.writeMu.Lock()
		if werr := writeCacheFile(cachePath, data); werr != nil {
			slog.Warn("图片缓存写入失败（已返回字节）", "err", werr)
		} else {
			slog.Info("图片已缓存", "path", cachePath)
			trimCache(filepath.Dir(cachePath), cachePath, maxBytes)
		}
		p.writeMu.Unlock()
		<-p.pending
	}

	p.inflightMu.Lock()
	if p.inflight[target] == entry {
		delete(p.inflight, target)
	}
	p.inflightMu.Unlock()
}

// downloadWithRetry 占一个 CDN 许可后最多尝试 3 次（首次 + 两次退避重试），
// 全程受 downloadTimeout 约束；404 / 认证失败 / 429 为终止态不重试。
func (p *ImageProxy) downloadWithRetry(target string) ([]byte, error) {
	client, err := p.httpClient()
	if err != nil {
		return nil, err
	}
	p.cdnGate <- struct{}{}
	defer func() { <-p.cdnGate }()

	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt <= len(retryDelays); attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(retryDelays[attempt-1]):
			case <-ctx.Done():
				return nil, fmt.Errorf("图片下载超时: %w", ctx.Err())
			}
		}
		data, err := client.DownloadBytesUngated(ctx, target)
		if err == nil {
			return data, nil
		}
		if !shouldRetry(err) {
			return nil, err
		}
		slog.Debug("图片下载失败，退避后重试", "url", maskURL(target), "err", err)
		lastErr = err
	}
	if lastErr == nil {
		lastErr = &pixiv.PixivError{Kind: pixiv.KindNetwork, Detail: "图片下载失败"}
	}
	return nil, lastErr
}

// httpClient 惰性构造进程级共享的无 cookie 客户端（含 TLS 指纹与 Referer）。
// 所有对 client/clientErr 的读写都必须经过 Once：Do 返回后才有 happens-before，
// 因而并发首次请求安全（WithClient 注入的 client 在窗口开始前写入，见 New）。
func (p *ImageProxy) httpClient() (*pixiv.Client, error) {
	p.clientOnc.Do(func() {
		if p.client == nil {
			p.client, p.clientErr = p.newClient()
		}
	})
	if p.clientErr != nil {
		return nil, fmt.Errorf("构造 HTTP 客户端失败: %w", p.clientErr)
	}
	return p.client, nil
}

// shouldRetry 判定错误是否值得重试；终止态（404 / 认证 / 429）不重试。
func shouldRetry(err error) bool {
	return !(errors.Is(err, pixiv.ErrNotFound) ||
		errors.Is(err, pixiv.ErrAuth) ||
		errors.Is(err, pixiv.ErrRateLimit))
}

// currentMaxBytes 读取实时上限；函数缺失或返回非正值时回落默认值。
func (p *ImageProxy) currentMaxBytes() int64 {
	if p.maxBytes != nil {
		if n := p.maxBytes(); n > 0 {
			return n
		}
	}
	return DefaultMaxCacheBytes
}

// tryAcquirePending 尝试占一个后台缓存许可；队列满时放弃缓存（仍返回图片）。
func (p *ImageProxy) tryAcquirePending() bool {
	select {
	case p.pending <- struct{}{}:
		return true
	default:
		return false
	}
}

// writeCacheFile 先写同目录临时文件再 rename，避免读到半张图片。
func writeCacheFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".img-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmpPath, path)
	}
	if werr != nil {
		_ = os.Remove(tmpPath)
	}
	return werr
}

// maskURL 去掉查询串与片段，日志里不得出现可能带签名的 CDN 参数。
func maskURL(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

// cacheKey 是完整 URL 的 SHA-256 hex + 原扩展名（`<64hex>.<ext>`）。
func cacheKey(target string) string {
	sum := sha256.Sum256([]byte(target))
	return hex.EncodeToString(sum[:]) + "." + urlExtension(target)
}

// writeStatic 写出固定响应：Content-Type 为空时不设置（对齐 Rust 的 400/404）。
func writeStatic(w http.ResponseWriter, status int, contentType, cacheControl string, data []byte) {
	h := w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("Cache-Control", cacheControl)
	w.WriteHeader(status)
	if len(data) > 0 {
		_, _ = w.Write(data)
	}
}
