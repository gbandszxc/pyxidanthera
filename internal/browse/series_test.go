package browse

import (
	"fmt"
	"strings"
	"testing"
)

// bwSeriesContentBody 构造 series_content 响应（orders 为 contentOrder）。
func bwSeriesContentBody(orders []int64) string {
	parts := make([]string, 0, len(orders))
	for _, o := range orders {
		parts = append(parts, fmt.Sprintf(
			`{"id":"%d","title":"第%d话","series":{"contentOrder":%d},"textLength":%d,"uploadTimestamp":1759000000,"xRestrict":0}`,
			o, o, o, 1000+o))
	}
	return `{"page":{"seriesContents":[` + strings.Join(parts, ",") + `]}}`
}

func TestParseNovelSeriesDetailCursorSemantics(t *testing.T) {
	meta := bwTestJSON(t, `{
		"id":1093870,"title":"系列","userId":"28640","userName":"作者",
		"caption":"简介","cover":"https://i.pximg.net/sc.jpg",
		"total":45,"isConcluded":false
	}`)
	orders30 := make([]int64, 30)
	for i := range orders30 {
		orders30[i] = int64(i + 1)
	}
	d := parseNovelSeriesDetail(1093870, meta, bwTestJSON(t, bwSeriesContentBody(orders30)), 30)
	if d.Total != 45 || d.NextLastOrder == nil || *d.NextLastOrder != 30 {
		t.Fatalf("满 30 条游标 = %+v", d.NextLastOrder)
	}
	if d.Contents[0].SeriesOrder != 1 {
		t.Fatalf("首条 order = %d", d.Contents[0].SeriesOrder)
	}
	if d.Contents[0].UpdateDate == nil || *d.Contents[0].UpdateDate != "1759000000" {
		t.Fatalf("uploadTimestamp 原文 = %v", d.Contents[0].UpdateDate)
	}
	if d.Contents[0].TextLength == nil || *d.Contents[0].TextLength != 1001 {
		t.Fatalf("text_length = %v", d.Contents[0].TextLength)
	}
	if d.IsConcluded == nil || *d.IsConcluded {
		t.Fatalf("is_concluded = %v", d.IsConcluded)
	}
	if d.ID != 1093870 || d.Title != "系列" || d.UserID != 28640 || d.UserName != "作者" {
		t.Fatalf("元数据 = %+v", d)
	}
	if d.Caption == nil || *d.Caption != "简介" || d.Cover == nil || *d.Cover != "https://i.pximg.net/sc.jpg" {
		t.Fatalf("caption/cover = %+v", d)
	}

	orders15 := make([]int64, 15)
	for i := range orders15 {
		orders15[i] = int64(i + 31)
	}
	d = parseNovelSeriesDetail(1093870, meta, bwTestJSON(t, bwSeriesContentBody(orders15)), 30)
	if d.NextLastOrder != nil {
		t.Fatalf("末条 order=45 >= total=45 应到底: %v", *d.NextLastOrder)
	}

	// 不足一批（total 未知）→ 到底。
	d = parseNovelSeriesDetail(1093870, bwTestJSON(t, `{"id":1093870,"title":"S"}`),
		bwTestJSON(t, bwSeriesContentBody([]int64{1, 2})), 30)
	if d.NextLastOrder != nil {
		t.Fatalf("不足一批应到底: %v", *d.NextLastOrder)
	}
	// 空列表 → 到底。
	d = parseNovelSeriesDetail(1093870, meta, bwTestJSON(t, `{"page":{"seriesContents":[]}}`), 30)
	if d.NextLastOrder != nil || len(d.Contents) != 0 {
		t.Fatalf("空列表应到底: %+v", d)
	}
	if d.Contents == nil {
		t.Fatalf("contents 必须序列化为 [] 而非 nil")
	}
	// 缺 contentOrder 用 1-based 遍历序兜底；缺 id 跳过。
	contents := parseSeriesContents(bwTestJSON(t, `{"page":{"seriesContents":[
		{"id":"1","title":"a"},
		{"title":"缺 id"},
		{"id":"2","series":{"contentOrder":9}}
	]}}`))
	if len(contents) != 2 {
		t.Fatalf("contents = %+v", contents)
	}
	if contents[0].SeriesOrder != 1 || contents[1].SeriesOrder != 9 {
		t.Fatalf("order 兜底 = %d/%d", contents[0].SeriesOrder, contents[1].SeriesOrder)
	}
}

