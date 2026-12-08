// Package ugoira 实现 ugoira（pixiv 动图）帧管线：元数据解析 → zip 下载与
// 白名单解包 → 本地帧缓存 → `pixiv-ugoira` 协议回显 → GIF 编码。
//
// 行为以 Rust `src-tauri/src/ugoira.rs`、`core/ugoira_gif.rs` 与
// `src-tauri/src/lib.rs:108-167` 为规格：zip URL 取 `src`（600×600 预览）优先，
// 缓存目录 `<cache_img_root>/ugoira/<id>/`，目录最多保留 12 个作品；解包只写
// meta frames 白名单内的单段文件名，杜绝路径穿越；GIF 无限循环、
// `DisposalMethod::Background`、delay `(ms+5)/10` clamp 1..65535。
//
// 设计约束：缓存根目录由调用方传入；帧名净化与解包全部可离线单测；
// zip 条目名不可信，日志用 `%q` 记录；不打印 cookie / token 与带签名的 URL。
package ugoira

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gbandszxc/pixiv-tool/internal/pixiv"
)

const (
	// FrameScheme 是动图帧自定义协议名（Windows 走 `http://pixiv-ugoira.localhost/`）。
	FrameScheme = "pixiv-ugoira"
	// defaultFrameDelayMS 是 frames 条目缺 delay（或非正数）时的兜底帧间隔。
	defaultFrameDelayMS int64 = 100
	// maxCachedArtworks 是 `<cache_img_root>/ugoira/` 下保留的作品目录数上限。
	maxCachedArtworks = 12
	// manifestFile 是单个作品目录内的缓存清单文件名。
	manifestFile = "manifest.json"
	// manifestTmpFile 是清单临时文件名（写完 rename，避免半截 JSON）。
	manifestTmpFile = "manifest.json.tmp"
)

// Frame 是一帧的文件名与停留毫秒数（也就是缓存清单条目）。
type Frame struct {
	File  string `json:"file"`
	Delay int64  `json:"delay"`
}

// Frames 是一次播放所需的帧序列及其磁盘位置。
type Frames struct {
	// ArtworkID 是作品 id，用于生成 `pixiv-ugoira` URL。
	ArtworkID int64
	// Dir 是帧文件所在目录（`<cache_img_root>/ugoira/<id>`）。
	Dir string
	// Items 按播放顺序排列。
	Items []Frame
}

// PlaybackFrame 是前端 `<img src>` 可直接使用的帧。
type PlaybackFrame struct {
	Src   string `json:"src"`
	Delay int64  `json:"delay"`
}

// Playback 是 `ugoira_frames` 命令的返回形状。
//
// Width/Height 恒为 null：帧图尺寸由前端按 naturalWidth 读取，后端不解码。
type Playback struct {
	Frames []PlaybackFrame `json:"frames"`
	Width  *int64          `json:"width"`
	Height *int64          `json:"height"`
}

// Playback 构造前端播放所需的帧序列（含 `pixiv-ugoira` 协议 URL）。
func (f *Frames) Playback() Playback {
	frames := make([]PlaybackFrame, 0, len(f.Items))
	for _, item := range f.Items {
		frames = append(frames, PlaybackFrame{
			Src:   FrameURL(f.ArtworkID, item.File),
			Delay: item.Delay,
		})
	}
	return Playback{Frames: frames}
}

// FramePaths 返回按帧序排列的帧文件绝对/缓存路径。
func (f *Frames) FramePaths() []string {
	paths := make([]string, 0, len(f.Items))
	for _, item := range f.Items {
		paths = append(paths, filepath.Join(f.Dir, item.File))
	}
	return paths
}

// Delays 返回按帧序排列的停留毫秒数。
func (f *Frames) Delays() []int64 {
	delays := make([]int64, 0, len(f.Items))
	for _, item := range f.Items {
		delays = append(delays, item.Delay)
	}
	return delays
}

