package pixiv

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	jsonv2 "encoding/json/v2"
)

// NovelData 是单篇小说完整数据（/ajax/novel/{id}）。
type NovelData struct {
	NovelID   int64  `json:"novel_id"`
	Title     string `json:"title"`
	UserID    int64  `json:"user_id"`
	UserName  string `json:"user_name"`
	PageCount int64  `json:"page_count"`
	// UpdateDate 保留原始字符串。
	UpdateDate string `json:"update_date"`
	// Content 是完整正文。
	Content string `json:"content"`
	// SeriesID/SeriesTitle 来自 seriesNavData（不是顶层字段）。
	SeriesID    *int64  `json:"series_id"`
	SeriesTitle *string `json:"series_title"`
	// CoverURL 为 coverUrl；缺失为空串。
	CoverURL string `json:"cover_url"`
	// TextEmbeddedImages 是 `[uploadedimage:id]` 的 id → 图片 URL。
	TextEmbeddedImages map[string]string `json:"text_embedded_images"`
}

// NovelSeries 是用户主页的系列条目（Rust 内部用 (id, title) 元组）。
type NovelSeries struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// ProfileAll 是用户主页全部作品 id。
type ProfileAll struct {
	Novels      []int64       `json:"novels"`
	NovelSeries []NovelSeries `json:"novel_series"`
	Illusts     []int64       `json:"illusts"`
	Manga       []int64       `json:"manga"`
}

// IllustData 是单幅插画元数据（/ajax/illust/{id}）。
type IllustData struct {
	// URLsOriginalP0 是 body.urls.original。
	URLsOriginalP0 string `json:"urls_original_p0"`
	// MetaPagesOriginal 是 meta.pages[].image_urls.original（缺失条目保留空串）。
	MetaPagesOriginal []string `json:"meta_pages_original"`
	IllustType        int64    `json:"illust_type"`
	PageCount         int64    `json:"page_count"`
	UserID            int64    `json:"user_id"`
	UserName          string   `json:"user_name"`
	Title             string   `json:"title"`
}

// UgoiraMeta 是动图元数据（/ajax/illust/{id}/ugoira_meta，需登录态）。
type UgoiraMeta struct {
	ZipURL string                `json:"zip_url"`
	Frames []UgoiraDownloadFrame `json:"frames"`
}

// UgoiraDownloadFrame 是一帧的文件名与停留毫秒数。
type UgoiraDownloadFrame struct {
	File  string `json:"file"`
	Delay uint32 `json:"delay"`
}

// SeriesItem 是系列目录的一话（novel_id + contentOrder）。
type SeriesItem struct {
	NovelID      int64 `json:"novel_id"`
	ContentOrder int64 `json:"content_order"`
}

// SeriesCatalog 是整包聚合结果。
type SeriesCatalog struct {
	SeriesTitle string       `json:"series_title"`
	AuthorName  string       `json:"author_name"`
	UserID      int64        `json:"user_id"`
	CoverURL    string       `json:"cover_url"`
	Items       []SeriesItem `json:"items"`
}

// imageURLTiers 是正文内嵌图档位偏好：1200x1200 足够正文宽度且远小于原图。
var imageURLTiers = []string{"1200x1200", "original", "480mw", "240mw", "128x128"}

func marshalJSON(v any) ([]byte, error) {
	return jsonv2.Marshal(v)
}

