package browse

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

func TestParseCommentMapsFieldsAndCompletesImgProtocol(t *testing.T) {
	c := parseComment(bwTestJSON(t, `{
		"id":"194911294","userId":"28640","userName":"画师",
		"img":"i.pximg.net/userprofile/x.jpg","comment":"こんにちは",
		"commentDate":"2026-10-01 08:15","hasReplies":true
	}`))
	if c.ID != "194911294" || c.UserID != 28640 || c.UserName != "画师" {
		t.Fatalf("comment = %+v", c)
	}
	if c.ProfileImg == nil || *c.ProfileImg != "https://i.pximg.net/userprofile/x.jpg" {
		t.Fatalf("无协议前缀应补 https://: %v", c.ProfileImg)
	}
	if c.Content == nil || *c.Content != "こんにちは" || c.Date == nil || *c.Date != "2026-10-01 08:15" {
		t.Fatalf("正文/日期 = %+v", c)
	}
	if c.HasReplies == nil || !*c.HasReplies {
		t.Fatalf("has_replies = %v", c.HasReplies)
	}
	if c.StampURL != nil || c.ReplyToUserName != nil {
		t.Fatalf("roots 条目不应有贴图/被回复者: %+v", c)
	}
}

func TestParseCommentStampAndHasRepliesForms(t *testing.T) {
	c := parseComment(bwTestJSON(t, `{
		"id":"195000001","userId":"1","userName":"甲",
		"img":"https://i.pximg.net/a.jpg","comment":"","stampId":"636",
		"hasReplies":"true","replyToUserName":"乙"
	}`))
	if c.Content != nil {
		t.Fatalf("空正文应省略: %v", c.Content)
	}
	if c.StampURL == nil || *c.StampURL != "https://s.pximg.net/common/images/stamp/generated-stamps/636_s.jpg" {
		t.Fatalf("stamp_url = %v", c.StampURL)
	}
	if c.HasReplies == nil || !*c.HasReplies || c.ReplyToUserName == nil || *c.ReplyToUserName != "乙" {
		t.Fatalf("字符串 hasReplies/被回复者 = %+v", c)
	}
	if c.ProfileImg == nil || *c.ProfileImg != "https://i.pximg.net/a.jpg" {
		t.Fatalf("已带协议不应重复补前缀: %v", c.ProfileImg)
	}
	// hasReplies 两形态 + 缺失。
	if c := parseComment(bwTestJSON(t, `{"id":"1","hasReplies":false}`)); c.HasReplies == nil || *c.HasReplies {
		t.Fatalf("bool false = %v", c.HasReplies)
	}
	if c := parseComment(bwTestJSON(t, `{"id":"1","hasReplies":"false"}`)); c.HasReplies == nil || *c.HasReplies {
		t.Fatalf("字符串 false = %v", c.HasReplies)
	}
	if c := parseComment(bwTestJSON(t, `{"id":"1"}`)); c.HasReplies != nil {
		t.Fatalf("缺失应为 nil: %v", c.HasReplies)
	}
	// stampId 空/非数字 → 不拼 URL。
	if c := parseComment(bwTestJSON(t, `{"id":"2","stampId":""}`)); c.StampURL != nil {
		t.Fatalf("空 stampId 不应拼 URL: %v", c.StampURL)
	}
}

func TestParseCommentToleratesMissingFields(t *testing.T) {
	c := parseComment(bwTestJSON(t, `{"id":"9","userId":"abc","img":""}`))
	if c.UserID != 0 || c.ProfileImg != nil || c.Content != nil || c.Date != nil {
		t.Fatalf("缺字段容错 = %+v", c)
	}
	list := parseCommentList(bwTestJSON(t, `{"comments":[{"userName":"无 id"},{"id":7},{"id":"1"}]}`))
	if len(list) != 2 || list[0].ID != "7" || list[1].ID != "1" {
		t.Fatalf("缺 id 条目跳过/数字 id 字符串化 = %+v", list)
	}
	if list := parseCommentList(bwTestJSON(t, `{}`)); len(list) != 0 {
		t.Fatalf("comments 缺失应为空: %v", list)
	}
	if list := parseCommentList(bwTestJSON(t, `{"comments":"junk"}`)); len(list) != 0 {
		t.Fatalf("comments 非数组应为空: %v", list)
	}
}

func TestParseCommentsNextCursorSemantics(t *testing.T) {
	mk := func(hasNext string) any {
		return bwTestJSON(t, `{"comments":[{"id":"1"},{"id":"2"}],"hasNext":`+hasNext+`}`)
	}
	r := parseCommentsRoots(mk("true"), 10)
	if len(r.Comments) != 2 || r.Next == nil || *r.Next != 12 || r.Disabled != nil {
		t.Fatalf("roots hasNext → offset+len: %+v", r)
	}
	r = parseCommentsRoots(mk("false"), 0)
	if r.Next != nil {
		t.Fatalf("roots hasNext=false 应到底")
	}
	rr := parseCommentsReplies(mk(`"true"`), 3)
	if rr.Next == nil || *rr.Next != 4 {
		t.Fatalf("replies 游标 = %v", rr.Next)
	}
	rr = parseCommentsReplies(mk("false"), 3)
	if rr.Next != nil {
		t.Fatalf("replies hasNext=false 应到底")
	}
	if r := parseCommentsRoots(bwTestJSON(t, `{"comments":[{"id":"1"}]}`), 5); r.Next != nil {
		t.Fatalf("hasNext 缺失应视为到底")
	}
}

