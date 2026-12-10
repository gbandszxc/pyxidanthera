package ugoira

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	jsonv2 "encoding/json/v2"

	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
)

// rewriteTransportForTest 把所有请求改写到测试服务器（保留路径），
// 让 pximg 白名单与真实 CDN URL 形态都能在离线测试里成立。
type rewriteTransportForTest struct {
	base   http.RoundTripper
	target *url.URL
}

func (rt rewriteTransportForTest) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	rewritten := *req.URL
	rewritten.Scheme = rt.target.Scheme
	rewritten.Host = rt.target.Host
	clone.URL = &rewritten
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

// TestFetchDownloadsExtractsAndInvalidatesOnZipChange 覆盖完整管线：
// 元数据 → zip 下载 → 白名单解包 → manifest 复用 → zip URL 变化后重新解包。
func TestFetchDownloadsExtractsAndInvalidatesOnZipChange(t *testing.T) {
	zipA := buildZip(t,
		zipEntry{"000.png", []byte("A0")},
		zipEntry{"001.png", []byte("A1")},
	)
	zipB := buildZip(t,
		zipEntry{"000.png", []byte("B0")},
		zipEntry{"001.png", []byte("B1")},
	)
	var metaZip atomic.Value
	metaZip.Store("https://i.pximg.net/ugoira/a.zip")
	var ajaxHits, zipHits atomic.Int64

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/illust/42/ugoira_meta":
			ajaxHits.Add(1)
			_, _ = fmt.Fprintf(w,
				`{"error":false,"body":{"src":%q,"frames":[{"file":"000.png","delay":40},{"file":"001.png","delay":70}]}}`,
				metaZip.Load().(string))
		case "/ugoira/a.zip":
			zipHits.Add(1)
			_, _ = w.Write(zipA)
		case "/ugoira/b.zip":
			zipHits.Add(1)
			_, _ = w.Write(zipB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client, err := pixiv.NewClient(nil,
		pixiv.WithBaseURL(server.URL),
		pixiv.WithHTTPClient(&http.Client{
			Transport: rewriteTransportForTest{base: server.Client().Transport, target: target},
		}),
	)
	if err != nil {
		t.Fatalf("构造测试客户端失败: %v", err)
	}

	cacheRoot := t.TempDir()
	u := New(cacheRoot)
	ctx := context.Background()

	frames, err := u.Fetch(ctx, client, 42)
	if err != nil {
		t.Fatalf("Fetch 失败: %v", err)
	}
	want := []Frame{{File: "000.png", Delay: 40}, {File: "001.png", Delay: 70}}
	if len(frames.Items) != len(want) {
		t.Fatalf("帧数 = %d", len(frames.Items))
	}
	for i := range want {
		if frames.Items[i] != want[i] {
			t.Errorf("帧 %d = %+v，期望 %+v", i, frames.Items[i], want[i])
		}
	}
	if frames.Dir != filepath.Join(cacheRoot, "ugoira", "42") {
		t.Errorf("帧目录 = %q", frames.Dir)
	}
	assertFileContent(t, filepath.Join(frames.Dir, "000.png"), "A0")
	assertFileContent(t, filepath.Join(frames.Dir, "001.png"), "A1")

	playback := frames.Playback()
	if len(playback.Frames) != 2 || playback.Frames[0].Src != FrameURL(42, "000.png") {
		t.Errorf("playback = %+v", playback)
	}
	raw, err := jsonv2.Marshal(playback)
	if err != nil {
		t.Fatalf("序列化 playback 失败: %v", err)
	}
	if !strings.Contains(string(raw), `"width":null`) || !strings.Contains(string(raw), `"height":null`) {
		t.Errorf("playback JSON = %s，应含 width/height null", raw)
	}

	if ajaxHits.Load() != 1 || zipHits.Load() != 1 {
		t.Fatalf("首次请求 ajax=%d zip=%d，期望各 1", ajaxHits.Load(), zipHits.Load())
	}
	// 缓存命中：只重新取元数据，不再下载 zip。
	if _, err := u.Fetch(ctx, client, 42); err != nil {
		t.Fatalf("第二次 Fetch 失败: %v", err)
	}
	if ajaxHits.Load() != 2 || zipHits.Load() != 1 {
		t.Fatalf("缓存命中 ajax=%d zip=%d，期望 2/1", ajaxHits.Load(), zipHits.Load())
	}

	// zip URL 变化 → 重新下载并覆盖帧文件。
	metaZip.Store("https://i.pximg.net/ugoira/b.zip")
	if _, err := u.Fetch(ctx, client, 42); err != nil {
		t.Fatalf("第三次 Fetch 失败: %v", err)
	}
	assertFileContent(t, filepath.Join(cacheRoot, "ugoira", "42", "000.png"), "B0")
	if zipHits.Load() != 2 {
		t.Fatalf("zip URL 变化后应重新下载，zip 回源 %d 次", zipHits.Load())
	}
	// 新 URL 也稳定命中。
	if _, err := u.Fetch(ctx, client, 42); err != nil {
		t.Fatalf("第四次 Fetch 失败: %v", err)
	}
	if zipHits.Load() != 2 {
		t.Fatalf("新 zip URL 命中后不应再下载，实际 %d 次", zipHits.Load())
	}
}

func TestFetchReportsMissingFrame(t *testing.T) {
	brokenZip := buildZip(t, zipEntry{"000.png", []byte("only")})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/illust/43/ugoira_meta":
			_, _ = fmt.Fprintf(w,
				`{"error":false,"body":{"src":"https://i.pximg.net/ugoira/broken.zip","frames":[{"file":"000.png","delay":40},{"file":"001.png","delay":70}]}}`)
		case "/ugoira/broken.zip":
			_, _ = w.Write(brokenZip)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client, err := pixiv.NewClient(nil,
		pixiv.WithBaseURL(server.URL),
		pixiv.WithHTTPClient(&http.Client{
			Transport: rewriteTransportForTest{base: server.Client().Transport, target: target},
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	u := New(t.TempDir())
	_, err = u.Fetch(context.Background(), client, 43)
	if err == nil || !strings.Contains(err.Error(), "动图 zip 缺少帧文件") {
		t.Fatalf("错误 = %v，期望缺帧文案", err)
	}
	if _, statErr := os.Stat(filepath.Join(u.CacheRoot(), "ugoira", "43", manifestFile)); statErr == nil {
		t.Error("解包失败不应写 manifest")
	}
}
