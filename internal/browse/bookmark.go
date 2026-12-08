package browse

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"strings"
)

// bookmarkListPath 构造收藏列表请求路径（order 只支持 desc、mode 只支持 all，
// 写死；tag 缺省传空串与官方请求一致）。
func bookmarkListPath(uid int64, kind, rest string, tag *string, offset, limit int64) string {
	seg := "illusts"
	if kind == "novel" {
		seg = "novels"
	}
	tagValue := ""
	if tag != nil {
		tagValue = *tag
	}
	return "/ajax/user/" + pct(uid) + "/" + seg + "/bookmarks?tag=" + percentEncode(tagValue) +
		"&offset=" + pct(offset) + "&limit=" + pct(limit) + "&rest=" + rest +
		"&order=desc&mode=all&lang=zh"
}

// illustDeleteForm 取消插画收藏 form 体：`bookmark_id=`（与 add 的 JSON 体不对称）。
func illustDeleteForm(bookmarkID string) string {
	return "bookmark_id=" + percentEncode(bookmarkID)
}

// novelDeleteForm 取消小说收藏 form 体（旧式表单端点）：
// `tt`=csrf token（放表单字段而非请求头）+ 固定分页参数 +
// `book_id%5B%5D`={bookmarkId}（`[]` 按实测做百分号编码）+ `del=1`。
func novelDeleteForm(csrfToken, bookmarkID string) string {
	return "tt=" + percentEncode(csrfToken) +
		"&p=1&untagged=0&rest=show&book_id%5B%5D=" + percentEncode(bookmarkID) + "&del=1"
}

// bookmarkAddPayload 是添加收藏 JSON 体的线格式（id 实测为字符串）。
type bookmarkAddPayload struct {
	IllustID string   `json:"illust_id,omitempty"`
	NovelID  string   `json:"novel_id,omitempty"`
	Restrict int64    `json:"restrict"`
	Comment  string   `json:"comment"`
	Tags     []string `json:"tags"`
}

// BookmarkList 返回收藏列表：GET /ajax/user/{uid}/(illusts|novels)/bookmarks。
// uid 缺省走 /ajax/user/self 探测缓存；显式传入按该作者取他人公开收藏。
// rest: show=公开 / hide=非公开；order=desc、mode=all 写死。
func (a *API) BookmarkList(ctx context.Context, kind, rest string, tag *string, offset int64, limit *int64, userID *int64) (json.RawMessage, error) {
	if kind != "illust" && kind != "novel" {
		return nil, clientError("不支持的收藏类型: %s", kind)
	}
	if rest != "show" && rest != "hide" {
		return nil, clientError("不支持的可见范围: %s", rest)
	}
	// 他人无私密可见范围（服务端直接「没有权限」），前置拒绝。
	if userID != nil && rest != "show" {
		return nil, clientError("他人收藏仅支持 rest=show（私密收藏仅本人可见）")
	}
	if offset < 0 {
		offset = 0
	}
	defaultLimit := int64(48)
	if kind == "novel" {
		defaultLimit = 30
	}
	lim := defaultLimit
	if limit != nil {
		lim = *limit
	}
	if lim < 1 {
		lim = 1
	}
	if lim > 100 {
		lim = 100
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	var uid int64
	if userID != nil {
		uid = *userID
	} else {
		uid, err = a.selfUserID(ctx)
		if err != nil {
			return nil, err
		}
	}
	body, err := client.GetJSON(ctx, bookmarkListPath(uid, kind, rest, tag, offset, lim))
	if err != nil {
		return nil, err
	}
	fallback := "illust"
	if kind == "novel" {
		fallback = "novel"
	}
	return marshalWire(parseBookmarkList(body, fallback, offset, lim))
}

// BookmarkTags 返回收藏标签（一次返回 public/private 两组）。
// 路径是 `bookmark/tags` 单数子路径，无 rest 参数。
func (a *API) BookmarkTags(ctx context.Context, kind string) (json.RawMessage, error) {
	var seg string
	switch kind {
	case "illust":
		seg = "illusts"
	case "novel":
		seg = "novels"
	default:
		return nil, clientError("不支持的收藏类型: %s", kind)
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	uid, err := a.selfUserID(ctx)
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, "/ajax/user/"+pct(uid)+"/"+seg+"/bookmark/tags?lang=zh")
	if err != nil {
		return nil, err
	}
	return marshalWire(parseBookmarkTags(body))
}

// BookmarkAdd 添加收藏：POST /ajax/(illusts|novels)/bookmarks/add，
// 体为 `{illust_id|novel_id, restrict, comment, tags}`；restrict 0=公开 / 1=非公开。
// 返回 `{bookmarkId}`（插画取 body.last_bookmark_id，小说 body 即 id 字符串）。
func (a *API) BookmarkAdd(ctx context.Context, kind string, id, restrict int64, tags []string) (json.RawMessage, error) {
	if kind != "illust" && kind != "novel" {
		return nil, clientError("不支持的收藏类型: %s", kind)
	}
	if restrict != 0 && restrict != 1 {
		return nil, clientError("restrict 只能是 0（公开）或 1（非公开）: %d", restrict)
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	token, err := a.webCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	if tags == nil {
		tags = []string{}
	}
	payload := bookmarkAddPayload{
		Restrict: restrict,
		Comment:  "",
		Tags:     tags,
	}
	path := "/ajax/novels/bookmarks/add"
	if kind == "illust" {
		path = "/ajax/illusts/bookmarks/add"
		payload.IllustID = pct(id)
	} else {
		payload.NovelID = pct(id)
	}
	body, err := client.PostJSON(ctx, path, token, payload)
	if err != nil {
		if isAuthOrClient(err) {
			a.InvalidateSessionCaches()
		}
		return nil, err
	}
	bookmarkID, err := parseBookmarkAddID(body)
	if err != nil {
		return nil, err
	}
	return marshalWire(map[string]string{"bookmarkId": bookmarkID})
}

// BookmarkRemove 取消收藏。id 仅作契约参数保留（删除按 bookmarkID 定位）：
// 插画走 /ajax/illusts/bookmarks/delete 的 form `bookmark_id=`；小说走旧式表单
// /novel/bookmark_setting.php（token 放 tt 字段而非请求头，302 跳转即成功）。
func (a *API) BookmarkRemove(ctx context.Context, kind string, id int64, bookmarkID string) (json.RawMessage, error) {
	_ = id
	if kind != "illust" && kind != "novel" {
		return nil, clientError("不支持的收藏类型: %s", kind)
	}
	if strings.TrimSpace(bookmarkID) == "" {
		return nil, clientError("收藏 ID 不能为空")
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	token, err := a.webCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	result, err := func() (json.RawMessage, error) {
		if kind == "illust" {
			text, err := client.PostForm(ctx, "/ajax/illusts/bookmarks/delete", &token, illustDeleteForm(bookmarkID))
			if err != nil {
				return nil, err
			}
			var parsed any
			if err := jsonv2.Unmarshal([]byte(text), &parsed); err != nil {
				return nil, clientError("Pixiv 响应不是有效 JSON: %s", err)
			}
			if _, err := extractFormEnvelope(parsed); err != nil {
				return nil, err
			}
			return marshalWire(nil)
		}
		if _, err := client.PostForm(ctx, "/novel/bookmark_setting.php", nil, novelDeleteForm(token, bookmarkID)); err != nil {
			return nil, err
		}
		return marshalWire(nil)
	}()
	if err != nil && isAuthOrClient(err) {
		a.InvalidateSessionCaches()
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
