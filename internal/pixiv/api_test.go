package pixiv

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func decodeFixture(t *testing.T, raw string) any {
	t.Helper()
	v, err := decodeJSON([]byte(raw))
	if err != nil {
		t.Fatalf("fixture JSON 无效: %v", err)
	}
	return v
}

func TestParseNovelFullShape(t *testing.T) {
	body := decodeFixture(t, `{
		"title": "相対性理論",
		"userId": "28640",
		"userName": "作者",
		"pageCount": 3,
		"updateDate": "2026-07-21T00:00:00+09:00",
		"content": "正文[line]",
		"seriesNavData": {"seriesId": 1093870, "title": "系列名"},
		"coverUrl": "https://i.pximg.net/c/600x1200/novel-cover/9000012.jpg"
	}`)
	d := parseNovelData(9000012, body)
	if d.NovelID != 9000012 || d.Title != "相対性理論" || d.UserID != 28640 || d.UserName != "作者" {
		t.Errorf("基础字段不符: %+v", d)
	}
	if d.PageCount != 3 || d.Content != "正文[line]" || d.CoverURL != "https://i.pximg.net/c/600x1200/novel-cover/9000012.jpg" {
		t.Errorf("内容字段不符: %+v", d)
	}
	if d.SeriesID == nil || *d.SeriesID != 1093870 || d.SeriesTitle == nil || *d.SeriesTitle != "系列名" {
		t.Errorf("seriesNavData 不符: %+v", d)
	}
	if len(d.TextEmbeddedImages) != 0 {
		t.Errorf("无 textEmbeddedImages 时应为空表: %v", d.TextEmbeddedImages)
	}
}

func TestParseNovelDefaults(t *testing.T) {
	d := parseNovelData(42, decodeFixture(t, `{"title":"t","content":"c"}`))
	if d.SeriesID != nil || d.SeriesTitle != nil {
		t.Errorf("缺 seriesNavData 应无系列: %+v", d)
	}
	if d.PageCount != 1 {
		t.Errorf("缺 pageCount 兜底 1，实际 %d", d.PageCount)
	}
	if d.UserID != 0 || d.UpdateDate != "" || d.CoverURL != "" {
		t.Errorf("默认值不符: %+v", d)
	}
	// 缺 title → 用 id 字符串；空 title 同样回退。
	d = parseNovelData(7, decodeFixture(t, `{"content":"c"}`))
	if d.Title != "7" {
		t.Errorf("缺 title 应回退 id，实际 %q", d.Title)
	}
	d = parseNovelData(8, decodeFixture(t, `{"title":"","content":"c"}`))
	if d.Title != "8" {
		t.Errorf("空 title 应回退 id，实际 %q", d.Title)
	}
}

func TestParseNovelEmbeddedImages(t *testing.T) {
	body := decodeFixture(t, `{"textEmbeddedImages":{
		"111": {"urls": {"original":"https://i.pximg.net/img/original/111.jpg","1200x1200":"https://i.pximg.net/img/1200/111.jpg"}},
		"222": {"urls": {"480mw":"https://i.pximg.net/img/480/222.jpg","240mw":"https://i.pximg.net/img/240/222.jpg"}},
		"333": {"urls": {"128x128":"https://i.pximg.net/img/128/333.jpg"}},
		"444": {"urls": {}},
		"555": {}
	}}`)
	images := parseNovelEmbeddedImages(body)
	if len(images) != 3 {
		t.Fatalf("应保留 3 条，实际 %d: %v", len(images), images)
	}
	if images["111"] != "https://i.pximg.net/img/1200/111.jpg" {
		t.Errorf("1200x1200 应优先: %q", images["111"])
	}
	if images["222"] != "https://i.pximg.net/img/480/222.jpg" {
		t.Errorf("缺高档位应回退 480mw: %q", images["222"])
	}
	if images["333"] != "https://i.pximg.net/img/128/333.jpg" {
		t.Errorf("128x128: %q", images["333"])
	}
	if got := parseNovelEmbeddedImages(decodeFixture(t, `{"textEmbeddedImages":{"9":{"urls":{"1200x1200":""}}}}`)); len(got) != 0 {
		t.Errorf("空档位字符串应视为缺失: %v", got)
	}
	for _, raw := range []string{`{}`, `{"textEmbeddedImages":null}`, `{"textEmbeddedImages":[]}`} {
		if got := parseNovelEmbeddedImages(decodeFixture(t, raw)); len(got) != 0 {
			t.Errorf("%s → %v", raw, got)
		}
	}
}

