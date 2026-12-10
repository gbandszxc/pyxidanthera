package browse

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
)

// CommentMaxChars 是评论正文字符上限（官方评论框 maxlength=140）。
const CommentMaxChars = 140

// browseJSONTruthy 对齐 Rust json_truthy / Python 真值语义：
// null/false/0/""/[]/{} 为假。
func browseJSONTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// envelopeMessageString 对齐 serde_json Value 的字符串化：字符串原样，
// 数字用 JSON 数字形态，其余用 JSON 文本。
func envelopeMessageString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if s, ok := jsonNumberString(v); ok {
		return s
	}
	raw, err := jsonv2.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// extractFormEnvelope 对 form 端点返回的原始 JSON 复刻
// `extract_ajax_body`：error 真值 → Client("API error: …")；否则返回 body 字段
// （缺失时返回整个对象）。PostForm 返回文本，不经过客户端信封提取，故需本函数。
func extractFormEnvelope(body any) (any, error) {
	obj := jsonObj(body)
	if obj == nil {
		return body, nil
	}
	if raw, exists := obj["error"]; exists && browseJSONTruthy(raw) {
		message := ""
		if m, ok := obj["message"]; ok {
			message = envelopeMessageString(m)
		}
		return nil, clientError("API error: %s", message)
	}
	if value, exists := obj["body"]; exists {
		return value, nil
	}
	return obj, nil
}

// commentPostEndpoint 评论写端点：插画·漫画 → /rpc/post_comment.php + illust_id；
// 小说 → /novel/rpc/post_comment.php + novel_id。
func commentPostEndpoint(kind string) (path, idKey string, err error) {
	switch kind {
	case "illust", "manga":
		return "/rpc/post_comment.php", "illust_id", nil
	case "novel":
		return "/novel/rpc/post_comment.php", "novel_id", nil
	default:
		return "", "", clientError("不支持的作品类型: %s", kind)
	}
}

// pushParent 回复时追加 parent_id 字段（根评论不带该字段，与官方一致）。
func pushParent(form *strings.Builder, parentID *string) {
	if parentID == nil {
		return
	}
	form.WriteString("&parent_id=")
	form.WriteString(percentEncode(*parentID))
}

// commentAddRequest 构造发评论请求（文本）：form
// `type=comment&{illust_id|novel_id}={作品}&author_user_id={作品作者}&comment={正文}`，
// 回复追加 `&parent_id=`。
func commentAddRequest(kind string, id, authorID int64, comment string, parentID *string) (string, string, error) {
	path, idKey, err := commentPostEndpoint(kind)
	if err != nil {
		return "", "", err
	}
	var form strings.Builder
	fmt.Fprintf(&form, "type=comment&%s=%d&author_user_id=%d&comment=%s", idKey, id, authorID, percentEncode(comment))
	pushParent(&form, parentID)
	return path, form.String(), nil
}

// commentStampRequest 构造发表情贴图请求：form
// `type=stamp&{illust_id|novel_id}={作品}&author_user_id={作品作者}&stamp_id={贴图 id}`，
// **不带 comment 字段**，回复同样追加 parent_id。
func commentStampRequest(kind string, id, authorID int64, stampID string, parentID *string) (string, string, error) {
	path, idKey, err := commentPostEndpoint(kind)
	if err != nil {
		return "", "", err
	}
	var form strings.Builder
	fmt.Fprintf(&form, "type=stamp&%s=%d&author_user_id=%d&stamp_id=%s", idKey, id, authorID, percentEncode(stampID))
	pushParent(&form, parentID)
	return path, form.String(), nil
}

// commentDeleteRequest 构造删除评论请求：form `i_id={作品 id}&del_id={评论 id}`；
// 插画/漫画 → /rpc_delete_comment.php，小说 → /novel/rpc_delete_comment.php。
func commentDeleteRequest(kind string, id int64, commentID string) (string, string, error) {
	var path string
	switch kind {
	case "illust", "manga":
		path = "/rpc_delete_comment.php"
	case "novel":
		path = "/novel/rpc_delete_comment.php"
	default:
		return "", "", clientError("不支持的作品类型: %s", kind)
	}
	return path, fmt.Sprintf("i_id=%d&del_id=%s", id, percentEncode(commentID)), nil
}

// parsePublishedComment 发评论响应 body → PublishedComment。
// 缺 comment_id 视为失败——不因 HTTP 200 就回显成功（对齐关注写操作）。
func parsePublishedComment(body any) (PublishedComment, error) {
	var commentID string
	switch raw := field(body, "comment_id").(type) {
	case string:
		if raw != "" {
			commentID = raw
		}
	default:
		if s, ok := jsonNumberString(raw); ok {
			commentID = s
		}
	}
	if commentID == "" {
		return PublishedComment{}, clientError("评论发布响应缺少评论 ID，请刷新后重试")
	}
	return PublishedComment{
		CommentID: commentID,
		UserID:    looseIntOr(field(body, "user_id"), 0),
		UserName:  strOrDefault(body, "user_name"),
		ParentID:  strField(body, "parent_id"),
		StampID:   strField(body, "stamp_id"),
	}, nil
}

// workCommentsEndpoint 评论列表端点：插画/漫画 → illusts + illust_id；
// 小说 → novels + novel_id。
func workCommentsEndpoint(kind string) (seg, idKey string, err error) {
	switch kind {
	case "illust", "manga":
		return "illusts", "illust_id", nil
	case "novel":
		return "novels", "novel_id", nil
	default:
		return "", "", clientError("不支持的作品类型: %s", kind)
	}
}

