package browse

import (
	"context"
	"encoding/json"
	"fmt"
)

// Ranking 返回排行榜：illust/manga/ugoira → /ranking.php；novel → /ajax/ranking/novel。
// date 为 yyyymmdd（可选，供历史榜单切换）。
func (a *API) Ranking(ctx context.Context, kind, mode string, page int64, date *string) (json.RawMessage, error) {
	if err := validateRanking(kind, mode); err != nil {
		return nil, err
	}
	if err := validateRankingDate(date); err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	dateParam := ""
	if date != nil {
		dateParam = "&date=" + *date
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	var body any
	if kind == "novel" {
		body, err = client.GetJSON(ctx, fmt.Sprintf(
			"/ajax/ranking/novel?mode=%s&p=%d&format=json&lang=zh%s", mode, page, dateParam))
	} else {
		body, err = client.GetJSON(ctx, fmt.Sprintf(
			"/ranking.php?format=json&mode=%s&content=%s&p=%d&lang=zh%s", mode, kind, page, dateParam))
	}
	if err != nil {
		return nil, err
	}
	if kind == "novel" {
		return marshalWire(parseRankingNovel(body, page))
	}
	return marshalWire(parseRankingIllust(body, page))
}

// validateRanking 校验排行榜 kind/mode 白名单。
func validateRanking(kind, mode string) error {
	var modes []string
	switch kind {
	case "illust", "manga", "ugoira":
		modes = RankingModesIllust
	case "novel":
		modes = RankingModesNovel
	default:
		return clientError("不支持的排行榜类型: %s", kind)
	}
	if !containsString(modes, mode) {
		// 文案与 Rust 一致（此处历史实现复用了「类型」措辞）。
		return clientError("不支持的排行榜类型: %s", mode)
	}
	return nil
}

// validateRankingDate 校验 date 参数为 yyyymmdd（None 合法）。
func validateRankingDate(date *string) error {
	if date == nil {
		return nil
	}
	if len(*date) == 8 && isASCIIDigits(*date) {
		return nil
	}
	return clientError("date 格式应为 yyyymmdd: %s", *date)
}

// parseRankingIllust 解析 ranking.php 平铺 contents。
// next 字段：正数 → next_page；false/0 → 无下一页；键缺失或 null → 每页 50 条估算。
func parseRankingIllust(body any, page int64) BrowseRanking {
	contents := jsonArr(field(body, "contents"))
	items := make([]BrowseWorkItem, 0, len(contents))
	for _, c := range contents {
		id, ok := asI64Loose(field(c, "illust_id"))
		if !ok {
			continue
		}
		kind := "illust"
		switch n, ok := asI64Loose(field(c, "illust_type")); {
		case ok && n == 1:
			kind = "manga"
		case ok && n == 2:
			kind = "ugoira"
		}
		var xRestrict *int64
		if n, ok := asI64Loose(jsonPointer(c, "/illust_content_type/sexual")); ok {
			xRestrict = &n
		} else {
			xRestrict = looseIntPtr(field(c, "x_restrict"))
		}
		items = append(items, BrowseWorkItem{
			ID:         id,
			Kind:       kind,
			Title:      titleField(c, id),
			AuthorID:   looseIntOr(field(c, "user_id"), 0),
			AuthorName: strOrDefault(c, "user_name"),
			ProfileImg: strField(c, "profile_img"),
			Cover:      strField(c, "url"),
			PageCount:  looseIntOr(field(c, "illust_page_count"), 1),
			XRestrict:  xRestrict,
			Tags:       parseTags(field(c, "tags")),
			CreateDate: strField(c, "date"),
			Rank:       looseIntPtr(field(c, "rank")),
		})
	}
	var nextPage *int64
	if raw, exists := jsonObj(body)["next"]; exists && raw != nil {
		if n, ok := asI64Loose(raw); ok && n > 0 {
			nextPage = &n
		}
	} else if len(items) >= 50 {
		n := page + 1
		nextPage = &n
	}
	return BrowseRanking{
		Items:    items,
		Date:     ymdField(body, "date"),
		PrevDate: ymdField(body, "prev_date"),
		NextDate: ymdField(body, "next_date"),
		NextPage: nextPage,
	}
}

// parseRankingNovel 解析 /ajax/ranking/novel 的 display_a.rank_a 平铺结构。
// 无 next 字段：按每页 50 条（rank_a 实际条数）判断是否还有下一页。
func parseRankingNovel(body any, page int64) BrowseRanking {
	entries := jsonArr(jsonPointer(body, "/display_a/rank_a"))
	items := make([]BrowseWorkItem, 0, len(entries))
	for _, c := range entries {
		id, ok := asI64Loose(field(c, "id"))
		if !ok {
			continue
		}
		var seriesID *int64
		if sid, ok := asI64Loose(field(c, "series_id")); ok && sid != 0 {
			seriesID = &sid
		}
		items = append(items, BrowseWorkItem{
			ID:            id,
			Kind:          "novel",
			Title:         titleField(c, id),
			AuthorID:      looseIntOr(field(c, "user_id"), 0),
			AuthorName:    strOrDefault(c, "user_name"),
			ProfileImg:    strField(c, "profile_img"),
			Cover:         strField(c, "url"),
			XRestrict:     looseIntPtr(field(c, "x_restrict")),
			Tags:          parseTags(field(c, "tag_a")),
			CreateDate:    strField(c, "create_date"),
			TextLength:    looseIntPtr(field(c, "character_count")),
			SeriesID:      seriesID,
			SeriesTitle:   strField(c, "series_title"),
			BookmarkCount: looseIntPtr(field(c, "bookmark_count")),
			Rank:          looseIntPtr(field(c, "rank")),
		})
	}
	var nextPage *int64
	if len(items) >= 50 {
		n := page + 1
		nextPage = &n
	}
	return BrowseRanking{
		Items:    items,
		Date:     ymdField(body, "date"),
		NextPage: nextPage,
	}
}

// ymdField 读取字符串日期并归一为 yyyymmdd；缺失/空串返回 nil。
func ymdField(body any, key string) *string {
	s := strField(body, key)
	if s == nil {
		return nil
	}
	normalized := normalizeYMD(*s)
	return &normalized
}