func TestParseIllustSeriesMapsSeriesAndContents(t *testing.T) {
	body := bwTestJSON(t, `{
		"page":{
			"series":[{"workId":"149896311","order":14},{"workId":"149798080","order":13}],
			"total":14,"seriesId":"344074","isSetCover":false,
			"recentUpdatedWorkIds":[],"isWatched":true,"isNotifying":false
		},
		"thumbnails":{"illust":[
			{"id":"149896311","title":"第14话","illustType":1,"pageCount":30,"xRestrict":1,
				"seriesId":"344074","seriesTitle":"测试系列",
				"url":"https://i.pximg.net/c/250x250_80_a2/custom-thumb/a.jpg",
				"urls":{
					"250x250":"https://i.pximg.net/c/250x250_80_a2/custom-thumb/a.jpg",
					"360x360":"https://i.pximg.net/c/360x360/custom-thumb/a.jpg",
					"540x540":"https://i.pximg.net/c/540x540/custom-thumb/a.jpg"},
				"tags":[{"name":"R-18"}],"aiType":1,"sl":2,
				"userId":"1101","userName":"画师A",
				"createDate":"2026-09-20T20:57:00+09:00",
				"updateDate":"2026-09-20T20:57:00+09:00",
				"bookmarkData":null,"isUnlisted":false,"isMasked":false},
			{"id":"149798080","title":"第13话","illustType":1,"pageCount":12,"xRestrict":0,
				"seriesId":"344074","seriesTitle":"测试系列",
				"url":"https://i.pximg.net/c/250x250_80_a2/custom-thumb/b.jpg",
				"aiType":2,"sl":2,
				"userId":"1101","userName":"画师A",
				"updateDate":"2026-09-01T12:00:00+09:00"}
		]},
		"illustSeries":[
			{"id":"344074","userId":"1101","title":"测试系列","description":"",
				"caption":"系列简介","total":14,"firstIllustId":"149798080",
				"latestIllustId":"149896311","createDate":"2026-08-01T10:00:00+09:00",
				"updateDate":"2026-09-20T20:57:00+09:00","content_order":null,
				"url":null,"coverImageSl":null,"watchCount":null,
				"isWatched":true,"isNotifying":false},
			{"id":"341166","userId":"1101","title":"其他系列","total":3}
		],
		"users":[{"userId":"1101","name":"画师A","image":"https://i.pximg.net/a50.jpg",
			"imageBig":"https://i.pximg.net/a170.jpg","premium":false,"isFollowed":true}]
	}`)
	d := parseIllustSeries(body, 344074, 1)
	if d.ID != 344074 || d.Title != "测试系列" || d.UserID != 1101 || d.UserName != "画师A" {
		t.Fatalf("元数据 = %+v", d)
	}
	if d.UserAvatar == nil || *d.UserAvatar != "https://i.pximg.net/a170.jpg" {
		t.Fatalf("头像 imageBig 优先 = %v", d.UserAvatar)
	}
	if d.Caption == nil || *d.Caption != "系列简介" || d.Cover != nil {
		t.Fatalf("caption/cover = %+v %+v", d.Caption, d.Cover)
	}
	if d.Total != 14 || d.IsConcluded || d.IsWatched == nil || !*d.IsWatched {
		t.Fatalf("total/concluded/watched = %+v", d)
	}
	if d.UpdateDate == nil || *d.UpdateDate != "2026-09-20T20:57:00+09:00" {
		t.Fatalf("update_date = %v", d.UpdateDate)
	}
	if len(d.Contents) != 2 || d.Contents[0].ID != 149896311 || d.Contents[1].ID != 149798080 {
		t.Fatalf("分集映射 = %+v", d.Contents)
	}
	first := d.Contents[0]
	if first.Kind != "illust" || first.Title != "第14话" ||
		first.Cover != "https://i.pximg.net/c/360x360/custom-thumb/a.jpg" {
		t.Fatalf("首条字段 = %+v", first)
	}
	if first.PageCount == nil || *first.PageCount != 30 || first.XRestrict == nil || *first.XRestrict != 1 {
		t.Fatalf("首条计数 = %+v", first)
	}
	if first.SeriesOrder != 14 || first.AIType == nil || *first.AIType != 1 {
		t.Fatalf("首条 order/ai = %+v", first)
	}
	if d.Contents[1].Cover != "https://i.pximg.net/c/250x250_80_a2/custom-thumb/b.jpg" {
		t.Fatalf("无 360x360 档应回退顶层 url: %q", d.Contents[1].Cover)
	}
	if d.Page != 1 || d.TotalPages != 2 || d.NextPage == nil || *d.NextPage != 2 {
		t.Fatalf("分页 = page %d total_pages %d next %v", d.Page, d.TotalPages, d.NextPage)
	}

	// 自定义封面路径（isSetCover=true 时 url 为字符串）。
	covered := parseIllustSeries(bwTestJSON(t, `{
		"page":{"series":[],"total":1},
		"illustSeries":[{"id":"7","userId":"1","title":"S","total":1,
			"url":"https://i.pximg.net/series-cover/master/x.jpg"}]
	}`), 7, 1)
	if covered.Cover == nil || *covered.Cover != "https://i.pximg.net/series-cover/master/x.jpg" {
		t.Fatalf("cover = illustSeries[0].url: %v", covered.Cover)
	}
}