func TestParseSeriesCover(t *testing.T) {
	cases := []struct{ raw, want string }{
		{`{"cover":"https://i.pximg.net/series/1.jpg"}`, "https://i.pximg.net/series/1.jpg"},
		{`{"cover":{"urls":{"original":"https://i.pximg.net/series/2_og.jpg","1200x1200":"https://i.pximg.net/series/2_1200.jpg"}}}`, "https://i.pximg.net/series/2_1200.jpg"},
		{`{"cover":{"urls":{"480mw":"https://i.pximg.net/series/3_480.jpg"}}}`, "https://i.pximg.net/series/3_480.jpg"},
		{`{}`, ""},
		{`{"cover":{"urls":{}}}`, ""},
		{`{"cover":null}`, ""},
	}
	for _, tc := range cases {
		if got := parseSeriesCover(decodeFixture(t, tc.raw)); got != tc.want {
			t.Errorf("%s → %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestMergeSeriesBatches(t *testing.T) {
	batches := [][]SeriesItem{
		{{NovelID: 101, ContentOrder: 3}, {NovelID: 102, ContentOrder: 4}},
		{{NovelID: 100, ContentOrder: 1}, {NovelID: 99, ContentOrder: 3}, {NovelID: 103, ContentOrder: 8}},
		{{NovelID: 99, ContentOrder: 3}, {NovelID: 104, ContentOrder: 9}},
	}
	want := []SeriesItem{{100, 1}, {101, 3}, {99, 3}, {102, 4}, {103, 8}, {104, 9}}
	got := mergeSeriesBatches(batches)
	if len(got) != len(want) {
		t.Fatalf("长度 = %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("merge[%d] = %+v, want %+v（按 order 稳定排序、保首现去重）", i, got[i], want[i])
		}
	}
	if got := mergeSeriesBatches([][]SeriesItem{{}, {}}); len(got) != 0 {
		t.Errorf("空批应为空: %v", got)
	}
	if got := mergeSeriesBatches([][]SeriesItem{{{NovelID: 7, ContentOrder: 1}, {NovelID: 7, ContentOrder: 2}}}); len(got) != 1 || got[0].ContentOrder != 1 {
		t.Errorf("同批重复 id 应保首现: %v", got)
	}
}

func TestParseSeriesContent(t *testing.T) {
	body := decodeFixture(t, `{"page":{"seriesContents":[
		{"id":"9000012","series":{"contentOrder":1},"title":"第1话"},
		{"id":"9000013","series":{"contentOrder":2},"title":"第2话"},
		{"id":"1001","title":"缺 contentOrder"},
		{"id":"not-a-number","series":{"contentOrder":9}}
	]}}`)
	got := parseSeriesContent(body)
	want := []SeriesItem{{9000012, 1}, {9000013, 2}, {1001, 3}}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("item[%d]=%+v want %+v", i, got[i], want[i])
		}
	}
	for _, raw := range []string{`{"page":{"seriesContents":[]}}`, `{}`, `{"page":{}}`} {
		if len(parseSeriesContent(decodeFixture(t, raw))) != 0 {
			t.Errorf("%s 应为空", raw)
		}
	}
}

func TestParseProfileAll(t *testing.T) {
	body := decodeFixture(t, `{
		"novels": {"111": null, "abc": null, "222": null},
		"illusts": {"1": null, "2": null},
		"manga": {"9": null},
		"novelSeries": [{"id":55,"title":"S1"},{"id":"66","title":"S2"},{"title":"无 id"}]
	}`)
	p := parseProfileAll(body)
	if fmt.Sprint(p.Novels) != "[111 222]" || fmt.Sprint(p.Illusts) != "[1 2]" || fmt.Sprint(p.Manga) != "[9]" {
		t.Errorf("id 映射解析不符: %+v", p)
	}
	if len(p.NovelSeries) != 2 || p.NovelSeries[0] != (NovelSeries{55, "S1"}) || p.NovelSeries[1] != (NovelSeries{66, "S2"}) {
		t.Errorf("novelSeries 解析不符: %+v", p.NovelSeries)
	}
	p = parseProfileAll(decodeFixture(t, `{}`))
	if len(p.Novels) != 0 || len(p.NovelSeries) != 0 || len(p.Illusts) != 0 || len(p.Manga) != 0 {
		t.Errorf("空 body 应为空结构: %+v", p)
	}
}

func TestParseIllustData(t *testing.T) {
	body := decodeFixture(t, `{
		"urls":{"original":"https://i.pximg.net/img-original/img/x_p0.jpg"},
		"meta":{"pages":[
			{"image_urls":{"original":"https://i.pximg.net/x_p0.jpg"}},
			{"original":"https://i.pximg.net/x_p1.jpg"},
			{}
		]},
		"illustType":0,"pageCount":3,"userId":"77","userName":"画师","title":"作品"
	}`)
	d := parseIllustData(body)
	if d.URLsOriginalP0 != "https://i.pximg.net/img-original/img/x_p0.jpg" {
		t.Errorf("p0 = %q", d.URLsOriginalP0)
	}
	wantPages := []string{"https://i.pximg.net/x_p0.jpg", "https://i.pximg.net/x_p1.jpg", ""}
	if len(d.MetaPagesOriginal) != 3 || d.MetaPagesOriginal[0] != wantPages[0] || d.MetaPagesOriginal[1] != wantPages[1] || d.MetaPagesOriginal[2] != wantPages[2] {
		t.Errorf("pages = %#v", d.MetaPagesOriginal)
	}
	if d.IllustType != 0 || d.PageCount != 3 || d.UserID != 77 || d.UserName != "画师" || d.Title != "作品" {
		t.Errorf("字段不符: %+v", d)
	}

	anonymous := decodeFixture(t, `{"urls":{"original":"https://i.pximg.net/y_p0.png"},"illustType":1,"pageCount":2,"userId":9,"userName":"u","title":"t"}`)
	ad := parseIllustData(anonymous)
	if len(ad.MetaPagesOriginal) != 0 || ad.URLsOriginalP0 != "https://i.pximg.net/y_p0.png" || ad.IllustType != 1 {
		t.Errorf("匿名掩码解析不符: %+v", ad)
	}
}

func TestParseUgoiraMeta(t *testing.T) {
	m, err := parseUgoiraMeta(1, decodeFixture(t, `{
		"originalSrc":"https://x/a.zip",
		"zip_urls":{"original":"https://x/b.zip"},
		"frames":[{"file":"b.jpg","delay":40},{"file":"a.jpg","delay":90}]
	}`))
	if err != nil {
		t.Fatalf("首解失败: %v", err)
	}
	if m.ZipURL != "https://x/a.zip" || len(m.Frames) != 2 || m.Frames[0] != (UgoiraDownloadFrame{"b.jpg", 40}) || m.Frames[1] != (UgoiraDownloadFrame{"a.jpg", 90}) {
		t.Fatalf("ugoira meta 不符: %+v", m)
	}
	m, err = parseUgoiraMeta(1, decodeFixture(t, `{"zip_urls":{"original":"https://x/b.zip"},"frames":[{"file":"a.jpg","delay":40}]}`))
	if err != nil || m.ZipURL != "https://x/b.zip" {
		t.Fatalf("zip_urls 兜底失败: %v %+v", err, m)
	}
	for _, raw := range []string{
		`{"zip_urls":{"original":"https://x/b.zip"},"frames":[]}`,
		`{"zip_urls":{"original":"https://x/b.zip"},"frames":[{"file":"a.jpg","delay":-1}]}`,
		`{"zip_urls":{"original":"https://x/b.zip"},"frames":[{"file":"a.jpg","delay":1.5}]}`,
		`{"zip_urls":{"original":"https://x/b.zip"},"frames":[{"delay":1}]}`,
		`{"zip_urls":{"original":"https://x/b.zip"},"frames":[{"file":"a.jpg"}]}`,
	} {
		if _, err := parseUgoiraMeta(1, decodeFixture(t, raw)); err == nil {
			t.Errorf("应报错: %s", raw)
		}
	}
	_, err = parseUgoiraMeta(1, decodeFixture(t, `{}`))
	if pe, ok := err.(*PixivError); !ok || pe.Detail != "ugoira 作品 1 无 zip 原图" {
		t.Fatalf("缺 zip 原图错误不符: %v", err)
	}
}

// TestAPIEndpointPaths 验证类型化方法拼出的路径与解析。
func TestAPIEndpointPaths(t *testing.T) {
	fastTiming(t)
	var paths []string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.RequestURI())
		switch {
		case strings.HasPrefix(req.URL.Path, "/ajax/novel/1"):
			return jsonResponse(200, `{"error":false,"body":{"title":"n","content":"c","seriesNavData":{"seriesId":5,"title":"s"}}}`), nil
		case strings.HasPrefix(req.URL.Path, "/ajax/user/7/profile/all"):
			return jsonResponse(200, `{"error":false,"body":{"novels":{"1":null},"novelSeries":[{"id":3,"title":"t"}],"illusts":{},"manga":{}}}`), nil
		case strings.HasPrefix(req.URL.Path, "/ajax/illust/2/ugoira_meta"):
			return jsonResponse(200, `{"error":false,"body":{"originalSrc":"https://x/z.zip","frames":[{"file":"a.jpg","delay":10}]}}`), nil
		case strings.HasPrefix(req.URL.Path, "/ajax/illust/3"):
			return jsonResponse(200, `{"error":false,"body":{"urls":{"original":"https://x/p0.jpg"},"illustType":2,"pageCount":1,"userId":9,"userName":"u","title":"t"}}`), nil
		case strings.HasPrefix(req.URL.Path, "/ajax/user/9"):
			return jsonResponse(200, `{"error":false,"body":{"name":"name","account":"acct"}}`), nil
		case strings.HasPrefix(req.URL.Path, "/ajax/user/self"):
			return jsonResponse(200, `{"token":"tok","userData":{"id":"7"}}`), nil
		default:
			return emptyResponse(404), nil
		}
	})
	c := newTestClient(t, rt, nil)
	a := NewAPI(c)
	if _, err := a.GetNovel(context.Background(), 1); err != nil {
		t.Fatalf("GetNovel: %v", err)
	}
	if _, err := a.GetUserProfileAll(context.Background(), 7); err != nil {
		t.Fatalf("GetUserProfileAll: %v", err)
	}
	if _, err := a.GetUgoiraMeta(context.Background(), 2); err != nil {
		t.Fatalf("GetUgoiraMeta: %v", err)
	}
	if _, err := a.GetIllust(context.Background(), 3); err != nil {
		t.Fatalf("GetIllust: %v", err)
	}
	name, account, err := a.GetUserInfo(context.Background(), 9)
	if err != nil || name != "name" || account != "acct" {
		t.Fatalf("GetUserInfo: %q %q %v", name, account, err)
	}
	userData, token, err := a.GetUserSelf(context.Background())
	if err != nil || token != "tok" {
		t.Fatalf("GetUserSelf: %#v %q %v", userData, token, err)
	}
	wantPaths := []string{
		"/ajax/novel/1",
		"/ajax/user/7/profile/all?sensitiveFilterMode=userSetting&lang=zh",
		"/ajax/illust/2/ugoira_meta",
		"/ajax/illust/3",
		"/ajax/user/9",
		"/ajax/user/self?lang=zh",
	}
	if len(paths) != len(wantPaths) {
		t.Fatalf("请求数 %d, want %d: %v", len(paths), len(wantPaths), paths)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] {
			t.Errorf("请求[%d] = %q, want %q", i, paths[i], wantPaths[i])
		}
	}
}