func TestCommentAddRequestShapesAndEncoding(t *testing.T) {
	path, form, err := commentAddRequest("illust", 150446397, 117482194, "a&b=c 好", nil)
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	if path != "/rpc/post_comment.php" {
		t.Fatalf("path = %q", path)
	}
	if want := "type=comment&illust_id=150446397&author_user_id=117482194&comment=a%26b%3Dc%20%E5%A5%BD"; form != want {
		t.Fatalf("form = %q, want %q", form, want)
	}
	path, form, err = commentAddRequest("manga", 1, 2, "hi", nil)
	if err != nil || path != "/rpc/post_comment.php" ||
		form != "type=comment&illust_id=1&author_user_id=2&comment=hi" {
		t.Fatalf("漫画应同走 illust 端点: %q %q %v", path, form, err)
	}
	path, form, err = commentAddRequest("novel", 9, 8, "hi", new("235373194"))
	if err != nil || path != "/novel/rpc/post_comment.php" ||
		form != "type=comment&novel_id=9&author_user_id=8&comment=hi&parent_id=235373194" {
		t.Fatalf("小说回复 form = %q %q %v", path, form, err)
	}
	if _, _, err := commentAddRequest("ugoira", 1, 2, "x", nil); err == nil {
		t.Fatalf("kind 白名单之外应在构造阶段拒绝")
	}
}

func TestCommentStampRequestShapesAndReply(t *testing.T) {
	path, form, err := commentStampRequest("illust", 150446397, 117482194, "301", nil)
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	if path != "/rpc/post_comment.php" ||
		form != "type=stamp&illust_id=150446397&author_user_id=117482194&stamp_id=301" {
		t.Fatalf("stamp form = %q %q", path, form)
	}
	path, form, err = commentStampRequest("novel", 9, 8, "410", new("235373194"))
	if err != nil || path != "/novel/rpc/post_comment.php" ||
		form != "type=stamp&novel_id=9&author_user_id=8&stamp_id=410&parent_id=235373194" {
		t.Fatalf("小说贴图回复 = %q %q %v", path, form, err)
	}
	if _, _, err := commentStampRequest("ugoira", 1, 2, "301", nil); err == nil {
		t.Fatalf("kind 白名单之外应在构造阶段拒绝")
	}
}

func TestCommentDeleteRequestShapes(t *testing.T) {
	path, form, err := commentDeleteRequest("illust", 150446397, "235373194")
	if err != nil || path != "/rpc_delete_comment.php" || form != "i_id=150446397&del_id=235373194" {
		t.Fatalf("delete = %q %q %v", path, form, err)
	}
	path, _, err = commentDeleteRequest("novel", 1, "2")
	if err != nil || path != "/novel/rpc_delete_comment.php" {
		t.Fatalf("小说删除端点 = %q %v", path, err)
	}
	if _, _, err := commentDeleteRequest("ugoira", 1, "2"); err == nil {
		t.Fatalf("kind 白名单之外应在构造阶段拒绝")
	}
}

func TestParsePublishedCommentReadsBodyAndRequiresID(t *testing.T) {
	posted, err := parsePublishedComment(bwTestJSON(t, `{
		"comment_id":"235373194","comment":"接口测试","user_id":"117482194",
		"user_name":"wllmsb","stamp_id":null,"parent_id":null
	}`))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if posted.CommentID != "235373194" || posted.UserID != 117482194 || posted.UserName != "wllmsb" {
		t.Fatalf("published = %+v", posted)
	}
	if posted.ParentID != nil || posted.StampID != nil {
		t.Fatalf("null 可选字段应省略: %+v", posted)
	}
	raw, err := marshalWire(posted)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if _, exists := m["parent_id"]; exists {
		t.Fatalf("根评论不应出现 parent_id: %s", raw)
	}
	if _, exists := m["stamp_id"]; exists {
		t.Fatalf("文本评论不应出现 stamp_id: %s", raw)
	}
	reply, err := parsePublishedComment(bwTestJSON(t, `{"comment_id":7,"parent_id":"235373194"}`))
	if err != nil || reply.CommentID != "7" || reply.ParentID == nil || *reply.ParentID != "235373194" {
		t.Fatalf("数字 id 回复 = %+v %v", reply, err)
	}
	stamped, err := parsePublishedComment(bwTestJSON(t, `{"comment_id":"8","user_id":"117482194","user_name":"wllmsb","stamp_id":"301"}`))
	if err != nil || stamped.StampID == nil || *stamped.StampID != "301" {
		t.Fatalf("贴图评论 = %+v %v", stamped, err)
	}
	if _, err := parsePublishedComment(bwTestJSON(t, `{"user_name":"x"}`)); err == nil {
		t.Fatalf("缺 comment_id 必须失败")
	}
	if _, err := parsePublishedComment(bwTestJSON(t, `{"comment_id":""}`)); err == nil {
		t.Fatalf("空 comment_id 必须失败")
	}
}

