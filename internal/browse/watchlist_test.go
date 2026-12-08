package browse

import (
	"context"
	"testing"
)

// TestWatchlistValidation 覆盖端点内联追更类型白名单。
func TestWatchlistValidation(t *testing.T) {
	a := New(nil, nil)
	if _, err := a.Watchlist(context.Background(), "illust"); err == nil {
		t.Error("不支持的追更类型应报错")
	}
}

// TestParseWatchlistMangaMapsThumbsAndOrder 覆盖 watchedSeriesIds 排序、孤儿跳过
// 与漫画最新话封面/R-18 二次映射。
func TestParseWatchlistMangaMapsThumbsAndOrder(t *testing.T) {
	body := browseFixture(t, `{
		"page": {
			"total": "2",
			"maxPage": 1,
			"watchedSeriesIds": ["344074", "283930", "999999"]
		},
		"thumbnails": {"illust": [
			{"id": "149896311", "illustType": 1, "title": "最新话A", "userId": "1101",
			 "url": "https://i.pximg.net/c/250x250_80_a2/custom-thumb/a.jpg",
			 "urls": {"240mw": "https://i.pximg.net/c/240x480/img-master/a.jpg"},
			 "xRestrict": 1},
			{"id": "149798080", "illustType": 1, "title": "最新话B", "userId": "2202",
			 "url": "https://i.pximg.net/c/250x250_80_a2/custom-thumb/b.jpg",
			 "xRestrict": 0}
		]},
		"illustSeries": [
			{"id": "283930", "userId": "2202", "title": "系列B", "total": 20,
			 "latestIllustId": "149798080", "updateDate": "2026-09-18T12:17:48+09:00"},
			{"id": "344074", "userId": "1101", "title": "系列A", "total": 14,
			 "latestIllustId": "149896311", "updateDate": "2026-09-20T20:57:00+09:00"}
		],
		"users": [
			{"userId": "1101", "name": "画师A", "image": "https://i.pximg.net/a50.png",
			 "imageBig": "https://i.pximg.net/a170.png"},
			{"userId": "2202", "name": "画师B"}
		]
	}`)
	items, total, maxPage := parseWatchlist(body, "manga")
	if total != 2 || maxPage != 1 {
		t.Errorf("total/max_page = %d/%d, 期望 2/1", total, maxPage)
	}
	ids := make([]int64, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	assertBrowseIDs(t, "watchlist", ids, []int64{344074, 283930})
	first := items[0]
	if first.Kind != "manga" || first.Title != "系列A" || first.UserID != 1101 {
		t.Errorf("首项字段 = %+v", first)
	}
	if first.UserName != "画师A" {
		t.Errorf("users 数组兜底作者名失败: %q", first.UserName)
	}
	assertBrowseStr(t, "user_avatar", first.UserAvatar, "https://i.pximg.net/a170.png")
	assertBrowseStr(t, "cover", first.Cover, "https://i.pximg.net/c/240x480/img-master/a.jpg")
	assertBrowseInt(t, "x_restrict", first.XRestrict, 1)
	if first.Total != 14 {
		t.Errorf("total = %d, 期望 14", first.Total)
	}
	assertBrowseInt(t, "latest_work_id", first.LatestWorkID, 149896311)
	// 第二项：缩略项无 urls.240mw → 回退顶层 url 方图
	assertBrowseStr(t, "第二项 cover", items[1].Cover, "https://i.pximg.net/c/250x250_80_a2/custom-thumb/b.jpg")
	assertBrowseInt(t, "第二项 x_restrict", items[1].XRestrict, 0)
}

// TestParseWatchlistNovelUsesSeriesFields 覆盖小说系列自带封面/R-18/作者字段。
func TestParseWatchlistNovelUsesSeriesFields(t *testing.T) {
	body := browseFixture(t, `{
		"page": {"total": "1", "maxPage": 1, "watchedSeriesIds": ["10559822"]},
		"thumbnails": {"illust": [], "novel": []},
		"illustSeries": [],
		"novelSeries": [
			{"id": "10559822", "userId": "4501", "userName": "Daiakko",
			 "profileImageUrl": "https://i.pximg.net/p170.jpg",
			 "xRestrict": 1, "title": "系列N", "total": 4,
			 "latestNovelId": "20201502",
			 "updateDate": "2023-09-19T12:17:05+09:00",
			 "cover": {"urls": {
				 "240mw": "https://i.pximg.net/c/240x480_80/novel-cover-master/n.jpg",
				 "original": "https://i.pximg.net/novel-cover-original/n.png"
			 }}}
		],
		"users": []
	}`)
	items, total, maxPage := parseWatchlist(body, "novel")
	if total != 1 || maxPage != 1 || len(items) != 1 {
		t.Fatalf("total/max/len = %d/%d/%d", total, maxPage, len(items))
	}
	item := items[0]
	if item.Kind != "novel" || item.Title != "系列N" || item.UserName != "Daiakko" {
		t.Errorf("小说条目字段 = %+v", item)
	}
	assertBrowseStr(t, "user_avatar", item.UserAvatar, "https://i.pximg.net/p170.jpg")
	assertBrowseStr(t, "cover", item.Cover, "https://i.pximg.net/c/240x480_80/novel-cover-master/n.jpg")
	assertBrowseInt(t, "x_restrict", item.XRestrict, 1)
	if item.Total != 4 {
		t.Errorf("total = %d", item.Total)
	}
	assertBrowseInt(t, "latest_work_id", item.LatestWorkID, 20201502)
}

// TestParseWatchlistMissingOrEmpty 覆盖缺 page/系列与无 watchedSeriesIds 的原序回退。
func TestParseWatchlistMissingOrEmpty(t *testing.T) {
	items, total, maxPage := parseWatchlist(browseFixture(t, `{}`), "manga")
	if len(items) != 0 || total != 0 || maxPage != 1 {
		t.Errorf("空 body = %d/%d/%d, 期望 0/0/1", len(items), total, maxPage)
	}
	body := browseFixture(t, `{
		"illustSeries": [
			{"id": "2", "userId": "1", "title": "B", "total": 2, "latestIllustId": "22"},
			{"id": "1", "userId": "1", "title": "A", "total": 1, "latestIllustId": "11"}
		]
	}`)
	ordered, _, _ := parseWatchlist(body, "manga")
	assertBrowseIDs(t, "原序", []int64{ordered[0].ID, ordered[1].ID}, []int64{2, 1})
	if ordered[0].UserName != "" {
		t.Errorf("users 缺失时作者名应兜底空串，实际 %q", ordered[0].UserName)
	}
	if ordered[0].Cover != nil {
		t.Error("无 thumbnails 映射时封面应缺省")
	}
}