// TestSeriesContentAllPagination 验证游标循环、30 条一批的终止条件与去重排序。
// 从 API 的实际路径、游标和响应结构出发，拼接后的目录应与生成序列逐项相同。
func TestSeriesPageBoundaries(t *testing.T) {
	fastTiming(t)
	for _, total := range []int{0, 1, 29, 30, 31, 59, 60, 61, 93} {
		calls := 0
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query()
			switch r.URL.Path {
			case "/ajax/novel/series/42":
				return jsonResponse(200, fmt.Sprintf(`{"error":false,"body":{"total":%d}}`, total)), nil
			case "/ajax/novel/series_content/42":
				offset := calls * 30
				calls++
				if q.Get("last_order") != fmt.Sprint(offset) || q.Get("limit") != "30" || q.Get("order_by") != "asc" || q.Get("lang") != "zh" {
					t.Errorf("总数 %d，第 %d 页参数不符", total, calls)
				}
				var items []string
				for i := offset + 1; i <= min(offset+30, total); i++ {
					id := fmt.Sprint(1000 + i)
					if i%2 == 1 {
						id = `"` + id + `"`
					}
					items = append(items, fmt.Sprintf(`{"id":%s,"series":{"contentOrder":%d}}`, id, i))
				}
				return jsonResponse(200, `{"error":false,"body":{"page":{"seriesContents":[`+strings.Join(items, ",")+`]}}}`), nil
			}
			return emptyResponse(404), nil
		})
		catalog, err := NewAPI(newTestClient(t, rt, nil)).GetSeriesContentAll(t.Context(), 42)
		if err != nil || len(catalog.Items) != total || calls != max(1, (total+29)/30) {
			t.Fatalf("总数 %d，实际 %d 项，%d 次请求，%v", total, len(catalog.Items), calls, err)
		}
		for i, item := range catalog.Items {
			if item.NovelID != int64(1001+i) || item.ContentOrder != int64(i+1) {
				t.Fatalf("总数 %d，第 %d 个条目 %+v", total, i, item)
			}
		}
	}
}

