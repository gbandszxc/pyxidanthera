package saucenao

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// fakeSettings 是可变设置快照：每次 Search 读取最新值，验证「改 Key 立即生效」。
type fakeSettings struct {
	settings atomic.Pointer[config.Settings]
}

func newFakeSettings(key string) *fakeSettings {
	f := &fakeSettings{}
	f.setKey(key)
	return f
}

func (f *fakeSettings) Snapshot() *config.Settings { return f.settings.Load() }

func (f *fakeSettings) setKey(key string) {
	f.settings.Store(&config.Settings{SaucenaoAPIKey: key})
}

func openTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	return db
}

type capturedRequest struct {
	method      string
	query       url.Values
	rawQuery    string
	header      http.Header
	contentType string
	body        []byte
}

// captureServer 记录请求后返回固定成功 fixture。
func captureServer(t *testing.T) (*httptest.Server, <-chan *capturedRequest) {
	t.Helper()
	captures := make(chan *capturedRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("读取请求体: %v", err)
		}
		captures <- &capturedRequest{
			method:      r.Method,
			query:       r.URL.Query(),
			rawQuery:    r.URL.RawQuery,
			header:      r.Header.Clone(),
			contentType: r.Header.Get("content-type"),
			body:        body,
		}
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, fixtureOK)
	}))
	t.Cleanup(server.Close)
	return server, captures
}

