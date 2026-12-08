package browse

import (
	"fmt"
	"strings"
)

// parseComment 解析单条评论对象（roots / replies 同构）→ BrowseComment。
// id 缺失 → 空串，由 parseCommentList 整条跳过；img 无协议前缀补 https://；
// stampId 可解析时拼官方贴图 URL。
func parseComment(v any) BrowseComment {
	var id string
	switch raw := field(v, "id").(type) {
	case string:
		if raw != "" {
			id = raw
		}
	default:
		if s, ok := jsonNumberString(raw); ok {
			id = s
		}
	}
	var profileImg *string
	if img := strField(v, "img"); img != nil {
		s := *img
		if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
			s = "https://" + s
		}
		profileImg = &s
	}
	var stampURL *string
	if sid, ok := asI64Loose(field(v, "stampId")); ok {
		s := fmt.Sprintf("https://s.pximg.net/common/images/stamp/generated-stamps/%d_s.jpg", sid)
		stampURL = &s
	}
	var hasReplies *bool
	if b, ok := asBoolLoose(field(v, "hasReplies")); ok {
		hasReplies = &b
	}
	return BrowseComment{
		ID:              id,
		UserID:          looseIntOr(field(v, "userId"), 0),
		UserName:        strOrDefault(v, "userName"),
		ProfileImg:      profileImg,
		Content:         strField(v, "comment"),
		StampURL:        stampURL,
		Date:            strField(v, "commentDate"),
		HasReplies:      hasReplies,
		ReplyToUserName: strField(v, "replyToUserName"),
	}
}

// parseCommentList 逐条解析 body.comments（缺 id 的条目跳过；缺失/形状异常 → 空列表）。
func parseCommentList(body any) []BrowseComment {
	arr := jsonArr(field(body, "comments"))
	comments := make([]BrowseComment, 0, len(arr))
	for _, v := range arr {
		c := parseComment(v)
		if c.ID == "" {
			continue
		}
		comments = append(comments, c)
	}
	return comments
}

// hasNextPage 读取翻页信标 hasNext（缺失或不可识别 → false，视为到底）。
func hasNextPage(body any) bool {
	b, ok := asBoolLoose(field(body, "hasNext"))
	return ok && b
}

// parseCommentsRoots roots 响应 → BrowseComments。
// next = hasNext ? offset+len : null（无 total）。
func parseCommentsRoots(body any, offset int64) BrowseComments {
	comments := parseCommentList(body)
	var next *int64
	if hasNextPage(body) {
		n := offset + int64(len(comments))
		next = &n
	}
	return BrowseComments{Comments: nonNilSlice(comments), Next: next}
}

// parseCommentsReplies replies 响应 → BrowseComments。next = hasNext ? page+1 : null。
func parseCommentsReplies(body any, page int64) BrowseComments {
	comments := parseCommentList(body)
	var next *int64
	if hasNextPage(body) {
		n := page + 1
		next = &n
	}
	return BrowseComments{Comments: nonNilSlice(comments), Next: next}
}
