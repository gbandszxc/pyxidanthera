package browse

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

// UserWorksOrder 是作者作品的本地展示排序（不改 pixiv 请求串）。
type UserWorksOrder uint8

const (
	// UserWorksDesc 是 id 降序（最新在前，缺省/非法值回落）。
	UserWorksDesc UserWorksOrder = iota
	// UserWorksAsc 是 id 升序（最旧在前）。
	UserWorksAsc
)

// ParseUserWorksOrder 解析 order 参数：仅 "asc" 为升序；未给 / 非法值
// （任何非 "asc" 字符串）一律回落 Desc——展示偏好不该让整页作者作品报错。
func ParseUserWorksOrder(raw *string) UserWorksOrder {
	if raw != nil && *raw == "asc" {
		return UserWorksAsc
	}
	return UserWorksDesc
}

// userWorksBatch 是作者作品每批条数（pixiv 接口页固定 60）。
const userWorksBatch = 60

// sliceUserWorksIDs 全集排序 + 60/批切片（**先排序后切片**，page 从 1 起）：
// 返回 (本批 id, total, has_more)。
func sliceUserWorksIDs(ids []int64, order UserWorksOrder, page int64) ([]int64, int64, bool) {
	sort.Slice(ids, func(i, j int) bool {
		if order == UserWorksAsc {
			return ids[i] < ids[j]
		}
		return ids[i] > ids[j]
	})
	total := int64(len(ids))
	if page < 1 {
		page = 1
	}
	start := (page - 1) * userWorksBatch
	// 与 Rust `skip(start).take(BATCH)` 一致：start 越过末尾得空批。
	if start >= total {
		return []int64{}, total, start+userWorksBatch < total
	}
	end := start + userWorksBatch
	if end > total {
		end = total
	}
	batch := append([]int64(nil), ids[start:end]...)
	return batch, total, start+userWorksBatch < total
}

// orderUserWorksBatch 把批内条目重排为请求的 id 顺序（对象形响应按键升序返回，
// 直接渲染会得到「正序」观感）。未在请求列表中的条目稳定地排在最后，不丢条目。
func orderUserWorksBatch(items []BrowseWorkItem, batch []int64) []BrowseWorkItem {
	if len(items) == 0 {
		return items
	}
	pos := make(map[int64]int, len(batch))
	for i, id := range batch {
		pos[id] = i
	}
	const unknown = int(^uint(0) >> 1)
	sort.SliceStable(items, func(i, j int) bool {
		pi, iOK := pos[items[i].ID]
		if !iOK {
			pi = unknown
		}
		pj, jOK := pos[items[j].ID]
		if !jOK {
			pj = unknown
		}
		return pi < pj
	})
	return items
}

