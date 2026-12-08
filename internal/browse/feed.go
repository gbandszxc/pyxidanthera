package browse

import (
	"context"
	"encoding/json"
	"fmt"
)

// ----------------------------------------------------------------------
// 首页街（street）/ 发现 / 关注动态
// ----------------------------------------------------------------------

// HomeFeed 请求 POST /ajax/street/v2/main（首页混合推荐流；需 csrf token）。
// 无翻页：前端「换一批」重复调用并去重。token 失效（Auth/Client）清缓存自愈。
func (a *API) HomeFeed(ctx context.Context) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	token, err := a.webCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"k": nil, "vhi": nil, "vhm": nil, "vhn": nil, "vhc": nil}
	body, err := client.PostJSON(ctx, "/ajax/street/v2/main?lang=zh", token, payload)
	if err != nil {
		if isAuthOrClient(err) {
			a.InvalidateSessionCaches()
		}
		return nil, err
	}
	return marshalWire(parseStreet(body))
}

// parseStreet 把 POST /ajax/street/v2/main body 展平为列表：
// contents[].kind 分派解析，illust/manga/novel 卡组逐个输出，其它类型跳过。
func parseStreet(body any) BrowseList {
	items := make([]BrowseWorkItem, 0)
	for _, card := range jsonArr(field(body, "contents")) {
		kind, ok := field(card, "kind").(string)
		if !ok {
			continue
		}
		switch kind {
		case "illust", "manga", "novel":
			for _, thumb := range jsonArr(field(card, "thumbnails")) {
				if item := parseWorkThumb(thumb, kind); item != nil {
					items = append(items, *item)
				}
			}
		}
	}
	return listFromItems(items)
}

// Discover 请求 GET /ajax/discovery/artworks?mode=all&limit=60（无翻页参数）。
func (a *API) Discover(ctx context.Context) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, "/ajax/discovery/artworks?mode=all&limit=60&lang=zh")
	if err != nil {
		return nil, err
	}
	return marshalWire(parseDiscover(body))
}

// parseDiscover 把推荐条目 recommendedIllusts[].illustId 按顺序映射 thumbnails.illust。
func parseDiscover(body any) BrowseList {
	index := parseIndex(body, "illust")
	users := usersIndex(body)
	ids := make([]any, 0)
	for _, rec := range jsonArr(field(body, "recommendedIllusts")) {
		if id, ok := asI64Loose(field(rec, "illustId")); ok {
			ids = append(ids, id)
		}
	}
	return listFromItems(itemsFromIDs(ids, index, users, "illust"))
}

// FollowLatest 请求 GET /ajax/follow_latest/{kind}?p=&mode=，返回列表。
// next_page = isLastPage ? null : p+1（isLastPage 缺失时按每页 60 条估算）。
func (a *API) FollowLatest(ctx context.Context, kind, mode string, page int64) (json.RawMessage, error) {
	if kind != "illust" && kind != "novel" {
		return nil, clientError("不支持的类型: %s（仅 illust|novel）", kind)
	}
	if mode != "all" && mode != "safe" && mode != "r18" {
		return nil, clientError("不支持的过滤模式: %s", mode)
	}
	if page < 1 {
		page = 1
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/follow_latest/%s?p=%d&mode=%s&lang=zh", kind, page, mode))
	if err != nil {
		return nil, err
	}
	return marshalWire(parseFollowLatest(body, kind, page))
}

// parseFollowLatest 按 page.ids 顺序映射索引表，并按 isLastPage 计算契约分页语义。
func parseFollowLatest(body any, kind string, page int64) BrowseList {
	indexKey := "illust"
	if kind == "novel" {
		indexKey = "novel"
	}
	index := parseIndex(body, indexKey)
	users := usersIndex(body)
	items := itemsFromIDs(jsonArr(jsonPointer(body, "/page/ids")), index, users, indexKey)
	var nextPage *int64
	if last, ok := asBoolStrict(jsonObj(field(body, "page"))["isLastPage"]); ok {
		if !last {
			n := page + 1
			nextPage = &n
		}
	} else if len(items) >= 60 {
		n := page + 1
		nextPage = &n
	}
	isLast := nextPage == nil
	return BrowseList{
		Items:      nonNilSlice(items),
		NextPage:   nextPage,
		IsLastPage: &isLast,
	}
}