func TestParseIllustSeriesEmptyAndOverpage(t *testing.T) {
	d := parseIllustSeries(bwTestJSON(t, `{}`), 42, 1)
	if len(d.Contents) != 0 || d.ID != 42 || d.Title != "" || d.UserName != "" || d.Total != 0 {
		t.Fatalf("全缺应空目录且回显 id: %+v", d)
	}
	if d.IsConcluded || d.Page != 1 || d.TotalPages != 0 || d.NextPage != nil {
		t.Fatalf("空目录分页 = %+v", d)
	}
	over := bwTestJSON(t, `{
		"page":{"series":[],"total":14,"seriesId":"344074"},
		"thumbnails":{"illust":[]},
		"illustSeries":[{"id":"344074","userId":"1101","title":"测试系列","total":14,
			"url":null,"isWatched":false}],
		"users":[]
	}`)
	if p1 := parseIllustSeries(over, 344074, 1); p1.TotalPages != 2 || p1.NextPage == nil || *p1.NextPage != 2 {
		t.Fatalf("page1 = %+v", p1)
	}
	if p2 := parseIllustSeries(over, 344074, 2); p2.NextPage != nil {
		t.Fatalf("page==total_pages 应到底")
	}
	p3 := parseIllustSeries(over, 344074, 3)
	if len(p3.Contents) != 0 || p3.NextPage != nil {
		t.Fatalf("超页静默空页: %+v", p3)
	}
	if p3.IsWatched == nil || *p3.IsWatched {
		t.Fatalf("meta.isWatched 优先: %v", p3.IsWatched)
	}

	for _, tc := range []struct {
		total int64
		next  bool
	}{{12, false}, {13, true}} {
		body := bwTestJSON(t, fmt.Sprintf(`{
			"page":{"series":[],"total":%d},
			"illustSeries":[{"id":"7","userId":"1","title":"S","total":%d}]
		}`, tc.total, tc.total))
		got := parseIllustSeries(body, 7, 1)
		if (got.NextPage != nil) != tc.next {
			t.Fatalf("total=%d next=%v", tc.total, got.NextPage)
		}
	}

	// 缺 workId / 孤儿 workId 逐条跳过。
	partial := bwTestJSON(t, `{
		"page":{"series":[{"workId":"1","order":3},{"order":2},{"workId":"999","order":1}],"total":3},
		"thumbnails":{"illust":[{"id":"1","title":"第3话","illustType":0,"url":"https://i.pximg.net/a.jpg"}]},
		"illustSeries":[{"id":"7","userId":"1","title":"S","total":3}]
	}`)
	got := parseIllustSeries(partial, 7, 1)
	if len(got.Contents) != 1 || got.Contents[0].ID != 1 || got.Contents[0].SeriesOrder != 3 {
		t.Fatalf("缺项跳过 = %+v", got.Contents)
	}
}
