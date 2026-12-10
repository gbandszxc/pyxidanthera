package crawl

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// newTestDB 打开临时目录下的 SQLite 库；目录随测试结束清理。
func newTestDB(t *testing.T) (*store.DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dir
}

// rewriteTransport 把请求的 scheme/host 重写到 httptest 服务器，用于在保留
// `https://i.pximg.net/...` 白名单形态的同时离线命中本地假服务。
type rewriteTransport struct {
	base *url.URL
	rt   http.RoundTripper
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = t.base.Scheme
	clone.URL.Host = t.base.Host
	return t.rt.RoundTrip(clone)
}

// newFakeAPI 构造指向 httptest 服务器的 pixiv API（ajax 与图片下载都落到该服务）。
func newFakeAPI(t *testing.T, srv *httptest.Server, cookies map[string]string) *pixiv.API {
	t.Helper()
	if cookies == nil {
		cookies = map[string]string{"PHPSESSID": "test-session"}
	}
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("解析假服务地址失败: %v", err)
	}
	hc := &http.Client{Transport: &rewriteTransport{base: base, rt: srv.Client().Transport}}
	client, err := pixiv.NewClient(cookies, pixiv.WithBaseURL(srv.URL), pixiv.WithHTTPClient(hc))
	if err != nil {
		t.Fatalf("构造假 pixiv 客户端失败: %v", err)
	}
	return pixiv.NewAPI(client)
}

// writeAjax 输出 pixiv ajax 信封：`{"error":false,"body":body}`。
func writeAjax(w http.ResponseWriter, status int, body any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	raw, _ := json.Marshal(map[string]any{"error": false, "message": "", "body": body})
	_, _ = w.Write(raw)
}

// writeAjaxError 输出 `{"error":true,"message":...}`（HTTP 200，业务错误）。
func writeAjaxError(w http.ResponseWriter, message string) {
	w.Header().Set("content-type", "application/json")
	raw, _ := json.Marshal(map[string]any{"error": true, "message": message})
	_, _ = w.Write(raw)
}

// newCaptureSink 返回可查询的事件记录器；doneCh 在首次收到终态时关闭。
type captureSink struct {
	mu         sync.Mutex
	progress   []contract.TaskProgress
	done       []contract.TaskDone
	progressCh chan struct{}
	doneCh     chan struct{}
	once       sync.Once
}

func newCaptureSink() *captureSink {
	return &captureSink{progressCh: make(chan struct{}, 64), doneCh: make(chan struct{})}
}

func (c *captureSink) Progress(p contract.TaskProgress) {
	c.mu.Lock()
	c.progress = append(c.progress, p)
	c.mu.Unlock()
	select {
	case c.progressCh <- struct{}{}:
	default:
	}
}

func (c *captureSink) Done(d contract.TaskDone) {
	c.mu.Lock()
	c.done = append(c.done, d)
	c.mu.Unlock()
	c.once.Do(func() { close(c.doneCh) })
}

func (c *captureSink) snapshot() ([]contract.TaskProgress, []contract.TaskDone) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]contract.TaskProgress(nil), c.progress...), append([]contract.TaskDone(nil), c.done...)
}

// waitProgress 等待下一条进度事件；超时即测试失败。
func (c *captureSink) waitProgress(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-c.progressCh:
	case <-time.After(timeout):
		t.Fatalf("等待进度事件超时（%s）", timeout)
	}
}

// waitDone 等待首次终态事件；超时即测试失败。
func (c *captureSink) waitDone(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-c.doneCh:
	case <-time.After(timeout):
		t.Fatalf("等待终态事件超时（%s）", timeout)
	}
}

// waitTaskTerminal 轮询任务行直到终态或超时。
func waitTaskTerminal(t *testing.T, db *store.DB, taskID string) store.TaskRow {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		row, err := db.GetTask(context.Background(), taskID)
		if err != nil {
			t.Fatalf("读取任务失败: %v", err)
		}
		if store.IsTerminalTaskStatus(row.Status) {
			return *row
		}
		if time.Now().After(deadline) {
			t.Fatalf("任务未在 15s 内到终态：%+v", *row)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// encodeJSON 把值序列化为 JSON 文本（测试构造库内 JSON 列）。
func encodeJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := jsonv2.Marshal(value)
	if err != nil {
		t.Fatalf("序列化测试 JSON 失败: %v", err)
	}
	return string(raw)
}

// testSettings 返回指向临时输出目录的设置快照。
func testSettings(outputDir string) config.Settings {
	settings := *config.Default()
	settings.OutputDir = outputDir
	settings.OutputFormats = []string{"txt", "markdown"}
	return settings
}

// decodeBody 解析 JSON 回执（测试断言用）。
func decodeBody(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var value any
	if err := jsonv2.Unmarshal(raw, &value); err != nil {
		t.Fatalf("回执不是合法 JSON: %v（原文 %s）", err, raw)
	}
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("回执不是对象: %s", raw)
	}
	return obj
}
