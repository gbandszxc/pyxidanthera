package ugoira

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// zipEntry 是一条内存 zip 条目。
type zipEntry struct {
	name string
	data []byte
}

// buildZip 在内存构造 zip（默认 Deflate，与 pixiv zip 一致）。
func buildZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range entries {
		file, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("创建 zip 条目 %q 失败: %v", entry.name, err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("写入 zip 条目 %q 失败: %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("完成 zip 失败: %v", err)
	}
	return buf.Bytes()
}

func TestParsePlaybackURLPriority(t *testing.T) {
	body := map[string]any{
		"src":         "https://x/src.zip",
		"originalSrc": "https://x/orig.zip",
		"zip_urls":    map[string]any{"original": "https://x/fallback.zip"},
		"frames":      []any{map[string]any{"file": "000.jpg", "delay": float64(40)}},
	}
	zipURL, frames, ok := parsePlayback(body)
	if !ok || zipURL != "https://x/src.zip" {
		t.Fatalf("zip URL = %q, ok=%v，期望 src", zipURL, ok)
	}
	if len(frames) != 1 || frames[0] != (Frame{File: "000.jpg", Delay: 40}) {
		t.Fatalf("frames = %+v", frames)
	}

	body = map[string]any{
		"originalSrc": "https://x/orig.zip",
		"zip_urls":    map[string]any{"original": "https://x/fallback.zip"},
		"frames":      []any{},
	}
	if zipURL, _, ok := parsePlayback(body); !ok || zipURL != "https://x/orig.zip" {
		t.Fatalf("src 缺失应回退 originalSrc，实际 %q", zipURL)
	}

	body = map[string]any{"zip_urls": map[string]any{"original": "https://x/fallback.zip"}}
	zipURL, frames, ok = parsePlayback(body)
	if !ok || zipURL != "https://x/fallback.zip" || len(frames) != 0 {
		t.Fatalf("zip_urls 回退失败: %q / %+v / %v", zipURL, frames, ok)
	}

	for _, body := range []any{
		map[string]any{"src": "", "originalSrc": "  "},
		map[string]any{},
		"oops",
	} {
		if _, _, ok := parsePlayback(body); ok {
			t.Errorf("%v 不应解析出 zip URL", body)
		}
	}
}

func TestParsePlaybackFrameDelayFallback(t *testing.T) {
	body := map[string]any{
		"src": "https://x/src.zip",
		"frames": []any{
			map[string]any{"file": "000.jpg", "delay": float64(70)},
			map[string]any{"file": "001.jpg"},
			map[string]any{"file": "002.jpg", "delay": float64(0)},
			map[string]any{"file": "003.jpg", "delay": float64(-5)},
			map[string]any{"file": "004.jpg", "delay": 40.5},
			map[string]any{"delay": float64(10)}, // 缺 file → 跳过
		},
	}
	_, frames, ok := parsePlayback(body)
	if !ok {
		t.Fatal("URL 应可解析")
	}
	want := []Frame{
		{File: "000.jpg", Delay: 70},
		{File: "001.jpg", Delay: 100},
		{File: "002.jpg", Delay: 100},
		{File: "003.jpg", Delay: 100},
		{File: "004.jpg", Delay: 100},
	}
	if len(frames) != len(want) {
		t.Fatalf("frames = %+v", frames)
	}
	for i := range want {
		if frames[i] != want[i] {
			t.Errorf("frame[%d] = %+v，期望 %+v", i, frames[i], want[i])
		}
	}

	body = map[string]any{"src": "https://x/src.zip", "frames": "oops"}
	if zipURL, frames, ok := parsePlayback(body); !ok || zipURL != "https://x/src.zip" || len(frames) != 0 {
		t.Fatalf("frames 非数组应为空表: %v %v %v", zipURL, frames, ok)
	}
}

func TestSanitizeFrameNameRejectsTraversalAndJunk(t *testing.T) {
	for _, name := range []string{"000000.jpg", "frame-01_2.webp", ".hidden.jpg", "a.b.png"} {
		if got, ok := SanitizeFrameName(name); !ok || got != name {
			t.Errorf("应接受 %q，实际 (%q, %v)", name, got, ok)
		}
	}
	for _, name := range []string{
		"../x", "a/b", `a\b`, "", "  ", "a\x7fb.png", "a\x00.png",
		"C:x.png", "x:y.png", "a*b.png", "x|y.png", " lead.png", "trail.png ",
		".", "..", "a..b.png", "a<b.png", "a?b.png", "a\"b.png",
	} {
		if got, ok := SanitizeFrameName(name); ok {
			t.Errorf("应拒绝 %q，实际 (%q, %v)", name, got, ok)
		}
	}
}

func TestFrameURLPrefixMatchesPlatform(t *testing.T) {
	got := FrameURL(1234, "000.jpg")
	want := "pixiv-ugoira://localhost/1234/000.jpg"
	if runtime.GOOS == "windows" {
		want = "http://pixiv-ugoira.localhost/1234/000.jpg"
	}
	if got != want {
		t.Fatalf("FrameURL = %q，期望 %q", got, want)
	}
}

func TestFramesPlaybackShape(t *testing.T) {
	frames := &Frames{
		ArtworkID: 987,
		Dir:       filepath.Join("data", "cache", "img", "ugoira", "987"),
		Items: []Frame{
			{File: "000.jpg", Delay: 40},
			{File: "001.jpg", Delay: 70},
		},
	}
	playback := frames.Playback()
	if len(playback.Frames) != 2 || playback.Width != nil || playback.Height != nil {
		t.Fatalf("playback = %+v", playback)
	}
	if playback.Frames[0].Src != FrameURL(987, "000.jpg") || playback.Frames[0].Delay != 40 {
		t.Errorf("第一帧 = %+v", playback.Frames[0])
	}
	paths := frames.FramePaths()
	if len(paths) != 2 || paths[0] != filepath.Join(frames.Dir, "000.jpg") {
		t.Errorf("FramePaths = %v", paths)
	}
	delays := frames.Delays()
	if len(delays) != 2 || delays[1] != 70 {
		t.Errorf("Delays = %v", delays)
	}
}

func TestPruneCachedArtworksKeepsNewest(t *testing.T) {
	root := t.TempDir()
	ugoiraDir := filepath.Join(root, "ugoira")
	for i := range 3 {
		dir := filepath.Join(ugoiraDir, fmt.Sprintf("%d", i+1))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-time.Duration(3-i) * time.Minute)
		if err := os.Chtimes(dir, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	// 非目录条目不受影响。
	if err := os.WriteFile(filepath.Join(ugoiraDir, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := New(root, WithMaxCachedArtworks(2))
	u.pruneCachedArtworks()
	for i := range 3 {
		path := filepath.Join(ugoiraDir, fmt.Sprintf("%d", i+1))
		_, err := os.Stat(path)
		if i == 0 {
			if err == nil {
				t.Error("最旧的作品目录应被删除")
			}
			continue
		}
		if err != nil {
			t.Errorf("较新的作品目录不应被删除: %s", path)
		}
	}
	if _, err := os.Stat(filepath.Join(ugoiraDir, "keep.txt")); err != nil {
		t.Error("非目录条目不应被删除")
	}
}

func TestFrameHandlerServesFramesAndRejectsInvalidRequests(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ugoira", "123")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"000.jpg":  "JPEG",
		"001.png":  "PNG",
		"002.bmp":  "BMP",
		"003.avif": "AVIF",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 帧目录之外的文件绝不能被读到。
	if err := os.WriteFile(filepath.Join(root, "secret.jpg"), []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := New(root).FrameHandler()

	cases := []struct {
		target string
		status int
		mime   string
	}{
		{"http://pixiv-ugoira.localhost/123/000.jpg", http.StatusOK, "image/jpeg"},
		{"http://pixiv-ugoira.localhost/123/001.png", http.StatusOK, "image/png"},
		{"http://pixiv-ugoira.localhost/123/002.bmp", http.StatusOK, "image/bmp"},
		{"http://pixiv-ugoira.localhost/123/003.avif", http.StatusOK, "image/avif"},
		{"http://pixiv-ugoira.localhost/123/missing.jpg", http.StatusNotFound, ""},
		{"http://pixiv-ugoira.localhost/0/000.jpg", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/-1/000.jpg", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/abc/000.jpg", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/123/..%2Fx.jpg", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/123/..%5C000.jpg", http.StatusBadRequest, ""},
		{"http://pixiv-ugoira.localhost/../secret.jpg", http.StatusBadRequest, ""},
	}
	for _, tc := range cases {
		response := serveFrame(handler, tc.target)
		if response.Code != tc.status {
			t.Errorf("%s 状态码 = %d，期望 %d", tc.target, response.Code, tc.status)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q，期望 no-store", tc.target, got)
		}
		if tc.mime != "" && response.Header().Get("Content-Type") != tc.mime {
			t.Errorf("%s Content-Type = %q，期望 %q", tc.target, response.Header().Get("Content-Type"), tc.mime)
		}
	}

	// 多段路径只取最后一段：/123/sub/000.jpg 仍命中 123/000.jpg。
	if response := serveFrame(handler, "http://pixiv-ugoira.localhost/123/sub/000.jpg"); response.Code != http.StatusOK {
		t.Errorf("多段路径状态码 = %d，期望 200", response.Code)
	}
}

func serveFrame(handler http.Handler, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}