// WorkComments 返回作品评论根列表：/ajax/illusts|novels/comments/roots。
// offset 游标分页（limit=10，同官方 web）；作者关闭评论区时该端点恒 400 →
// 返回 disabled 空信封而非报错。
func (a *API) WorkComments(ctx context.Context, kind string, id, offset int64) (json.RawMessage, error) {
	seg, idKey, err := workCommentsEndpoint(kind)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		offset = 0
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf(
		"/ajax/%s/comments/roots?%s=%d&offset=%d&limit=10&lang=zh", seg, idKey, id, offset))
	if err != nil {
		if pixiv.IsBadRequest(err) {
			disabled := true
			return marshalWire(BrowseComments{
				Comments: []BrowseComment{},
				Disabled: &disabled,
			})
		}
		return nil, err
	}
	return marshalWire(parseCommentsRoots(body, offset))
}

// CommentReplies 返回评论回复列表：/ajax/illusts|novels/comments/replies
// （无 limit，同官方 web）。page 从 1 起；next = hasNext ? page+1 : null。
func (a *API) CommentReplies(ctx context.Context, kind, commentID string, page int64) (json.RawMessage, error) {
	var seg string
	switch kind {
	case "illust", "manga":
		seg = "illusts"
	case "novel":
		seg = "novels"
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
	body, err := client.GetJSON(ctx, fmt.Sprintf(
		"/ajax/%s/comments/replies?comment_id=%s&page=%d&lang=zh", seg, commentID, page))
	if err != nil {
		return nil, err
	}
	return marshalWire(parseCommentsReplies(body, page))
}

// PostComment 发表评论 / 回复评论（写操作，需主站 csrf token）。
// authorID 是作品作者的用户 id；parentID 非 nil 即回复目标评论。
func (a *API) PostComment(ctx context.Context, kind string, id, authorID int64, comment string, parentID *string) (json.RawMessage, error) {
	if id <= 0 || authorID <= 0 {
		return nil, clientError("作品或作者 ID 无效")
	}
	text := strings.TrimSpace(comment)
	if text == "" {
		return nil, clientError("评论内容不能为空")
	}
	if utf8.RuneCountInString(text) > CommentMaxChars {
		return nil, clientError("评论内容不能超过 %d 字", CommentMaxChars)
	}
	parent, err := normalizeCommentParent(parentID)
	if err != nil {
		return nil, err
	}
	path, form, err := commentAddRequest(kind, id, authorID, text, parent)
	if err != nil {
		return nil, err
	}
	return a.postCommentForm(ctx, path, form)
}

// PostStampComment 发表官方表情贴图（stamp）评论 / 回复（写操作）。
func (a *API) PostStampComment(ctx context.Context, kind string, id, authorID int64, stampID string, parentID *string) (json.RawMessage, error) {
	if id <= 0 || authorID <= 0 {
		return nil, clientError("作品或作者 ID 无效")
	}
	stamp := strings.TrimSpace(stampID)
	if stamp == "" || !asciiDigits(stamp) {
		return nil, clientError("表情贴图 ID 无效")
	}
	parent, err := normalizeCommentParent(parentID)
	if err != nil {
		return nil, err
	}
	path, form, err := commentStampRequest(kind, id, authorID, stamp, parent)
	if err != nil {
		return nil, err
	}
	return a.postCommentForm(ctx, path, form)
}

// asciiDigits 判定字符串只含 ASCII 数字（空串返回 false）。
func asciiDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// normalizeCommentParent 归一回复目标：给出但空白 → 报错；其余去首尾空白。
func normalizeCommentParent(parentID *string) (*string, error) {
	if parentID == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*parentID)
	if trimmed == "" {
		return nil, clientError("回复目标评论 ID 不能为空")
	}
	return &trimmed, nil
}

// postCommentForm 评论写公共尾部（文本评论 / 表情贴图共用）：
// 带 csrf token 发 form → 解析信封 → PublishedComment；Auth/Client 失败清会话缓存。
func (a *API) postCommentForm(ctx context.Context, path, form string) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	token, err := a.webCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	result, err := a.doPostCommentForm(ctx, client, path, token, form)
	if err != nil {
		if isAuthOrClient(err) {
			a.InvalidateSessionCaches()
		}
		return nil, err
	}
	return marshalWire(result)
}

// doPostCommentForm 执行发评论请求并解析响应（自愈判定由调用方统一处理）。
func (a *API) doPostCommentForm(ctx context.Context, client *pixiv.Client, path, token, form string) (PublishedComment, error) {
	text, err := client.PostForm(ctx, path, &token, form)
	if err != nil {
		return PublishedComment{}, err
	}
	var parsed any
	if err := jsonv2.Unmarshal([]byte(text), &parsed); err != nil {
		return PublishedComment{}, clientError("Pixiv 响应不是有效 JSON: %s", err)
	}
	body, err := extractFormEnvelope(parsed)
	if err != nil {
		return PublishedComment{}, err
	}
	return parsePublishedComment(body)
}

// CommentDelete 删除评论（写操作）。仅供在线写用例发完即删（不留测试垃圾），
// 未暴露 IPC 命令。
func (a *API) CommentDelete(ctx context.Context, kind string, id int64, commentID string) (json.RawMessage, error) {
	if id <= 0 {
		return nil, clientError("作品 ID 无效")
	}
	cid := strings.TrimSpace(commentID)
	if cid == "" {
		return nil, clientError("评论 ID 不能为空")
	}
	path, form, err := commentDeleteRequest(kind, id, cid)
	if err != nil {
		return nil, err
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
		text, err := client.PostForm(ctx, path, &token, form)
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
		return marshalWire(map[string]bool{"deleted": true})
	}()
	if err != nil && isAuthOrClient(err) {
		a.InvalidateSessionCaches()
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
