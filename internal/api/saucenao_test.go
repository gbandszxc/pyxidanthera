package api

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	saucenaodom "github.com/gbandszxc/pyxidanthera/internal/saucenao"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// saucenaoTestSettings 是可切换 Key 的设置视图。
type saucenaoTestSettings struct {
	settings atomic.Pointer[config.Settings]
}

func (s *saucenaoTestSettings) Snapshot() *config.Settings { return s.settings.Load() }

func (s *saucenaoTestSettings) setKey(key string) {
	s.settings.Store(&config.Settings{SaucenaoAPIKey: key})
}

// saucenaoTestFixture 是 3 条结果的固定成功响应（含 quota 与 pixiv / 非 pixiv 混合）。
const saucenaoTestFixture = `{
  "header": {"short_limit": "4", "long_limit": "100", "short_remaining": 2, "long_remaining": 79, "status": 0},
  "results": [
    {
      "header": {"similarity": "94.32", "thumbnail": "https://img1.saucenao.com/a.jpg", "index_id": 5, "index_name": "Index #5: Pixiv Images - a.jpg"},
      "data": {"pixiv_id": 42, "member_id": 7, "member_name": "作者", "title": "标题", "ext_urls": ["https://www.pixiv.net/artworks/42"]}
    },
    {
      "header": {"similarity": "61.03", "thumbnail": "https://img1.saucenao.com/b.jpg", "index_id": 34, "index_name": "Index #34: deviantArt - b.jpg"},
      "data": {"ext_urls": ["https://deviantart.com/view/1"], "title": "other"}
    },
    {
      "header": {"similarity": "87.1", "thumbnail": "https://img1.saucenao.com/c.jpg", "index_id": 6, "index_name": "Index #6: Pixiv Historical - c.jpg"},
      "data": {"ext_urls": ["https://www.pixiv.net/member_illust.php?mode=medium&illust_id=3836606"]}
    }
  ]
}`

func saucenaoTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != "test-key" {
			t.Errorf("api_key = %q，期望 test-key", r.URL.Query().Get("api_key"))
		}
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, saucenaoTestFixture)
	}))
	t.Cleanup(server.Close)
	return server
}

func saucenaoTestService(t *testing.T, settings *saucenaoTestSettings, db *store.DB) *Saucenao {
	t.Helper()
	server := saucenaoTestServer(t)
	service := saucenaodom.New(
		saucenaodom.WithSettings(settings),
		saucenaodom.WithDB(db),
		saucenaodom.WithHTTPClient(server.Client()),
		saucenaodom.WithEndpoint(server.URL),
	)
	return NewSaucenao(WithSaucenaoService(service))
}

func TestSaucenaoUnassembled(t *testing.T) {
	service := NewSaucenao()
	ctx := context.Background()
	if _, err := service.Search(ctx, "url", "https://example.com/a.jpg", nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Errorf("Search 错误 = %v", err)
	}
	if _, err := service.HistoryList(ctx, nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Errorf("HistoryList 错误 = %v", err)
	}
	if _, err := service.HistoryDelete(ctx, 1); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Errorf("HistoryDelete 错误 = %v", err)
	}
	if _, err := service.HistoryClear(ctx); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Errorf("HistoryClear 错误 = %v", err)
	}
}

