package browse

import (
	"context"
	"encoding/json"
	"fmt"
)

// IllustSeriesPageSize 是系列分集每页条数（pixiv /ajax/series 端点恒定值）。
const IllustSeriesPageSize int64 = 12

// parseSeriesContents 解析 /ajax/novel/series_content/{id} body.page.seriesContents。
// 缺 id 的条目跳过；contentOrder 缺失时用 1-based 遍历序兜底。
func parseSeriesContents(content any) []BrowseSeriesContent {
	arr := jsonArr(jsonPointer(content, "/page/seriesContents"))
	contents := make([]BrowseSeriesContent, 0, len(arr))
	for idx, c := range arr {
		id, ok := asI64Loose(field(c, "id"))
		if !ok {
			continue
		}
		contents = append(contents, BrowseSeriesContent{
			ID:          id,
			Title:       titleField(c, id),
			SeriesOrder: looseIntOr(jsonPointer(c, "/series/contentOrder"), int64(idx+1)),
			TextLength:  looseIntPtr(field(c, "textLength")),
			UpdateDate:  timestampField(c, "uploadTimestamp"),
			XRestrict:   looseIntPtr(field(c, "xRestrict")),
		})
	}
	return contents
}

// parseNovelSeriesDetail 系列元数据 + 内容列表 → BrowseSeriesDetail。
// 游标语义：末条 contentOrder 为下一批 last_order；返回空、不足一批或已覆盖
// total → null。
func parseNovelSeriesDetail(id int64, meta, content any, limit int64) BrowseSeriesDetail {
	total := looseIntOr(field(meta, "total"), 0)
	contents := parseSeriesContents(content)
	var nextLastOrder *int64
	if last := len(contents) - 1; last >= 0 {
		order := contents[last].SeriesOrder
		switch {
		case total > 0 && order >= total:
			// 已覆盖 total → 到底。
		case int64(len(contents)) < limit:
			// 不足一批：已到底。
		default:
			nextLastOrder = &order
		}
	}
	var isConcluded *bool
	if b, ok := asBoolStrict(field(meta, "isConcluded")); ok {
		isConcluded = &b
	}
	return BrowseSeriesDetail{
		ID:            looseIntOr(field(meta, "id"), id),
		Title:         strOrDefault(meta, "title"),
		UserID:        looseIntOr(field(meta, "userId"), 0),
		UserName:      strOrDefault(meta, "userName"),
		Caption:       strField(meta, "caption"),
		Cover:         strField(meta, "cover"),
		Total:         total,
		IsConcluded:   isConcluded,
		Contents:      nonNilSlice(contents),
		NextLastOrder: nextLastOrder,
	}
}