func TestSearchURLChannelRequestAndHistory(t *testing.T) {
	db := openTestDB(t)
	settings := newFakeSettings("runtime-key")
	server, captures := captureServer(t)
	service := New(
		WithSettings(settings),
		WithDB(db),
		WithHTTPClient(server.Client()),
		WithEndpoint(server.URL+"/search.php"),
	)

	source := "https://example.com/a b.jpg?x=1&y=2"
	resp, err := service.Search(context.Background(), "url", source, nil)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(resp.Results) != 3 {
		t.Fatalf("results 长度 = %d", len(resp.Results))
	}

	capture := <-captures
	if capture.method != http.MethodGet {
		t.Errorf("method = %s，期望 GET", capture.method)
	}
	if got := capture.query.Get("output_type"); got != "2" {
		t.Errorf("output_type = %q", got)
	}
	if got := capture.query.Get("db"); got != "999" {
		t.Errorf("db = %q", got)
	}
	if got := capture.query.Get("numres"); got != "16" {
		t.Errorf("numres 缺省 = %q，期望 16", got)
	}
	if got := capture.query.Get("api_key"); got != "runtime-key" {
		t.Errorf("api_key = %q", got)
	}
	if got := capture.query.Get("url"); got != source {
		t.Errorf("url 解码 = %q，期望 %q", got, source)
	}
	if !strings.Contains(capture.rawQuery, "url=https%3A%2F%2Fexample.com%2Fa%20b.jpg%3Fx%3D1%26y%3D2") {
		t.Errorf("url 未按 RFC3986 编码: %s", capture.rawQuery)
	}
	if got := capture.header.Get("user-agent"); got != pixiv.UserAgent {
		t.Errorf("user-agent = %q", got)
	}
	if got := capture.header.Get("accept-language"); got != pixiv.AcceptLanguage {
		t.Errorf("accept-language = %q", got)
	}

	rows, err := service.HistoryList(context.Background(), nil)
	if err != nil {
		t.Fatalf("HistoryList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("历史行数 = %d，期望 1", len(rows))
	}
	row := rows[0]
	if row.SourceType != "url" || row.Source != source || row.Label != source || row.ResultCount != 3 {
		t.Errorf("历史行 = %+v", row)
	}
	if _, err := time.Parse(time.RFC3339, row.SearchedAt); err != nil {
		t.Errorf("searched_at = %q 不是 RFC3339: %v", row.SearchedAt, err)
	}
}

func TestSearchFileChannelMultipartAndHistory(t *testing.T) {
	db := openTestDB(t)
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "原始图.PNG")
	if err := os.WriteFile(imagePath, []byte("PNGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}

	server, captures := captureServer(t)
	service := New(
		WithSettings(newFakeSettings("file-key")),
		WithDB(db),
		WithHTTPClient(server.Client()),
		WithEndpoint(server.URL),
	)

	numres := int64(5)
	resp, err := service.Search(context.Background(), "file", imagePath, &numres)
	if err != nil {
		t.Fatalf("Search(file): %v", err)
	}
	if len(resp.Results) != 3 {
		t.Fatalf("results 长度 = %d", len(resp.Results))
	}

	capture := <-captures
	if capture.method != http.MethodPost {
		t.Errorf("method = %s，期望 POST", capture.method)
	}
	if got := capture.query.Get("numres"); got != "5" {
		t.Errorf("numres = %q，期望 5", got)
	}
	if got := capture.query.Get("api_key"); got != "file-key" {
		t.Errorf("api_key = %q", got)
	}
	if capture.query.Get("url") != "" {
		t.Errorf("file 通道不应带 url 参数: %v", capture.query)
	}
	const prefix = "multipart/form-data; boundary="
	if !strings.HasPrefix(capture.contentType, prefix) {
		t.Errorf("content-type = %q，期望 multipart/form-data", capture.contentType)
	}
	boundary := strings.TrimPrefix(capture.contentType, prefix)
	body := string(capture.body)
	if !strings.HasPrefix(body, "--"+boundary+"\r\n") {
		t.Errorf("body 开头不是 boundary 分隔行")
	}
	if !strings.Contains(body, `filename="upload.png"`) || !strings.Contains(body, "Content-Type: image/png") {
		t.Errorf("body 缺少固定 ASCII 文件名或 MIME: %q", body)
	}
	if !strings.Contains(body, "PNGDATA") {
		t.Errorf("body 缺少文件字节")
	}
	if !strings.HasSuffix(body, "\r\n--"+boundary+"--\r\n") {
		t.Errorf("body 结尾不是结束分隔行")
	}
	if strings.Contains(body, "file-key") {
		t.Error("API Key 不应出现在 multipart 请求体")
	}

	rows, err := service.HistoryList(context.Background(), nil)
	if err != nil {
		t.Fatalf("HistoryList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("历史行数 = %d", len(rows))
	}
	if rows[0].SourceType != "file" || rows[0].Source != imagePath ||
		rows[0].Label != "原始图.PNG" || rows[0].ResultCount != 3 {
		t.Errorf("文件历史行 = %+v", rows[0])
	}
}

func TestSearchArgumentValidation(t *testing.T) {
	service := New(WithSettings(newFakeSettings("key")))
	cases := []struct {
		name       string
		sourceType string
		source     string
		numres     *int64
		want       string
	}{
		{"来源类型非法", "web", "https://example.com/a.jpg", nil, "不支持的来源类型: web（仅 file|url）"},
		{"来源类型为空", "", "x", nil, "不支持的来源类型: （仅 file|url）"},
		{"来源为空", "url", "   ", nil, "图片来源不能为空"},
		{"numres 为 0", "url", "https://example.com/a.jpg", new(int64(0)), "numres 必须在 1~40 之间"},
		{"numres 为 41", "url", "https://example.com/a.jpg", new(int64(41)), "numres 必须在 1~40 之间"},
		{"numres 为负", "url", "https://example.com/a.jpg", new(int64(-3)), "numres 必须在 1~40 之间"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.Search(context.Background(), tc.sourceType, tc.source, tc.numres)
			if err == nil {
				t.Fatal("期望参数错误")
			}
			if err.Error() != tc.want {
				t.Errorf("错误 = %q，期望 %q", err.Error(), tc.want)
			}
		})
	}
}

func TestSearchMissingKey(t *testing.T) {
	service := New(WithSettings(newFakeSettings("")))
	_, err := service.Search(context.Background(), "url", "https://example.com/a.jpg", nil)
	if err == nil {
		t.Fatal("空 Key 应报错")
	}
	if want := "未配置 SauceNAO API Key，请在设置中填写"; err.Error() != want {
		t.Errorf("错误 = %q，期望 %q", err.Error(), want)
	}

	blank := New(WithSettings(newFakeSettings("   ")))
	if _, err := blank.Search(context.Background(), "url", "https://example.com/a.jpg", nil); err == nil {
		t.Fatal("空白 Key 应报错")
	}
}

func TestSearchReadsKeyPerCall(t *testing.T) {
	settings := newFakeSettings("")
	server, captures := captureServer(t)
	service := New(
		WithSettings(settings),
		WithHTTPClient(server.Client()),
		WithEndpoint(server.URL),
	)
	ctx := context.Background()

	if _, err := service.Search(ctx, "url", "https://example.com/a.jpg", nil); err == nil {
		t.Fatal("初始空 Key 应报错")
	}

	settings.setKey("first-key")
	if _, err := service.Search(ctx, "url", "https://example.com/a.jpg", nil); err != nil {
		t.Fatalf("设置首次 Key 后搜索: %v", err)
	}
	if got := (<-captures).query.Get("api_key"); got != "first-key" {
		t.Errorf("api_key = %q", got)
	}

	settings.setKey("second-key")
	if _, err := service.Search(ctx, "url", "https://example.com/a.jpg", nil); err != nil {
		t.Fatalf("修改 Key 后搜索: %v", err)
	}
	if got := (<-captures).query.Get("api_key"); got != "second-key" {
		t.Errorf("api_key = %q，期望修改后立即生效", got)
	}
}

func TestSearchNetworkErrorDoesNotLeakKey(t *testing.T) {
	service := New(
		WithSettings(newFakeSettings("SECRET-API-KEY-123")),
		WithHTTPClient(&http.Client{Timeout: 2 * time.Second}),
		WithEndpoint("http://127.0.0.1:1/search.php"),
	)
	_, err := service.Search(context.Background(), "url", "https://example.com/a.jpg", nil)
	if err == nil {
		t.Fatal("不可达端点应报错")
	}
	if !strings.Contains(err.Error(), "请求失败") {
		t.Errorf("错误 = %q，期望「请求失败」前缀", err.Error())
	}
	if strings.Contains(err.Error(), "SECRET-API-KEY-123") {
		t.Errorf("错误文案泄露 API Key: %q", err.Error())
	}
}

func TestSearchHistoryLimitAndDeleteClear(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	entries := []*store.SaucenaoSearchHistoryEntry{
		{SourceType: "url", Source: "https://example.com/old.jpg", Label: "old", ResultCount: 1, SearchedAt: "2026-01-01T00:00:00.000000Z"},
		{SourceType: "file", Source: "/tmp/mid.png", Label: "mid.png", ResultCount: 2, SearchedAt: "2026-01-02T00:00:00.000000Z"},
		{SourceType: "url", Source: "https://example.com/new.jpg", Label: "new", ResultCount: 3, SearchedAt: "2026-01-03T00:00:00.000000Z"},
	}
	for _, entry := range entries {
		if err := db.RecordSaucenaoSearchHistory(ctx, entry); err != nil {
			t.Fatalf("RecordSaucenaoSearchHistory: %v", err)
		}
	}
	service := New(WithDB(db))

	rows, err := service.HistoryList(ctx, nil)
	if err != nil {
		t.Fatalf("HistoryList(nil): %v", err)
	}
	if len(rows) != 3 || rows[0].Source != entries[2].Source {
		t.Fatalf("HistoryList = %+v", rows)
	}

	limit := uint32(2)
	rows, err = service.HistoryList(ctx, &limit)
	if err != nil {
		t.Fatalf("HistoryList(2): %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("limit 截断后行数 = %d，期望 2", len(rows))
	}

	zero := uint32(0)
	if _, err := service.HistoryList(ctx, &zero); err == nil || !strings.Contains(err.Error(), "1~200") {
		t.Errorf("limit 0 错误 = %v", err)
	}

	if deleted, err := service.HistoryDelete(ctx, rows[0].ID); err != nil || deleted != 1 {
		t.Errorf("HistoryDelete = %d/%v", deleted, err)
	}
	if deleted, err := service.HistoryDelete(ctx, rows[0].ID); err != nil || deleted != 0 {
		t.Errorf("重复 HistoryDelete = %d/%v，期望幂等 0", deleted, err)
	}
	if cleared, err := service.HistoryClear(ctx); err != nil || cleared != 2 {
		t.Errorf("HistoryClear = %d/%v，期望 2", cleared, err)
	}
	if cleared, err := service.HistoryClear(ctx); err != nil || cleared != 0 {
		t.Errorf("重复 HistoryClear = %d/%v，期望 0", cleared, err)
	}
	rows, err = service.HistoryList(ctx, nil)
	if err != nil {
		t.Fatalf("清空后 HistoryList: %v", err)
	}
	if rows == nil || len(rows) != 0 {
		t.Errorf("清空后 rows = %#v，期望非 nil 空切片", rows)
	}
}

func TestSearchUnconfigured(t *testing.T) {
	var service *Service
	if _, err := service.Search(context.Background(), "url", "x", nil); err == nil {
		t.Fatal("nil Service 应报未装配")
	}
	if _, err := New().Search(context.Background(), "url", "https://example.com/a.jpg", nil); err == nil || err.Error() != ErrNotConfigured.Error() {
		t.Errorf("无设置依赖错误 = %v", err)
	}
	if _, err := New().HistoryList(context.Background(), nil); err == nil || err.Error() != ErrNotConfigured.Error() {
		t.Errorf("无数据库依赖错误 = %v", err)
	}
}