func TestProfileAndNestedSeriesIDs(t *testing.T) {
	fastTiming(t)
	for _, id := range []string{"42", `"42"`} {
		for _, top := range []string{"", `"seriesId":99,`, `"seriesId":null,`} {
			raw := `{` + top + `"seriesNavData":{"seriesId":` + id + `}}`
			got := parseNovelData(1, decodeFixture(t, raw))
			if got.SeriesID == nil || *got.SeriesID != 42 {
				t.Fatalf("系列应取嵌套字段，%s", raw)
			}
		}
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/ajax/user/5/profile/all" || r.URL.Query().Get("sensitiveFilterMode") != "userSetting" || r.URL.Query().Get("lang") != "zh" {
				return emptyResponse(404), nil
			}
			return jsonResponse(200, `{"error":false,"body":{"novels":{"11":null,"bad":null},"novelSeries":[{"id":`+id+`},{"id":"bad"}]}}`), nil
		})
		got, err := NewAPI(newTestClient(t, rt, nil)).GetUserProfileAll(t.Context(), 5)
		if err != nil || len(got.Novels) != 1 || got.Novels[0] != 11 || len(got.NovelSeries) != 1 || got.NovelSeries[0].ID != 42 {
			t.Fatalf("全集映射不符，%+v %v", got, err)
		}
	}
}