// parseIllustSeries 解析 GET /ajax/series/{id} → BrowseIllustSeriesDetail。
// page.series[]{workId, order} 提供本页分集顺序与话数，thumbnails.illust 同 id
// 条目提供作品字段（缺项逐条跳过）。系列元数据取 illustSeries[0]；作者名/头像
// 按 users[]（数组形状）兜底。
func parseIllustSeries(body any, id int64, page int64) BrowseIllustSeriesDetail {
	meta := jsonPointer(body, "/illustSeries/0")
	userID := looseIntOr(field(meta, "userId"), 0)
	userName := strField(meta, "userName")
	userAvatar := strField(meta, "profileImageUrl")
	// 作者名/头像兜底 users 索引表（/ajax/series 的 users 是数组形状）。
	if user, ok := usersIndexArray(body)[userID]; ok {
		if userName == nil {
			userName = strField(user, "name")
		}
		if userAvatar == nil {
			if s := strField(user, "imageBig"); s != nil {
				userAvatar = s
			} else {
				userAvatar = strField(user, "image")
			}
		}
	}
	// total：page.total 可解析优先；否则回退 illustSeries[0].total（含 0 也采用）。
	var total int64
	if n, ok := asI64Loose(jsonPointer(body, "/page/total")); ok {
		total = n
	} else if n, ok := asI64Loose(field(meta, "total")); ok {
		total = n
	}
	totalPages := (total + IllustSeriesPageSize - 1) / IllustSeriesPageSize
	index := parseIndex(body, "illust")
	arr := jsonArr(jsonPointer(body, "/page/series"))
	contents := make([]BrowseIllustSeriesEntry, 0, len(arr))
	for _, s := range arr {
		wid, ok := asI64Loose(field(s, "workId"))
		if !ok {
			continue
		}
		thumb, exists := index[wid]
		if !exists {
			continue
		}
		cover := ""
		if c := stringAtPointer(thumb, "/urls/360x360"); c != nil {
			cover = *c
		} else if raw, ok := field(thumb, "url").(string); ok {
			cover = raw
		}
		contents = append(contents, BrowseIllustSeriesEntry{
			ID:          wid,
			Kind:        "illust",
			Title:       titleField(thumb, wid),
			Cover:       cover,
			PageCount:   looseIntPtr(field(thumb, "pageCount")),
			XRestrict:   looseIntPtr(field(thumb, "xRestrict")),
			UpdateDate:  strField(thumb, "updateDate"),
			SeriesOrder: looseIntOr(field(s, "order"), 0),
			AIType:      looseIntPtr(field(thumb, "aiType")),
		})
	}
	var isWatched *bool
	if b, ok := asBoolLoose(field(meta, "isWatched")); ok {
		isWatched = &b
	} else if b, ok := asBoolLoose(jsonPointer(body, "/page/isWatched")); ok {
		isWatched = &b
	}
	var nextPage *int64
	if page < totalPages {
		n := page + 1
		nextPage = &n
	}
	return BrowseIllustSeriesDetail{
		ID:          looseIntOr(field(meta, "id"), id),
		Title:       strOrDefault(meta, "title"),
		UserID:      userID,
		UserName:    derefOrEmpty(userName),
		UserAvatar:  userAvatar,
		Caption:     strField(meta, "caption"),
		Cover:       strField(meta, "url"),
		Total:       total,
		IsConcluded: false,
		IsWatched:   isWatched,
		UpdateDate:  strField(meta, "updateDate"),
		Contents:    nonNilSlice(contents),
		Page:        page,
		TotalPages:  totalPages,
		NextPage:    nextPage,
	}
}

// derefOrEmpty 解引用字符串指针；nil 返回空串。
func derefOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// NovelSeries 返回小说系列目录：/ajax/novel/series/{id} 元数据 +
// series_content 游标分页（每批 30，last_order 缺省 0）。
func (a *API) NovelSeries(ctx context.Context, id int64, lastOrder *int64) (json.RawMessage, error) {
	const limit int64 = 30
	last := int64(0)
	if lastOrder != nil {
		last = *lastOrder
	}
	if last < 0 {
		last = 0
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	meta, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/novel/series/%d?lang=zh", id))
	if err != nil {
		return nil, err
	}
	content, err := client.GetJSON(ctx, fmt.Sprintf(
		"/ajax/novel/series_content/%d?limit=%d&last_order=%d&order_by=asc&lang=zh", id, limit, last))
	if err != nil {
		return nil, err
	}
	return marshalWire(parseNovelSeriesDetail(id, meta, content, limit))
}

// IllustSeries 返回插画/漫画系列分集：/ajax/series/{id}?p={page}&lang=zh。
// 页码制：每页恒 12 条、恒话数降序；超页返回空 series 不报错。
func (a *API) IllustSeries(ctx context.Context, id int64, page int64) (json.RawMessage, error) {
	if page < 1 {
		page = 1
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/series/%d?p=%d&lang=zh", id, page))
	if err != nil {
		return nil, err
	}
	return marshalWire(parseIllustSeries(body, id, page))
}
