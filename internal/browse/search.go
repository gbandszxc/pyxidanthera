package browse

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// userSearchSModes 是用户搜索匹配方式白名单（pixiv web bundle 枚举）。
var userSearchSModes = []string{"s_usr", "s_usr_full"}

// UserSearchPerPage 是用户搜索每页人数（实测 p=1/p=2 均 10 人）。
const UserSearchPerPage int64 = 10

// Search 请求 GET /ajax/search/artworks|novels/{word}，返回列表（含 total）。
func (a *API) Search(ctx context.Context, kind, word string, order, mode, sMode, searchType *string, page int64, usersIRI *string) (json.RawMessage, error) {
	if page < 1 {
		page = 1
	}
	path, err := searchPath(kind, word, order, mode, sMode, searchType, page, usersIRI)
	if err != nil {
		return nil, err
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, path)
	if err != nil {
		return nil, err
	}
	return marshalWire(parseSearch(body, kind, page))
}

// UserSearch 请求 GET /ajax/search/users?nick=&s_mode=&p=&i=，返回用户搜索。
func (a *API) UserSearch(ctx context.Context, word string, sMode *string, creatorOnly bool, page int64) (json.RawMessage, error) {
	if page < 1 {
		page = 1
	}
	path, err := userSearchPath(word, sMode, creatorOnly, page)
	if err != nil {
		return nil, err
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, path)
	if err != nil {
		return nil, err
	}
	return marshalWire(parseUserSearch(body, page))
}

// WorkCounts 逐项请求作品详情提取三项计数。并发经客户端全局限速自然排队；
// 单项失败跳过（warn 日志），不整体失败——无任何成功时返回空表。
func (a *API) WorkCounts(ctx context.Context, kind string, ids []int64) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	type result struct {
		id     int64
		counts WorkCounts
		ok     bool
	}
	results := make([]result, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := fmt.Sprintf("/ajax/illust/%d", id)
			if kind == "novel" {
				path = fmt.Sprintf("/ajax/novel/%d", id)
			}
			body, err := client.GetJSON(ctx, path)
			if err != nil {
				slog.Warn(fmt.Sprintf("作品计数获取失败（%s %d）", kind, id), "err", err)
				return
			}
			results[i] = result{id: id, counts: parseWorkCounts(body), ok: true}
		}()
	}
	wg.Wait()

	counts := make(map[string]WorkCounts, len(ids))
	for _, r := range results {
		if r.ok {
			counts[strconv.FormatInt(r.id, 10)] = r.counts
		}
	}
	return marshalWire(WorkCountsResult{Counts: counts})
}

// sanitizeSearchWord 去掉会破坏 URL 结构的 `?`/`#` 与控制字符，去首尾空白。
// 其余字符（含非 ASCII）由 percentEncode 编码后进路径段。
func sanitizeSearchWord(word string) (string, error) {
	var b strings.Builder
	b.Grow(len(word))
	for _, r := range word {
		if r == '?' || r == '#' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return "", clientError("搜索词不能为空")
	}
	if utf8.RuneCountInString(cleaned) > 200 {
		return "", clientError("搜索词过长")
	}
	return cleaned, nil
}

// searchPath 构造搜索路径（word 在路径段，query 为白名单 ASCII 参数）。
// usersIRI 档位过滤在 sanitize 之后、percent-encode 之前按单空格拼入词尾。
func searchPath(kind, word string, order, mode, sMode, searchType *string, page int64, usersIRI *string) (string, error) {
	word, err := sanitizeSearchWord(word)
	if err != nil {
		return "", err
	}
	orderValue := "date_d"
	if order != nil {
		orderValue = *order
	}
	if !containsString(SearchOrders, orderValue) {
		return "", clientError("不支持的排序方式: %s", orderValue)
	}
	modeValue := "all"
	if mode != nil {
		modeValue = *mode
	}
	if !containsString(SearchModes, modeValue) {
		return "", clientError("不支持的过滤模式: %s", modeValue)
	}
	params := []string{"order=" + orderValue, "mode=" + modeValue}
	if sMode != nil {
		if !containsString(SearchSModes, *sMode) {
			return "", clientError("不支持的检索方式: %s", *sMode)
		}
		params = append(params, "s_mode="+*sMode)
	}
	if usersIRI != nil {
		if !containsString(UsersIRILevels, *usersIRI) {
			return "", clientError("不支持的收藏数档位: %s", *usersIRI)
		}
		if sMode != nil && *sMode == "s_tag_full" {
			return "", clientError("标签完全一致检索（s_tag_full）不支持收藏数档位过滤")
		}
		word += " " + *usersIRI + "users入り"
	}

	var seg string
	var typeEffective *string
	switch kind {
	case "novel":
		seg = "novels"
	case "illust", "manga", "ugoira":
		seg = "artworks"
		effective := kind
		if searchType != nil {
			effective = *searchType
		}
		typeEffective = &effective
	default:
		return "", clientError("不支持的搜索类型: %s", kind)
	}
	if typeEffective != nil {
		if !containsString(SearchTypes, *typeEffective) {
			return "", clientError("不支持的作品类型: %s", *typeEffective)
		}
		params = append(params, "type="+*typeEffective)
	}
	if seg == "artworks" {
		params = append(params, "ai_type=0")
	}
	if page < 1 {
		page = 1
	}
	params = append(params, fmt.Sprintf("p=%d", page), "lang=zh")
	return fmt.Sprintf("/ajax/search/%s/%s?%s", seg, percentEncode(word), strings.Join(params, "&")), nil
}