// FrameURL 构造帧图的 `pixiv-ugoira` 协议 URL：Windows（WebView2）走
// `http://pixiv-ugoira.localhost/<id>/<file>` 前缀拦截，其它平台直接注册 scheme。
func FrameURL(artworkID int64, file string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("http://%s.localhost/%d/%s", FrameScheme, artworkID, file)
	}
	return fmt.Sprintf("%s://localhost/%d/%s", FrameScheme, artworkID, file)
}

// Option 注入帧管线参数。
type Option func(*Ugoira)

// WithMaxCachedArtworks 设置作品目录保留数（默认 12，测试可调小）。
func WithMaxCachedArtworks(n int) Option {
	return func(u *Ugoira) {
		if n > 0 {
			u.maxArtworks = n
		}
	}
}

// Ugoira 持有帧缓存根目录（通常为 `<data>/cache/img`）。
type Ugoira struct {
	cacheRoot   string
	maxArtworks int
}

// New 构造帧管线；cacheImgRoot 对应 Rust 的 `<data>/cache/img`。
func New(cacheImgRoot string, opts ...Option) *Ugoira {
	u := &Ugoira{
		cacheRoot:   filepath.Clean(cacheImgRoot),
		maxArtworks: maxCachedArtworks,
	}
	for _, opt := range opts {
		opt(u)
	}
	return u
}

// CacheRoot 返回帧缓存根目录（供集成层诊断/清理使用）。
func (u *Ugoira) CacheRoot() string {
	return u.cacheRoot
}

// Fetch 确保作品 `id` 的帧已落在本地缓存，并返回可播放的帧序列。
// 失败一律返回中文可读文案（元数据不可用 / 下载失败 / 解包失败 / 缺帧）。
func (u *Ugoira) Fetch(ctx context.Context, client *pixiv.Client, id int64) (*Frames, error) {
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d/ugoira_meta", id))
	if err != nil {
		return nil, fmt.Errorf("动图元数据获取失败: %w", err)
	}
	zipURL, rawFrames, ok := parsePlayback(body)
	if !ok {
		return nil, errors.New("动图元数据不可用（作品可能不是动图，或登录态已失效）")
	}

	wanted := make([]Frame, 0, len(rawFrames))
	for _, frame := range rawFrames {
		name, ok := SanitizeFrameName(frame.File)
		if !ok {
			slog.Warn("动图帧名非法，已跳过", "artwork_id", id, "file", frame.File)
			continue
		}
		wanted = append(wanted, Frame{File: name, Delay: frame.Delay})
	}
	if len(wanted) == 0 {
		return nil, errors.New("动图元数据不可用：帧列表为空")
	}

	dir := u.framesDir(id)
	if !manifestMatches(dir, zipURL, wanted) {
		slog.Debug("动图缓存未命中，开始下载 zip", "artwork_id", id)
		zipBytes, err := client.DownloadBytes(ctx, zipURL)
		if err != nil {
			return nil, fmt.Errorf("动图 zip 下载失败: %w", err)
		}
		if err := extractFrames(zipBytes, dir, wanted); err != nil {
			return nil, err
		}
		if err := writeManifest(dir, zipURL, wanted); err != nil {
			return nil, err
		}
		u.pruneCachedArtworks()
	}

	return &Frames{ArtworkID: id, Dir: dir, Items: wanted}, nil
}

// framesDir 是单个作品的帧缓存目录：`<cache_img_root>/ugoira/<id>`。
func (u *Ugoira) framesDir(artworkID int64) string {
	return filepath.Join(u.cacheRoot, "ugoira", strconv.FormatInt(artworkID, 10))
}

// manifest 是缓存清单：`{"zip": url, "frames": [{file, delay}]}`（与 Rust 同形）。
type manifest struct {
	Zip    string  `json:"zip"`
	Frames []Frame `json:"frames"`
}