func TestCommentsClosedEnvelopeAndBadRequestGate(t *testing.T) {
	disabled := true
	raw, err := marshalWire(BrowseComments{Comments: []BrowseComment{}, Disabled: &disabled})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if m["disabled"] != true {
		t.Fatalf("关闭信封 disabled = %v", m["disabled"])
	}
	if _, exists := m["next"]; exists {
		t.Fatalf("关闭信封不应有 next: %s", raw)
	}
	if comments, ok := m["comments"].([]any); !ok || len(comments) != 0 {
		t.Fatalf("关闭信封 comments 应为 []: %s", raw)
	}

	normal, err := marshalWire(parseCommentsRoots(bwTestJSON(t, `{"comments":[]}`), 0))
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	m = map[string]any{}
	if err := jsonv2.Unmarshal(normal, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if _, exists := m["disabled"]; exists {
		t.Fatalf("正常信封不应出现 disabled: %s", normal)
	}

	// 400 判定只认 classifyStatus 的 "HTTP 400" 文案；API error 与其他状态码不触发。
	for kind := pixiv.KindAuth; kind <= pixiv.KindNetwork; kind++ {
		for status := 400; status < 600; status++ {
			err := &pixiv.PixivError{Kind: kind, Detail: fmt.Sprintf("HTTP %d", status)}
			want := kind == pixiv.KindClient && status == 400
			if pixiv.IsBadRequest(err) != want || pixiv.IsBadRequest(fmt.Errorf("读取评论: %w", err)) != want {
				t.Errorf("错误类型 %d，状态 %d，关闭判定应为 %v", kind, status, want)
			}
		}
	}
	if pixiv.IsBadRequest(&pixiv.PixivError{Kind: pixiv.KindClient, Detail: "API error: 不正确的请求。"}) {
		t.Fatalf("API error 信封不应识别为 HTTP 400")
	}
	if pixiv.IsBadRequest(pixiv.ErrNotFound) {
		t.Fatalf("NotFound 不应识别")
	}
}

func TestPostCommentValidation(t *testing.T) {
	a := New(nil, nil)
	ctx := context.Background()
	cases := []struct {
		name     string
		kind     string
		id       int64
		authorID int64
		comment  string
		parent   *string
		want     string
	}{
		{"作品 id 无效", "illust", 0, 1, "x", nil, "作品或作者 ID 无效"},
		{"作者 id 无效", "illust", 1, 0, "x", nil, "作品或作者 ID 无效"},
		{"空评论", "illust", 1, 2, "   ", nil, "评论内容不能为空"},
		{"超长评论", "illust", 1, 2, strings.Repeat("あ", CommentMaxChars+1), nil, "评论内容不能超过 140 字"},
		{"空白回复目标", "illust", 1, 2, "x", new("  "), "回复目标评论 ID 不能为空"},
		{"非法作品类型", "ugoira", 1, 2, "x", nil, "不支持的作品类型: ugoira"},
	}
	for _, tc := range cases {
		_, err := a.PostComment(ctx, tc.kind, tc.id, tc.authorID, tc.comment, tc.parent)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want 含 %q", tc.name, err, tc.want)
		}
	}
	// 恰好 140 字通过校验，继续请求时因未装配客户端失败。
	_, err := a.PostComment(ctx, "illust", 1, 2, strings.Repeat("あ", CommentMaxChars), nil)
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("140 字应通过校验（进入装配错误）: %v", err)
	}
}

func TestPostStampCommentValidation(t *testing.T) {
	a := New(nil, nil)
	ctx := context.Background()
	for _, stamp := range []string{"", "abc", "30 1", "-1"} {
		if _, err := a.PostStampComment(ctx, "illust", 1, 2, stamp, nil); err == nil ||
			!strings.Contains(err.Error(), "表情贴图 ID 无效") {
			t.Fatalf("stamp %q: err = %v", stamp, err)
		}
	}
	if _, err := a.PostStampComment(ctx, "illust", 1, 2, "301", new("  ")); err == nil ||
		!strings.Contains(err.Error(), "回复目标评论 ID 不能为空") {
		t.Fatalf("空白回复目标: %v", err)
	}
	if _, err := a.PostStampComment(ctx, "ugoira", 1, 2, "301", nil); err == nil ||
		!strings.Contains(err.Error(), "不支持的作品类型: ugoira") {
		t.Fatalf("非法作品类型: %v", err)
	}
	if _, err := a.PostStampComment(ctx, "illust", 1, 2, "301", nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("合法贴图评论应进入装配错误: %v", err)
	}
}
