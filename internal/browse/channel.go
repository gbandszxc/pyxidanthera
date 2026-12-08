package browse

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Channel 请求 GET /ajax/top/illust|manga|novel，返回频道页四板块 + 热门标签。
// kind 兼容前端命名的 "illustration"。
func (a *API) Channel(ctx context.Context, kind string, mode *string) (json.RawMessage, error) {
	path, err := channelPath(kind, mode)
	if err != nil {
		return nil, err
	}
	canonical := kind
	if canonical == "illustration" {
		canonical = "illust"
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, path)
	if err != nil {
		return nil, err
	}
	return marshalWire(parseChannel(body, canonical))
}

// channelPath 构造频道路径；普通频道与 R-18 频道为不同服务端快照。
func channelPath(kind string, mode *string) (string, error) {
	var seg string
	switch kind {
	case "illust", "illustration":
		seg = "illust"
	case "manga":
		seg = "manga"
	case "novel":
		seg = "novel"
	default:
		return "", clientError("不支持的频道类型: %s", kind)
	}
	suffix := ""
	if mode != nil {
		switch *mode {
		case "all":
		case "r18":
			suffix = "&mode=r18"
		default:
			return "", clientError("不支持的频道模式: %s", *mode)
		}
	}
	return fmt.Sprintf("/ajax/top/%s?lang=zh%s", seg, suffix), nil
}

// parseChannel 把频道页 body 组装为 BrowseChannel：page.* 板块 id → thumbnails
// 索引表映射（novel 频道查 thumbnails.novel）；缺板块输出空列表不报错。
func parseChannel(body any, kind string) BrowseChannel {
	indexKey := "illust"
	if kind == "novel" {
		indexKey = "novel"
	}
	index := parseIndex(body, indexKey)
	users := usersIndex(body)
	idsAt := func(pointer string) []any { return jsonArr(jsonPointer(body, pointer)) }

	follow := itemsFromIDs(idsAt("/page/follow"), index, users, indexKey)
	recommend := itemsFromIDs(idsAt("/page/recommend/ids"), index, users, indexKey)
	ranking := itemsFromIDs(idsAt("/page/ranking/items"), index, users, indexKey)
	newPostIDs := idsAt("/page/newPost")
	if len(newPostIDs) == 0 {
		newPostIDs = idsAt("/page/newNovels")
	}
	newPost := itemsFromIDs(newPostIDs, index, users, indexKey)

	tagSections := make([]BrowseChannelSection, 0)
	for _, section := range idsAt("/page/recommendByTag") {
		tag := strField(section, "tag")
		if tag == nil {
			continue
		}
		items := itemsFromIDs(jsonArr(field(section, "ids")), index, users, indexKey)
		if len(items) > 0 {
			tagSections = append(tagSections, BrowseChannelSection{Tag: *tag, Items: items})
		}
	}

	trendingTags := make([]TrendingTag, 0)
	tagTranslation := jsonObj(field(body, "tagTranslation"))
	for _, t := range idsAt("/page/trendingTags") {
		name := strField(t, "tag")
		if name == nil {
			continue
		}
		var translated *string
		if entry := jsonObj(tagTranslation[*name]); entry != nil {
			if s := strField(entry, "zh"); s != nil {
				translated = s
			} else {
				translated = strField(entry, "zh_tw")
			}
		}
		trendingTags = append(trendingTags, TrendingTag{
			Name:           *name,
			TranslatedName: translated,
			Count:          looseIntPtr(field(t, "illustCount")),
		})
	}

	var rankingDate *string
	if raw, ok := jsonPointer(body, "/page/ranking/date").(string); ok {
		normalized := normalizeYMD(raw)
		rankingDate = &normalized
	}

	return BrowseChannel{
		Follow:       listFromItems(follow),
		Recommend:    listFromItems(recommend),
		Ranking:      listFromItems(ranking),
		NewPost:      listFromItems(newPost),
		TagSections:  tagSections,
		TrendingTags: trendingTags,
		RankingDate:  rankingDate,
	}
}

// normalizeYMD 把榜单日期归一为 yyyymmdd。pixiv 同一语义字段实测三种形态：
// `20260930`、`2026-09-30`、`2026年9月30日`。识别不了的原样返回（不丢数据）。
func normalizeYMD(raw string) string {
	if len(raw) == 8 && isASCIIDigits(raw) {
		return raw
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r < '0' || r > '9' })
	if len(parts) != 3 {
		return raw
	}
	y, errY := strconv.ParseUint(parts[0], 10, 32)
	m, errM := strconv.ParseUint(parts[1], 10, 32)
	d, errD := strconv.ParseUint(parts[2], 10, 32)
	if errY != nil || errM != nil || errD != nil {
		return raw
	}
	if y < 1000 || y > 9999 || m < 1 || m > 12 || d < 1 || d > 31 {
		return raw
	}
	return fmt.Sprintf("%04d%02d%02d", y, m, d)
}

// isASCIIDigits 判断是否全为 ASCII 十进制数字。
func isASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