// parsePlayback 解析 `/ajax/illust/{id}/ugoira_meta` 的 body：
// zip URL 优先 `src` → `originalSrc` → `zip_urls.original`（空串视同缺失）；
// frames 逐项取 file + delay（delay 缺失/非正数按 100ms 兜底，frames 非数组为空表）。
// 不做帧名净化（净化在 Fetch 写入前统一做），空 file 原样返回由调用方跳过。
func parsePlayback(body any) (string, []Frame, bool) {
	obj, ok := body.(map[string]any)
	if !ok {
		return "", nil, false
	}
	pickString := func(value any) string {
		s, ok := value.(string)
		if !ok {
			return ""
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		return s
	}
	zipURL := pickString(obj["src"])
	if zipURL == "" {
		zipURL = pickString(obj["originalSrc"])
	}
	if zipURL == "" {
		if zipURLs, ok := obj["zip_urls"].(map[string]any); ok {
			zipURL = pickString(zipURLs["original"])
		}
	}
	if zipURL == "" {
		return "", nil, false
	}

	frames := make([]Frame, 0)
	if items, ok := obj["frames"].([]any); ok {
		frames = make([]Frame, 0, len(items))
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			file, ok := item["file"].(string)
			if !ok {
				continue
			}
			delay := defaultFrameDelayMS
			if n, ok := asInt64(item["delay"]); ok && n > 0 {
				delay = n
			}
			frames = append(frames, Frame{File: file, Delay: delay})
		}
	}
	return zipURL, frames, true
}

// asInt64 把 JSON 数字（默认解码为 float64）转为 i64；只接受整数值。
func asInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case float64:
		// 先做范围判断，避免把越界浮点直接转 int64（结果与实现相关）。
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) ||
			v < -float64(uint64(1)<<63) || v >= float64(uint64(1)<<63) {
			return 0, false
		}
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	default:
		return 0, false
	}
}

// manifestMatches 判断缓存是否可复用：manifest 的 zip URL 一致，且 wanted 里
// 每个帧文件都被清单记录且确实存在于磁盘。
func manifestMatches(dir, zipURL string, wanted []Frame) bool {
	raw, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err != nil {
		return false
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		slog.Warn("动图缓存清单损坏，将重新解包", "dir", dir)
		return false
	}
	if m.Zip != zipURL {
		return false
	}
	recorded := make(map[string]struct{}, len(m.Frames))
	for _, frame := range m.Frames {
		recorded[frame.File] = struct{}{}
	}
	for _, frame := range wanted {
		if _, ok := recorded[frame.File]; !ok {
			return false
		}
		if _, err := os.Stat(filepath.Join(dir, frame.File)); err != nil {
			return false
		}
	}
	return true
}

// writeManifest 原子写缓存清单：先写 `.tmp` 再 rename 覆盖正式文件。
func writeManifest(dir, zipURL string, frames []Frame) error {
	raw, err := json.Marshal(manifest{Zip: zipURL, Frames: frames})
	if err != nil {
		return fmt.Errorf("动图缓存清单序列化失败: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建动图缓存目录失败: %w", err)
	}
	tmp := filepath.Join(dir, manifestTmpFile)
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fmt.Errorf("写入动图缓存清单失败: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, manifestFile)); err != nil {
		return fmt.Errorf("提交动图缓存清单失败: %w", err)
	}
	return nil
}

// pruneCachedArtworks 只在新解包成功后调用：按目录 mtime 从新到旧保留最多
// maxArtworks 个作品目录，其余 remove_dir_all；任何失败只 warn。
func (u *Ugoira) pruneCachedArtworks() {
	root := filepath.Join(u.cacheRoot, "ugoira")
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Warn("动图缓存目录扫描失败", "path", root, "err", err)
		return
	}
	type artworkDir struct {
		path     string
		modified time.Time
	}
	dirs := make([]artworkDir, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		modified := info.ModTime()
		if modified.IsZero() {
			modified = time.Unix(0, 0)
		}
		dirs = append(dirs, artworkDir{path: filepath.Join(root, entry.Name()), modified: modified})
	}
	if len(dirs) <= u.maxArtworks {
		return
	}
	sort.SliceStable(dirs, func(a, b int) bool {
		return dirs[a].modified.After(dirs[b].modified)
	})
	for _, stale := range dirs[u.maxArtworks:] {
		if err := os.RemoveAll(stale.path); err != nil {
			slog.Warn("动图缓存清理失败", "path", stale.path, "err", err)
		}
	}
}