// parseUserWorksBatch 解析 /ajax/user/{id}/illusts|novels?ids[]= 响应 → items。
// 响应兼容对象形（{id: 条目}）与数组形两种；对象形按 key 字典序迭代（对齐
// Rust 显式排序，不受 Map 迭代顺序影响）。
func parseUserWorksBatch(body any, fallbackKind string) []BrowseWorkItem {
	var entries []any
	if arr := jsonArr(body); arr != nil {
		entries = arr
	} else if obj := jsonObj(body); obj != nil {
		keys := make([]string, 0, len(obj))
		for key := range obj {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		entries = make([]any, 0, len(keys))
		for _, key := range keys {
			entries = append(entries, obj[key])
		}
	}
	items := make([]BrowseWorkItem, 0, len(entries))
	for _, v := range entries {
		if item := parseWorkThumb(v, fallbackKind); item != nil {
			items = append(items, *item)
		}
	}
	return items
}

// parseProfileAllIDs 解析 /ajax/user/{id}/profile/all 的 id 全集。
// illusts/manga/novels 是对象形（键转 i64，非法键跳过，键按字符串升序迭代）。
func parseProfileAllIDs(body any) (illusts, manga, novels []int64) {
	obj := jsonObj(body)
	get := func(key string) []int64 {
		raw, exists := obj[key]
		if !exists {
			return []int64{}
		}
		m := jsonObj(raw)
		if m == nil {
			return []int64{}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			if _, err := strconv.ParseInt(k, 10, 64); err == nil {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		ids := make([]int64, 0, len(keys))
		for _, k := range keys {
			if n, err := strconv.ParseInt(k, 10, 64); err == nil {
				ids = append(ids, n)
			}
		}
		return ids
	}
	return get("illusts"), get("manga"), get("novels")
}

// parseUserProfile 解析 /ajax/user/{id}?full=1 body → BrowseUserProfile。
// pixiv_id：实测响应没有 account 键（他人 handle 不可得），恒为空串。
func parseUserProfile(id int64, body any) BrowseUserProfile {
	profileImg := ""
	if s := strField(body, "imageBig"); s != nil {
		profileImg = *s
	} else if s := strField(body, "image"); s != nil {
		profileImg = *s
	}
	var isFollowed *bool
	if b, ok := asBoolStrict(field(body, "isFollowed")); ok {
		isFollowed = &b
	}
	return BrowseUserProfile{
		ID:             looseIntOr(field(body, "userId"), id),
		Name:           strOrDefault(body, "name"),
		PixivID:        strOrDefault(body, "account"),
		ProfileImg:     profileImg,
		CommentHTML:    strField(body, "commentHtml"),
		Background:     strField(body, "background"),
		FollowingCount: looseIntPtr(field(body, "following")),
		MypixivCount:   looseIntPtr(field(body, "mypixivCount")),
		IsFollowed:     isFollowed,
	}
}

// UserProfile 返回作者信息：/ajax/user/{id}?full=1。
func (a *API) UserProfile(ctx context.Context, id int64) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/user/%d?full=1&lang=zh", id))
	if err != nil {
		return nil, err
	}
	return marshalWire(parseUserProfile(id, body))
}

// UserWorks 返回作者作品：profile/all 取 id 全集 → 按 order 排序（默认降序）
// → 60/批切片 → illusts|novels?ids[]=。next_page = 批索引+1（还有剩余时）。
// order 仅影响本地排序与切片，pixiv 请求串不变。
func (a *API) UserWorks(ctx context.Context, id int64, kind string, page int64, order *string) (json.RawMessage, error) {
	var allKey, seg string
	switch kind {
	case "illust":
		allKey, seg = "illusts", "illusts"
	case "manga":
		allKey, seg = "manga", "illusts"
	case "novel":
		allKey, seg = "novels", "novels"
	default:
		return nil, clientError("不支持的作品类型: %s", kind)
	}
	if page < 1 {
		page = 1
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	all, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/user/%d/profile/all?sensitiveFilterMode=userSetting&lang=zh", id))
	if err != nil {
		return nil, err
	}
	illusts, manga, novels := parseProfileAllIDs(all)
	var ids []int64
	switch allKey {
	case "illusts":
		ids = illusts
	case "manga":
		ids = manga
	default:
		ids = novels
	}
	batch, total, hasMore := sliceUserWorksIDs(ids, ParseUserWorksOrder(order), page)
	if len(batch) == 0 {
		last := true
		return marshalWire(BrowseList{
			Items:      []BrowseWorkItem{},
			Total:      &total,
			IsLastPage: &last,
		})
	}
	query := ""
	for i, wid := range batch {
		if i > 0 {
			query += "&"
		}
		query += "ids[]=" + strconv.FormatInt(wid, 10)
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/user/%d/%s?%s&lang=zh", id, seg, query))
	if err != nil {
		return nil, err
	}
	fallback := "illust"
	if kind == "novel" {
		fallback = "novel"
	}
	items := orderUserWorksBatch(parseUserWorksBatch(body, fallback), batch)
	var nextPage *int64
	if hasMore {
		n := page + 1
		nextPage = &n
	}
	last := !hasMore
	return marshalWire(BrowseList{
		Items:      nonNilSlice(items),
		Total:      &total,
		NextPage:   nextPage,
		IsLastPage: &last,
	})
}
