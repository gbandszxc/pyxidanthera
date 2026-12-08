package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNovelSingleResolvesWithoutNetwork 对应 Rust `novel_single_resolves_without_network`。
func TestNovelSingleResolvesWithoutNetwork(t *testing.T) {
	items, err := NovelSource{Kind: NovelSingle, ID: 12345}.Resolve(context.Background(), nil)
	if err != nil {
		t.Fatalf("单篇解析不应触网: %v", err)
	}
	if len(items) != 1 || items[0].NovelID != 12345 || items[0].Order != nil {
		t.Fatalf("单篇解析结果不符: %+v", items)
	}
}

// TestIllustSingleResolvesWithoutNetwork 对应 Rust `illust_single_resolves_without_network`。
func TestIllustSingleResolvesWithoutNetwork(t *testing.T) {
	ids, err := IllustSource{Kind: IllustSingle, ID: 99}.Resolve(context.Background(), nil)
	if err != nil {
		t.Fatalf("单幅解析不应触网: %v", err)
	}
	if len(ids) != 1 || ids[0] != 99 {
		t.Fatalf("单幅解析结果不符: %v", ids)
	}
}

// TestSeriesResolveMapsContentOrder 保护系列目录按 contentOrder 映射 order 的行为。
func TestSeriesResolveMapsContentOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/novel/series/7":
			writeAjax(w, http.StatusOK, map[string]any{"title": "系列", "userName": "作者", "userId": 42, "total": 3})
		case "/ajax/novel/series_content/7":
			writeAjax(w, http.StatusOK, map[string]any{"page": map[string]any{"seriesContents": []any{
				map[string]any{"id": 103, "series": map[string]any{"contentOrder": 3}},
				map[string]any{"id": 101, "series": map[string]any{"contentOrder": 1}},
				map[string]any{"id": 102, "series": map[string]any{"contentOrder": 2}},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	items, err := NovelSource{Kind: NovelSeries, ID: 7}.Resolve(context.Background(), newFakeAPI(t, srv, nil))
	if err != nil {
		t.Fatalf("系列解析失败: %v", err)
	}
	wantIDs := []int64{101, 102, 103}
	if len(items) != len(wantIDs) {
		t.Fatalf("话数不符: %+v", items)
	}
	for i, want := range wantIDs {
		if items[i].NovelID != want || items[i].Order == nil || *items[i].Order != int64(i+1) {
			t.Fatalf("第 %d 话不符: %+v", i, items[i])
		}
	}
}

// TestUserNovelResolveExpandsSeriesThenScattered 保护用户全集展开顺序与去重。
func TestUserNovelResolveExpandsSeriesThenScattered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/user/42/profile/all":
			writeAjax(w, http.StatusOK, map[string]any{
				"novelSeries": []any{map[string]any{"id": 7, "title": "系列"}},
				// idMapKeys 按字符串升序 → 101、201。
				"novels": map[string]any{"201": nil, "101": nil},
			})
		case "/ajax/novel/series/7":
			writeAjax(w, http.StatusOK, map[string]any{"title": "系列", "userName": "作者", "userId": 42, "total": 2})
		case "/ajax/novel/series_content/7":
			writeAjax(w, http.StatusOK, map[string]any{"page": map[string]any{"seriesContents": []any{
				map[string]any{"id": 101, "series": map[string]any{"contentOrder": 1}},
				map[string]any{"id": 102, "series": map[string]any{"contentOrder": 2}},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	items, err := NovelSource{Kind: NovelUser, ID: 42}.Resolve(context.Background(), newFakeAPI(t, srv, nil))
	if err != nil {
		t.Fatalf("用户全集解析失败: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("应得 3 项（系列 2 + 散篇 1，101 去重），实际 %+v", items)
	}
	if items[0].NovelID != 101 || items[0].Order == nil || *items[0].Order != 1 {
		t.Fatalf("系列首话不符: %+v", items[0])
	}
	if items[1].NovelID != 102 || items[1].Order == nil || *items[1].Order != 2 {
		t.Fatalf("系列次话不符: %+v", items[1])
	}
	if items[2].NovelID != 201 || items[2].Order != nil {
		t.Fatalf("散篇不符: %+v", items[2])
	}
}

// TestUserIllustResolveConcatenatesIllustsThenManga 保护插画全集顺序。
func TestUserIllustResolveConcatenatesIllustsThenManga(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ajax/user/42/profile/all" {
			http.NotFound(w, r)
			return
		}
		writeAjax(w, http.StatusOK, map[string]any{
			"illusts": map[string]any{"12": nil, "11": nil},
			"manga":   map[string]any{"13": nil},
		})
	}))
	defer srv.Close()

	ids, err := IllustSource{Kind: IllustUser, ID: 42}.Resolve(context.Background(), newFakeAPI(t, srv, nil))
	if err != nil {
		t.Fatalf("插画全集解析失败: %v", err)
	}
	want := []int64{11, 12, 13}
	if len(ids) != len(want) {
		t.Fatalf("id 数不符: %v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("id 顺序不符: %v, want %v", ids, want)
		}
	}
}