// userSearchPath 构造用户搜索路径（词在 query，必须 percent-encode）。
func userSearchPath(word string, sMode *string, creatorOnly bool, page int64) (string, error) {
	word, err := sanitizeSearchWord(word)
	if err != nil {
		return "", err
	}
	mode := "s_usr"
	if sMode != nil {
		mode = *sMode
	}
	if !containsString(userSearchSModes, mode) {
		return "", clientError("不支持的用户匹配方式: %s", mode)
	}
	creator := "0"
	if creatorOnly {
		creator = "1"
	}
	if page < 1 {
		page = 1
	}
	return fmt.Sprintf(
		"/ajax/search/users?nick=%s&s_mode=%s&p=%d&i=%s&lang=zh",
		percentEncode(word), mode, page, creator,
	), nil
}

// percentEncode 将 RFC 3986 unreserved 之外的 UTF-8 字节编码为大写 %XX。
// 非 ASCII 直拼进路径实测 HTTP 400，必须编码。
func percentEncode(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&0x0f])
		}
	}
	return b.String()
}

// parseSearch 把 /ajax/search/artworks|novels body 解析为列表。
// illustManga / novel 容器里的 data 数组已是完整作品对象，逐项 parse。
func parseSearch(body any, kind string, page int64) BrowseList {
	isNovel := kind == "novel"
	var container any
	fallbackKind := "illust"
	if isNovel {
		container = field(body, "novel")
		fallbackKind = "novel"
	} else {
		container = field(body, "illustManga")
	}
	items := make([]BrowseWorkItem, 0)
	for _, d := range jsonArr(field(container, "data")) {
		if item := parseWorkThumb(d, fallbackKind); item != nil {
			items = append(items, *item)
		}
	}
	total := looseIntPtr(field(container, "total"))
	lastPage := looseIntPtr(field(container, "lastPage"))
	var nextPage *int64
	var isLastPage *bool
	if lastPage != nil {
		if page < *lastPage {
			n := page + 1
			nextPage = &n
		}
		last := page >= *lastPage
		isLastPage = &last
	}
	return BrowseList{
		Items:      items,
		Total:      total,
		NextPage:   nextPage,
		IsLastPage: isLastPage,
		LastPage:   lastPage,
	}
}

// parseUserSearch 把 /ajax/search/users 复合信封解析为用户搜索：
// page = { userIds, workIds, total }、users（与 userIds 同序）、
// thumbnails.illust|novel（作品缩略索引表）。无 lastPage，页数由 total ÷ 10 推导。
func parseUserSearch(body any, page int64) BrowseUserSearch {
	thumbsIllust := parseIndex(body, "illust")
	thumbsNovel := parseIndex(body, "novel")
	items := make([]BrowseUserItem, 0)
	for _, u := range jsonArr(field(body, "users")) {
		if item := parseUserItem(u, body, thumbsIllust, thumbsNovel); item != nil {
			items = append(items, *item)
		}
	}
	total := looseIntPtr(jsonPointer(body, "/page/total"))
	var pageCount int64
	hasCount := false
	if total != nil {
		pageCount = (*total + UserSearchPerPage - 1) / UserSearchPerPage
		hasCount = true
	}
	var nextPage *int64
	var isLastPage bool
	if hasCount && pageCount > 0 {
		if page < pageCount {
			n := page + 1
			nextPage = &n
		}
		isLastPage = page >= pageCount
	} else {
		// total=0 / 缺失 → 无下一页（fail-closed）
		isLastPage = true
	}
	return BrowseUserSearch{
		Items:      items,
		Total:      total,
		NextPage:   nextPage,
		IsLastPage: &isLastPage,
	}
}

// parseUserItem 解析单个用户条目；缺 userId 跳过整条。最近作品：
// page.workIds["<uid>"] 的 {id, type} 逐项查 thumbnails 索引表，缺项跳过。
func parseUserItem(u, body any, thumbsIllust, thumbsNovel map[int64]any) *BrowseUserItem {
	id, ok := asI64Loose(field(u, "userId"))
	if !ok {
		return nil
	}
	works := make([]BrowseWorkItem, 0)
	for _, entry := range jsonArr(jsonPointer(body, "/page/workIds/"+strconv.FormatInt(id, 10))) {
		kind, ok := field(entry, "type").(string)
		if !ok {
			continue
		}
		workID, ok := asI64Loose(field(entry, "id"))
		if !ok {
			continue
		}
		var thumb any
		var thumbOK bool
		fallback := "illust"
		if kind == "novel" {
			thumb, thumbOK = thumbsNovel[workID]
			fallback = "novel"
		} else {
			thumb, thumbOK = thumbsIllust[workID]
		}
		if !thumbOK {
			continue
		}
		if item := parseWorkThumb(thumb, fallback); item != nil {
			works = append(works, *item)
		}
	}
	name := strOrDefault(u, "name")
	if name == "" {
		name = strconv.FormatInt(id, 10)
	}
	var avatar string
	if s := strField(u, "imageBig"); s != nil {
		avatar = *s
	} else if s := strField(u, "image"); s != nil {
		avatar = *s
	}
	var followed *bool
	if b, ok := asBoolStrict(field(u, "isFollowed")); ok {
		followed = &b
	}
	return &BrowseUserItem{
		ID:         id,
		Name:       name,
		PixivID:    strOrDefault(u, "pixivId"),
		Avatar:     avatar,
		Comment:    strField(u, "comment"),
		IsFollowed: followed,
		Works:      works,
	}
}

// containsString 判断白名单是否包含目标值。
func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