func TestSaucenaoSearchBindingAndResponseShape(t *testing.T) {
	ctx := context.Background()
	settings := new(saucenaoTestSettings)
	settings.setKey("test-key")
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	service := saucenaoTestService(t, settings, db)

	source := "https://example.com/pic.jpg"
	raw, err := service.Search(ctx, "url", source, nil)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	for _, key := range []string{
		`"results"`, `"quota"`, `"index_id"`, `"index_name"`, `"similarity"`,
		`"thumbnail"`, `"is_pixiv"`, `"pixiv_id"`, `"member_id"`, `"member_name"`,
		`"title"`, `"ext_url"`, `"short_limit"`, `"long_limit"`,
		`"short_remaining"`, `"long_remaining"`,
	} {
		if !bytes.Contains(raw, []byte(key)) {
			t.Errorf("返回 JSON 缺少字段 %s: %s", key, raw)
		}
	}

	var decoded saucenaodom.SearchResponse
	if err := jsonv2.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(Search): %v", err)
	}
	if len(decoded.Results) != 3 {
		t.Fatalf("results 长度 = %d", len(decoded.Results))
	}
	if decoded.Quota == nil || decoded.Quota.ShortLimit != "4" || decoded.Quota.LongRemaining == nil || *decoded.Quota.LongRemaining != 79 {
		t.Errorf("quota = %+v", decoded.Quota)
	}
	first := decoded.Results[0]
	if first.IndexID != 5 || !first.IsPixiv || first.PixivID == nil || *first.PixivID != 42 {
		t.Errorf("first = %+v", first)
	}
	second := decoded.Results[1]
	if second.IndexID != 34 || second.IsPixiv || second.PixivID != nil {
		t.Errorf("second = %+v", second)
	}
	third := decoded.Results[2]
	if third.IndexID != 6 || !third.IsPixiv || third.PixivID == nil || *third.PixivID != 3836606 {
		t.Errorf("third = %+v", third)
	}

	rows, err := service.HistoryList(ctx, nil)
	if err != nil {
		t.Fatalf("HistoryList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("历史行数 = %d", len(rows))
	}
	want := contract.SaucenaoSearchHistoryRow{
		ID:          rows[0].ID,
		SourceType:  "url",
		Source:      source,
		Label:       source,
		ResultCount: 3,
		SearchedAt:  rows[0].SearchedAt,
	}
	if rows[0] != want {
		t.Errorf("历史行 = %+v，期望 %+v", rows[0], want)
	}
	if _, err := time.Parse(time.RFC3339, rows[0].SearchedAt); err != nil {
		t.Errorf("searched_at = %q: %v", rows[0].SearchedAt, err)
	}

	limit := uint32(1)
	limited, err := service.HistoryList(ctx, &limit)
	if err != nil || len(limited) != 1 {
		t.Errorf("HistoryList(1) = %d/%v", len(limited), err)
	}
	zero := uint32(0)
	if _, err := service.HistoryList(ctx, &zero); err == nil || !strings.Contains(err.Error(), "1~200") {
		t.Errorf("HistoryList(0) 错误 = %v", err)
	}
}

func TestSaucenaoHistoryDeleteAndClearBinding(t *testing.T) {
	ctx := context.Background()
	settings := new(saucenaoTestSettings)
	settings.setKey("test-key")
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	service := saucenaoTestService(t, settings, db)

	if _, err := service.Search(ctx, "url", "https://example.com/a.jpg", nil); err != nil {
		t.Fatalf("Search: %v", err)
	}
	rows, err := service.HistoryList(ctx, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("HistoryList = %d/%v", len(rows), err)
	}

	raw, err := service.HistoryDelete(ctx, rows[0].ID)
	if err != nil {
		t.Fatalf("HistoryDelete: %v", err)
	}
	var deleted struct {
		Status  string `json:"status"`
		Deleted int64  `json:"deleted"`
	}
	if err := jsonv2.Unmarshal(raw, &deleted); err != nil {
		t.Fatalf("json.Unmarshal(HistoryDelete): %v", err)
	}
	if deleted.Status != "success" || deleted.Deleted != 1 {
		t.Errorf("HistoryDelete 返回 = %+v", deleted)
	}
	raw, err = service.HistoryDelete(ctx, rows[0].ID)
	if err != nil {
		t.Fatalf("重复 HistoryDelete: %v", err)
	}
	if err := jsonv2.Unmarshal(raw, &deleted); err != nil {
		t.Fatalf("json.Unmarshal(重复 HistoryDelete): %v", err)
	}
	if deleted.Status != "success" || deleted.Deleted != 0 {
		t.Errorf("重复 HistoryDelete 返回 = %+v，期望 deleted=0", deleted)
	}

	if _, err := service.Search(ctx, "url", "https://example.com/b.jpg", nil); err != nil {
		t.Fatalf("Search(b): %v", err)
	}
	raw, err = service.HistoryClear(ctx)
	if err != nil {
		t.Fatalf("HistoryClear: %v", err)
	}
	if err := jsonv2.Unmarshal(raw, &deleted); err != nil {
		t.Fatalf("json.Unmarshal(HistoryClear): %v", err)
	}
	if deleted.Status != "success" || deleted.Deleted != 1 {
		t.Errorf("HistoryClear 返回 = %+v", deleted)
	}
	rows, err = service.HistoryList(ctx, nil)
	if err != nil {
		t.Fatalf("清空后 HistoryList: %v", err)
	}
	if rows == nil || len(rows) != 0 {
		t.Errorf("清空后 rows = %#v，期望非 nil 空切片", rows)
	}
}
