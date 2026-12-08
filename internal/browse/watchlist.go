package browse

import (
	"context"
	"encoding/json"
	"fmt"
)

// Watchlist 请求 GET /ajax/watch_list/manga|novel，并按 page.maxPage 聚合后续页
// （上限 20 页防异常大订阅；空页提前收尾）。前端无需翻页。
func (a *API) Watchlist(ctx context.Context, kind string) (json.RawMessage, error) {
	var seg string
	switch kind {
	case "manga":
		seg = "manga"
	case "novel":
		seg = "novel"
	default:
		return nil, clientError("不支持的追更类型: %s", kind)
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/watch_list/%s?p=1&lang=zh", seg))
	if err != nil {
		return nil, err
	}
	items, total, maxPage := parseWatchlist(body, seg)

	lastPage := maxPage
	if lastPage > WatchlistMaxPages {
		lastPage = WatchlistMaxPages
	}
	page := int64(1)
	for page < lastPage {
		page++
		next, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/watch_list/%s?p=%d&lang=zh", seg, page))
		if err != nil {
			return nil, err
		}
		more, _, _ := parseWatchlist(next, seg)
		before := len(items)
		items = append(items, more...)
		if len(items) == before {
			break
		}
	}
	return marshalWire(BrowseWatchlist{
		Kind:    seg,
		Total:   total,
		MaxPage: maxPage,
		Items:   nonNilSlice(items),
	})
}

// parseWatchlist 解析追更列表 body，返回 (items, total, max_page)。
// 顺序按 page.watchedSeriesIds（官方列表序）；表里没有或映射不到的 id 跳过，
// watchedSeriesIds 缺失时回退系列数组原序。漫画：illustSeries + latestIllustId →
// thumbnails.illust 二次映射封面/R-18，作者回退 users（数组形状）；小说：novelSeries
// 自带 cover.urls / xRestrict / 作者（users 仅兜底）。
func parseWatchlist(body any, kind string) ([]BrowseWatchlistItem, int64, int64) {
	total := looseIntOr(jsonPointer(body, "/page/total"), 0)
	maxPage := looseIntOr(jsonPointer(body, "/page/maxPage"), 1)
	if maxPage < 1 {
		maxPage = 1
	}
	order := make([]int64, 0)
	for _, raw := range jsonArr(jsonPointer(body, "/page/watchedSeriesIds")) {
		if id, ok := asI64Loose(raw); ok {
			order = append(order, id)
		}
	}
	users := usersIndexArray(body)
	isNovel := kind == "novel"
	thumbs := make(map[int64]any)
	if !isNovel {
		thumbs = parseIndex(body, "illust")
	}
	seriesKey := "illustSeries"
	if isNovel {
		seriesKey = "novelSeries"
	}
	seriesArr := jsonArr(field(body, seriesKey))
	byID := make(map[int64]any, len(seriesArr))
	for _, s := range seriesArr {
		if id, ok := asI64Loose(field(s, "id")); ok {
			byID[id] = s
		}
	}
	ids := order
	if len(ids) == 0 {
		ids = make([]int64, 0, len(seriesArr))
		for _, s := range seriesArr {
			if id, ok := asI64Loose(field(s, "id")); ok {
				ids = append(ids, id)
			}
		}
	}

	items := make([]BrowseWatchlistItem, 0, len(ids))
	for _, id := range ids {
		s, ok := byID[id]
		if !ok {
			continue
		}
		userID := looseIntOr(field(s, "userId"), 0)
		userName := strField(s, "userName")
		userAvatar := strField(s, "profileImageUrl")
		if u, ok := users[userID]; ok {
			if userName == nil {
				userName = strField(u, "name")
			}
			if userAvatar == nil {
				if s := strField(u, "imageBig"); s != nil {
					userAvatar = s
				} else {
					userAvatar = strField(u, "image")
				}
			}
		}
		latestKey := "latestIllustId"
		if isNovel {
			latestKey = "latestNovelId"
		}
		latestWorkID := looseIntPtr(field(s, latestKey))

		var cover *string
		var xRestrict *int64
		if isNovel {
			cover = stringAtPointer(s, "/cover/urls/240mw")
			xRestrict = looseIntPtr(field(s, "xRestrict"))
		} else if latestWorkID != nil {
			if t, ok := thumbs[*latestWorkID]; ok {
				cover = stringAtPointer(t, "/urls/240mw")
				if cover == nil {
					cover = strField(t, "url")
				}
				xRestrict = looseIntPtr(field(t, "xRestrict"))
			}
		}

		seriesTotal := int64(0)
		if n := firstI64(s, "total", "publishedContentCount"); n != nil {
			seriesTotal = *n
		}
		items = append(items, BrowseWatchlistItem{
			ID:           id,
			Kind:         kind,
			Title:        titleField(s, id),
			UserID:       userID,
			UserName:     strOrEmpty(userName),
			UserAvatar:   userAvatar,
			Cover:        cover,
			XRestrict:    xRestrict,
			Total:        seriesTotal,
			UpdateDate:   strField(s, "updateDate"),
			LatestWorkID: latestWorkID,
		})
	}
	return items, total, maxPage
}