// asI64Loose 接受 JSON 整数或字符串数字（pixiv 的 id 字段两种形态都有）。
func asI64Loose(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x != math.Trunc(x) {
			return 0, false
		}
		if x < math.MinInt64 || x > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func asStrOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asSlice(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

// pathValue 等价 serde_json 的 pointer（仅支持对象键逐层）。
func pathValue(root any, keys ...string) (any, bool) {
	cur := root
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// idMapKeys 把 `{id: null}` 对象形映射转成 id 列表（非法键跳过）。serde_json
// 默认 Map 是 BTreeMap，键按字符串升序；这里排序保证与 Rust 一致的稳定顺序。
func idMapKeys(v any) []int64 {
	m, ok := v.(map[string]any)
	if !ok {
		return []int64{}
	}
	keys := make([]string, 0, len(m))
	for key := range m {
		if _, err := strconv.ParseInt(key, 10, 64); err == nil {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		n, _ := strconv.ParseInt(key, 10, 64)
		ids = append(ids, n)
	}
	return ids
}

// pickURLTier 从 urls 对象取第一个「存在且为字符串」的档位；该档位若为空串
// 则整体视为缺失（Rust `find_map(...).filter(...)` 不会继续回退）。
func pickURLTier(urls any) string {
	m, ok := urls.(map[string]any)
	if !ok {
		return ""
	}
	for _, tier := range imageURLTiers {
		if raw, exists := m[tier]; exists {
			if s, ok := raw.(string); ok {
				return s
			}
		}
	}
	return ""
}

// parseNovelEmbeddedImages 解析 textEmbeddedImages。
func parseNovelEmbeddedImages(body any) map[string]string {
	result := make(map[string]string)
	table, ok := pathValue(body, "textEmbeddedImages")
	if !ok {
		return result
	}
	m, ok := table.(map[string]any)
	if !ok {
		return result
	}
	for id, entry := range m {
		urls, ok := pathValue(entry, "urls")
		if !ok {
			continue
		}
		url := pickURLTier(urls)
		if url == "" {
			continue
		}
		result[id] = url
	}
	return result
}

// parseNovelData 把 /ajax/novel/{id} body 转 NovelData。
func parseNovelData(novelID int64, body any) NovelData {
	obj, _ := body.(map[string]any)
	title := strconv.FormatInt(novelID, 10)
	if raw, ok := obj["title"]; ok {
		if s, ok := raw.(string); ok && s != "" {
			title = s
		}
	}
	userID, _ := asI64Loose(obj["userId"])
	pageCount, ok := asI64Loose(obj["pageCount"])
	if !ok {
		pageCount = 1
	}
	var seriesID *int64
	if raw, ok := pathValue(body, "seriesNavData", "seriesId"); ok {
		if n, ok := asI64Loose(raw); ok {
			seriesID = &n
		}
	}
	var seriesTitle *string
	if raw, ok := pathValue(body, "seriesNavData", "title"); ok {
		if s, ok := raw.(string); ok {
			seriesTitle = &s
		}
	}
	return NovelData{
		NovelID:            novelID,
		Title:              title,
		UserID:             userID,
		UserName:           asStrOr(obj["userName"], ""),
		PageCount:          pageCount,
		UpdateDate:         asStrOr(obj["updateDate"], ""),
		Content:            asStrOr(obj["content"], ""),
		SeriesID:           seriesID,
		SeriesTitle:        seriesTitle,
		CoverURL:           asString(obj["coverUrl"]),
		TextEmbeddedImages: parseNovelEmbeddedImages(body),
	}
}

// parseSeriesContent 解析 `body.page.seriesContents[]`。
func parseSeriesContent(body any) []SeriesItem {
	raw, ok := pathValue(body, "page", "seriesContents")
	if !ok {
		return []SeriesItem{}
	}
	arr, ok := raw.([]any)
	if !ok {
		return []SeriesItem{}
	}
	items := make([]SeriesItem, 0, len(arr))
	for idx, entry := range arr {
		id, ok := asI64Loose(pathValueOrNil(entry, "id"))
		if !ok {
			continue
		}
		order, ok := asI64Loose(pathValueOrNil(entry, "series", "contentOrder"))
		if !ok {
			order = int64(idx + 1)
		}
		items = append(items, SeriesItem{NovelID: id, ContentOrder: order})
	}
	return items
}

func pathValueOrNil(root any, keys ...string) any {
	v, _ := pathValue(root, keys...)
	return v
}

// parseSeriesCover 兼容 cover 的字符串与 `{urls:{...}}` 对象两形态。
func parseSeriesCover(meta any) string {
	raw, ok := pathValue(meta, "cover")
	if !ok {
		return ""
	}
	if s, ok := raw.(string); ok {
		return s
	}
	return pickURLTier(pathValueOrNil(raw, "urls"))
}

// mergeSeriesBatches 跨批按 novel_id 去重（保首现），按 contentOrder 稳定排序，
// 容忍跳号。
func mergeSeriesBatches(batches [][]SeriesItem) []SeriesItem {
	seen := make(map[int64]struct{})
	items := make([]SeriesItem, 0)
	for _, batch := range batches {
		for _, item := range batch {
			if _, dup := seen[item.NovelID]; dup {
				continue
			}
			seen[item.NovelID] = struct{}{}
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].ContentOrder < items[j].ContentOrder })
	return items
}

// parseProfileAll 解析 /ajax/user/{id}/profile/all：novels/illusts/manga 是
// 对象形，novelSeries 是数组形。
func parseProfileAll(body any) ProfileAll {
	obj, _ := body.(map[string]any)
	series := []NovelSeries{}
	if arr, ok := asSlice(obj["novelSeries"]); ok {
		series = make([]NovelSeries, 0, len(arr))
		for _, entry := range arr {
			id, ok := asI64Loose(pathValueOrNil(entry, "id"))
			if !ok {
				continue
			}
			title := asStrOr(pathValueOrNil(entry, "title"), "")
			series = append(series, NovelSeries{ID: id, Title: title})
		}
	}
	return ProfileAll{
		Novels:      idMapKeys(obj["novels"]),
		NovelSeries: series,
		Illusts:     idMapKeys(obj["illusts"]),
		Manga:       idMapKeys(obj["manga"]),
	}
}

// parseIllustData 解析 /ajax/illust/{id}。
func parseIllustData(body any) IllustData {
	obj, _ := body.(map[string]any)
	pages := []string{}
	if arr, ok := asSlice(pathValueOrNil(body, "meta", "pages")); ok {
		pages = make([]string, 0, len(arr))
		for _, entry := range arr {
			url := ""
			if s, ok := pathValueOrNil(entry, "image_urls", "original").(string); ok {
				url = s
			} else if s, ok := pathValueOrNil(entry, "original").(string); ok {
				url = s
			}
			pages = append(pages, url)
		}
	}
	illustType, _ := asI64Loose(obj["illustType"])
	pageCount, ok := asI64Loose(obj["pageCount"])
	if !ok {
		pageCount = 1
	}
	userID, _ := asI64Loose(obj["userId"])
	return IllustData{
		URLsOriginalP0:    asString(pathValueOrNil(body, "urls", "original")),
		MetaPagesOriginal: pages,
		IllustType:        illustType,
		PageCount:         pageCount,
		UserID:            userID,
		UserName:          asStrOr(obj["userName"], ""),
		Title:             asStrOr(obj["title"], ""),
	}
}

// parseUgoiraMeta 解析 /ajax/illust/{id}/ugoira_meta：originalSrc 优先，
// zip_urls.original 兜底；fps 必须非空且帧字段严格合法。
func parseUgoiraMeta(id int64, body any) (UgoiraMeta, error) {
	original := zipURLString(pathValueOrNil(body, "originalSrc"))
	fb := zipURLString(pathValueOrNil(body, "zip_urls", "original"))
	zipURL := original
	if zipURL == "" {
		zipURL = fb
	}
	if zipURL == "" {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 无 zip 原图", id)}
	}
	framesRaw, ok := pathValue(body, "frames")
	if !ok {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 缺少 frames", id)}
	}
	// 重新编组后按结构体严格解码：serde 的 u32 不接受负值/小数/字符串，
	// 通用 JSON 树会丢失「整数 vs 浮点」区分，故不能直接断言 any。
	arr, ok := framesRaw.([]any)
	if !ok {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: frames 不是数组", id)}
	}
	for idx, entry := range arr {
		obj, ok := entry.(map[string]any)
		if !ok {
			return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 第 %d 帧不是对象", id, idx)}
		}
		if file, ok := obj["file"]; !ok {
			return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 第 %d 帧缺少 file", id, idx)}
		} else if _, ok := file.(string); !ok {
			return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 第 %d 帧 file 非字符串", id, idx)}
		}
		if delay, ok := obj["delay"]; !ok {
			return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 第 %d 帧缺少 delay", id, idx)}
		} else if _, ok := delay.(float64); !ok {
			return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: 第 %d 帧 delay 非数字", id, idx)}
		}
	}
	rawFrames, err := marshalJSON(framesRaw)
	if err != nil {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: %v", id, err)}
	}
	var frames []UgoiraDownloadFrame
	if err := jsonv2.Unmarshal(rawFrames, &frames); err != nil {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 帧序列无效: %v", id, err)}
	}
	if len(frames) == 0 {
		return UgoiraMeta{}, &PixivError{Kind: KindClient, Detail: fmt.Sprintf("ugoira 作品 %d 缺少动图帧", id)}
	}
	return UgoiraMeta{ZipURL: zipURL, Frames: frames}, nil
}

func zipURLString(v any) string {
	s, _ := v.(string)
	return s
}

// API 是 pixiv typed API 封装，共享同一个 Client 的限速/重试语义。
type API struct {
	client *Client
}

// NewAPI 构造 typed API。
func NewAPI(client *Client) *API {
	return &API{client: client}
}

// Client 返回共享的底层客户端。
func (a *API) Client() *Client { return a.client }

// GetNovel GET /ajax/novel/{id}。
func (a *API) GetNovel(ctx context.Context, id int64) (NovelData, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/novel/%d", id))
	if err != nil {
		return NovelData{}, err
	}
	return parseNovelData(id, body), nil
}

// GetSeriesContent GET /ajax/novel/series_content/{id}（单批 30 话）。
func (a *API) GetSeriesContent(ctx context.Context, id int64) ([]SeriesItem, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/novel/series_content/%d?limit=30&last_order=0&order_by=asc&lang=zh", id))
	if err != nil {
		return nil, err
	}
	return parseSeriesContent(body), nil
}

// GetSeriesContentAll 聚合系列元数据 + 游标循环取全部话。
// 终止条件：空批 / 不足一批 / 已覆盖 meta.total / 游标不再前进。
func (a *API) GetSeriesContentAll(ctx context.Context, id int64) (SeriesCatalog, error) {
	const limit = 30
	meta, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/novel/series/%d?lang=zh", id))
	if err != nil {
		return SeriesCatalog{}, err
	}
	total, _ := asI64Loose(pathValueOrNil(meta, "total"))
	var batches [][]SeriesItem
	var lastOrder int64
	for {
		body, err := a.client.GetJSON(ctx, fmt.Sprintf(
			"/ajax/novel/series_content/%d?limit=%d&last_order=%d&order_by=asc&lang=zh", id, limit, lastOrder))
		if err != nil {
			return SeriesCatalog{}, err
		}
		batch := parseSeriesContent(body)
		if len(batch) == 0 {
			break
		}
		next := lastOrder
		if len(batch) > 0 {
			next = batch[len(batch)-1].ContentOrder
		}
		batches = append(batches, batch)
		if int64(len(batch)) < limit || next <= lastOrder || (total > 0 && next >= total) {
			break
		}
		lastOrder = next
	}
	return SeriesCatalog{
		SeriesTitle: asStrOr(pathValueOrNil(meta, "title"), ""),
		AuthorName:  asStrOr(pathValueOrNil(meta, "userName"), ""),
		UserID:      mustI64(pathValueOrNil(meta, "userId")),
		CoverURL:    parseSeriesCover(meta),
		Items:       mergeSeriesBatches(batches),
	}, nil
}

func mustI64(v any) int64 {
	n, _ := asI64Loose(v)
	return n
}

// GetUserProfileAll GET /ajax/user/{id}/profile/all。
func (a *API) GetUserProfileAll(ctx context.Context, userID int64) (ProfileAll, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/user/%d/profile/all?sensitiveFilterMode=userSetting&lang=zh", userID))
	if err != nil {
		return ProfileAll{}, err
	}
	return parseProfileAll(body), nil
}

// GetIllust GET /ajax/illust/{id}。
func (a *API) GetIllust(ctx context.Context, id int64) (IllustData, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d", id))
	if err != nil {
		return IllustData{}, err
	}
	return parseIllustData(body), nil
}

// GetUserInfo GET /ajax/user/{id}，返回 (name, account)。
func (a *API) GetUserInfo(ctx context.Context, id int64) (string, string, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/user/%d", id))
	if err != nil {
		return "", "", err
	}
	return asStrOr(pathValueOrNil(body, "name"), ""), asStrOr(pathValueOrNil(body, "account"), ""), nil
}

// GetUgoiraMeta GET /ajax/illust/{id}/ugoira_meta。
func (a *API) GetUgoiraMeta(ctx context.Context, id int64) (UgoiraMeta, error) {
	body, err := a.client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d/ugoira_meta", id))
	if err != nil {
		return UgoiraMeta{}, err
	}
	return parseUgoiraMeta(id, body)
}

// GetUserSelf GET /ajax/user/self?lang=zh → (userData 原始 JSON, csrf token)。
// 该端点是扁平结构（无 error/body 信封）。
func (a *API) GetUserSelf(ctx context.Context) (any, string, error) {
	body, err := a.client.GetJSON(ctx, "/ajax/user/self?lang=zh")
	if err != nil {
		return nil, "", err
	}
	var userData any
	if v, ok := pathValue(body, "userData"); ok {
		userData = v
	}
	token := asString(pathValueOrNil(body, "token"))
	return userData, token, nil
}