func TestSeriesContentAllPagination(t *testing.T) {
	fastTiming(t)
	var lastOrders []string
	var contentCalls atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/ajax/novel/series/10") {
			return jsonResponse(200, `{"error":false,"body":{"title":"系列","userName":"作者","userId":"8","total":31,"cover":{"urls":{"1200x1200":"https://x/cover.jpg"}}}}`), nil
		}
		if strings.HasPrefix(req.URL.Path, "/ajax/novel/series_content/10") {
			contentCalls.Add(1)
			lastOrders = append(lastOrders, req.URL.Query().Get("last_order"))
			var items []string
			if contentCalls.Load() == 1 {
				for i := 1; i <= 30; i++ {
					items = append(items, fmt.Sprintf(`{"id":"%d","series":{"contentOrder":%d}}`, 1000+i, i))
				}
			} else {
				// 第二批重复一话 + 新增第 31 话，验证保首现去重。
				items = append(items, `{"id":"1030","series":{"contentOrder":30}}`, `{"id":"1031","series":{"contentOrder":31}}`)
			}
			return jsonResponse(200, `{"error":false,"body":{"page":{"seriesContents":[`+strings.Join(items, ",")+`]}}}`), nil
		}
		return emptyResponse(404), nil
	})
	a := NewAPI(newTestClient(t, rt, nil))
	catalog, err := a.GetSeriesContentAll(context.Background(), 10)
	if err != nil {
		t.Fatalf("GetSeriesContentAll: %v", err)
	}
	if catalog.SeriesTitle != "系列" || catalog.AuthorName != "作者" || catalog.UserID != 8 || catalog.CoverURL != "https://x/cover.jpg" {
		t.Errorf("meta 字段不符: %+v", catalog)
	}
	if len(catalog.Items) != 31 {
		t.Fatalf("items = %d, want 31: %v", len(catalog.Items), catalog.Items)
	}
	for i := 1; i <= 31; i++ {
		if catalog.Items[i-1].ContentOrder != int64(i) {
			t.Fatalf("第 %d 项 order = %d", i, catalog.Items[i-1].ContentOrder)
		}
	}
	if contentCalls.Load() != 2 {
		t.Errorf("series_content 调用 = %d, want 2", contentCalls.Load())
	}
	if len(lastOrders) != 2 || lastOrders[0] != "0" || lastOrders[1] != "30" {
		t.Errorf("游标 last_order = %v, want [0 30]", lastOrders)
	}
}
