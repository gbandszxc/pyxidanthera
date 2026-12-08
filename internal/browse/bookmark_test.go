package browse

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseBookmarkDataThreeStates(t *testing.T) {
	if parseBookmarkData(nil) != nil {
		t.Fatalf("null 应为未收藏")
	}
	if parseBookmarkData(bwTestJSON(t, `{}`)) != nil {
		t.Fatalf("缺 id 应为未收藏")
	}
	if parseBookmarkData(bwTestJSON(t, `{"id":""}`)) != nil {
		t.Fatalf("空 id 应为未收藏")
	}
	s := parseBookmarkData(bwTestJSON(t, `{"id":"31000000001","private":false}`))
	if s == nil || s.BookmarkID != "31000000001" || s.Restrict != 0 {
		t.Fatalf("公开收藏 = %+v", s)
	}
	s = parseBookmarkData(bwTestJSON(t, `{"id":"31000000002","private":true}`))
	if s == nil || s.Restrict != 1 {
		t.Fatalf("非公开收藏 = %+v", s)
	}
	// 小说实测数字 id → 统一 String 化。
	s = parseBookmarkData(bwTestJSON(t, `{"id":3100000001,"private":true}`))
	if s == nil || s.BookmarkID != "3100000001" || s.Restrict != 1 {
		t.Fatalf("数字 id = %+v", s)
	}
	if s := parseBookmarkData(bwTestJSON(t, `{"id":"1","private":"true"}`)); s == nil || s.Restrict != 1 {
		t.Fatalf("字符串 private=true = %+v", s)
	}
	if s := parseBookmarkData(bwTestJSON(t, `{"id":"1","private":"false"}`)); s == nil || s.Restrict != 0 {
		t.Fatalf("字符串 private=false = %+v", s)
	}
}

func TestParseBookmarkListTotalAndNextSemantics(t *testing.T) {
	work := func(id int64, bid string, private bool) string {
		return fmt.Sprintf(`{"id":"%d","illustType":0,"title":"t%d","userId":"10","userName":"甲",
			"bookmarkData":{"id":%s,"private":%t}}`, id, id, bid, private)
	}
	body := bwTestJSON(t, `{"works":[`+work(1, `"100"`, false)+`,`+work(2, `200`, true)+`],"total":545}`)
	list := parseBookmarkList(body, "illust", 0, 48)
	if list.Total == nil || *list.Total != 545 || len(list.Items) != 2 {
		t.Fatalf("list = %+v", list)
	}
	if list.Items[0].BookmarkID == nil || *list.Items[0].BookmarkID != "100" ||
		list.Items[0].BookmarkRestrict == nil || *list.Items[0].BookmarkRestrict != 0 {
		t.Fatalf("首项收藏态 = %+v", list.Items[0])
	}
	if list.Items[1].BookmarkID == nil || *list.Items[1].BookmarkID != "200" ||
		list.Items[1].BookmarkRestrict == nil || *list.Items[1].BookmarkRestrict != 1 {
		t.Fatalf("数字 id 应字符串化 = %+v", list.Items[1])
	}
	if list.Next != nil {
		t.Fatalf("未满页应到底: %v", list.Next)
	}

	var works []string
	for i := int64(0); i < 48; i++ {
		works = append(works, work(i, fmt.Sprintf(`"%d"`, 1000+i), false))
	}
	full := bwTestJSON(t, `{"works":[`+strings.Join(works, ",")+`],"total":100}`)
	list = parseBookmarkList(full, "illust", 0, 48)
	if list.Next == nil || *list.Next != 48 {
		t.Fatalf("满页 next = %v", list.Next)
	}
	list = parseBookmarkList(full, "illust", 96, 48)
	if list.Next != nil {
		t.Fatalf("96+48 >= total=100 应到底")
	}
	noTotal := bwTestJSON(t, `{"works":[`+strings.Join(works, ",")+`]}`)
	list = parseBookmarkList(noTotal, "illust", 48, 48)
	if list.Next == nil || *list.Next != 96 {
		t.Fatalf("total 缺失按满页推进 = %v", list.Next)
	}

	empty := parseBookmarkList(bwTestJSON(t, `{"works":[],"total":0}`), "novel", 0, 30)
	if len(empty.Items) != 0 || empty.Total == nil || *empty.Total != 0 || empty.Next != nil {
		t.Fatalf("空 works = %+v", empty)
	}
	missing := parseBookmarkList(bwTestJSON(t, `{}`), "novel", 0, 30)
	if len(missing.Items) != 0 || missing.Total != nil || missing.Next != nil {
		t.Fatalf("缺 works = %+v", missing)
	}
	nullData := parseBookmarkList(bwTestJSON(t, `{"works":[{"id":"1","bookmarkData":null}],"total":1}`), "illust", 0, 48)
	if len(nullData.Items) != 1 || nullData.Items[0].BookmarkID != nil {
		t.Fatalf("他人列表 bookmarkData=null = %+v", nullData.Items)
	}
}

func TestParseBookmarkTagsGroupsAndEmptyNameKept(t *testing.T) {
	tags := parseBookmarkTags(bwTestJSON(t, `{
		"public":[{"tag":"未分類","cnt":545},{"tag":"風景","cnt":23}],
		"private":[{"tag":"R-18","cnt":24}],
		"tooManyBookmark":false,"tooManyBookmarkTags":false
	}`))
	if len(tags.Public) != 2 || tags.Public[0].Name != "未分類" || tags.Public[0].Count != 545 ||
		tags.Public[1].Name != "風景" || tags.Public[1].Count != 23 {
		t.Fatalf("public = %+v", tags.Public)
	}
	if len(tags.Private) != 1 || tags.Private[0].Name != "R-18" || tags.Private[0].Count != 24 {
		t.Fatalf("private = %+v", tags.Private)
	}
	tags = parseBookmarkTags(bwTestJSON(t, `{"public":[{"tag":"","cnt":3}],"private":[]}`))
	if tags.Public[0].Name != "" || tags.Public[0].Count != 3 || len(tags.Private) != 0 {
		t.Fatalf("空 tag 名应保留 = %+v", tags)
	}
	tags = parseBookmarkTags(bwTestJSON(t, `{}`))
	if tags.Public == nil || tags.Private == nil {
		t.Fatalf("缺键应为 [] 而非 nil: %+v", tags)
	}
	tags = parseBookmarkTags(bwTestJSON(t, `{"public":[{"cnt":9},{"tag":"x"}]}`))
	if len(tags.Public) != 1 || tags.Public[0].Count != 0 {
		t.Fatalf("缺 tag 名条目应跳过、cnt 缺失为 0: %+v", tags.Public)
	}
}

func TestParseBookmarkAddIDBothResponseShapes(t *testing.T) {
	if id, err := parseBookmarkAddID(bwTestJSON(t, `{"last_bookmark_id":"31000000001","stacc_status_id":null}`)); err != nil || id != "31000000001" {
		t.Fatalf("插画对象形态 = %q %v", id, err)
	}
	if id, err := parseBookmarkAddID(bwTestJSON(t, `"3100000001"`)); err != nil || id != "3100000001" {
		t.Fatalf("小说字符串形态 = %q %v", id, err)
	}
	if id, err := parseBookmarkAddID(bwTestJSON(t, `{"last_bookmark_id":123}`)); err != nil || id != "123" {
		t.Fatalf("数字形态 = %q %v", id, err)
	}
	for _, raw := range []string{`{}`, `""`, `null`} {
		if _, err := parseBookmarkAddID(bwTestJSON(t, raw)); err == nil {
			t.Fatalf("空/缺失 id 应失败: %s", raw)
		}
	}
}

func TestBookmarkRequestEncodingAndForms(t *testing.T) {
	if got := bookmarkListPath(9000099, "novel", "show", nil, 0, 30); got !=
		"/ajax/user/9000099/novels/bookmarks?tag=&offset=0&limit=30&rest=show&order=desc&mode=all&lang=zh" {
		t.Fatalf("列表路径 = %q", got)
	}
	if got := bookmarkListPath(1, "illust", "hide", new("東方 Project"), 48, 48); got !=
		"/ajax/user/1/illusts/bookmarks?tag=%E6%9D%B1%E6%96%B9%20Project&offset=48&limit=48&rest=hide&order=desc&mode=all&lang=zh" {
		t.Fatalf("tag 编码路径 = %q", got)
	}
	if got := illustDeleteForm("31000000001"); got != "bookmark_id=31000000001" {
		t.Fatalf("插画删除 form = %q", got)
	}
	if got := novelDeleteForm("abc123def", "3100000001"); got !=
		"tt=abc123def&p=1&untagged=0&rest=show&book_id%5B%5D=3100000001&del=1" {
		t.Fatalf("小说删除 form = %q", got)
	}
	if got := percentEncode("a b&c=1"); got != "a%20b%26c%3D1" {
		t.Fatalf("percent encode = %q", got)
	}
	if got := percentEncode("AZaz09-_.~"); got != "AZaz09-_.~" {
		t.Fatalf("unreserved 应原样 = %q", got)
	}
}

func TestBookmarkWireFieldNamesCamelCase(t *testing.T) {
	item := BrowseWorkItem{
		BookmarkID:       new("2"),
		BookmarkRestrict: new(int64(1)),
	}
	raw, err := marshalWire(item)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if m["bookmarkId"] != "2" || m["bookmarkRestrict"] != float64(1) {
		t.Fatalf("收藏扩展字段 wire 名必须为 camelCase: %s", raw)
	}
	state := &BrowseBookmarkState{BookmarkID: "3", Restrict: 1}
	raw, err = marshalWire(state)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	m = map[string]any{}
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if m["bookmarkId"] != "3" || m["restrict"] != float64(1) {
		t.Fatalf("bookmarkState wire = %s", raw)
	}
}

func TestParseNovelDetailBookmarkStateNumericID(t *testing.T) {
	body := bwTestJSON(t, `{
		"id":"9000012","title":"t","content":"c",
		"bookmarkData":{"id":3100000001,"private":true}
	}`)
	item, _ := parseNovelDetail(body)
	if item.Bookmarked != nil {
		t.Fatalf("novel 详情 item 不应填 bookmarked（现状）: %v", item.Bookmarked)
	}
	state := parseBookmarkData(field(body, "bookmarkData"))
	if state == nil || state.BookmarkID != "3100000001" || state.Restrict != 1 {
		t.Fatalf("bookmarkState = %+v", state)
	}
}

func TestBookmarkValidation(t *testing.T) {
	a := New(nil, nil)
	ctx := context.Background()
	if _, err := a.BookmarkList(ctx, "manga", "show", nil, 0, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "不支持的收藏类型: manga") {
		t.Fatalf("kind 校验: %v", err)
	}
	if _, err := a.BookmarkList(ctx, "illust", "bogus", nil, 0, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "不支持的可见范围: bogus") {
		t.Fatalf("rest 校验: %v", err)
	}
	if _, err := a.BookmarkList(ctx, "illust", "hide", nil, 0, nil, new(int64(42))); err == nil ||
		!strings.Contains(err.Error(), "他人收藏仅支持 rest=show") {
		t.Fatalf("他人私密收藏前置拒绝: %v", err)
	}
	if _, err := a.BookmarkList(ctx, "illust", "show", nil, 0, nil, nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("合法参数应进入装配错误: %v", err)
	}
	if _, err := a.BookmarkTags(ctx, "manga"); err == nil ||
		!strings.Contains(err.Error(), "不支持的收藏类型: manga") {
		t.Fatalf("tags kind 校验: %v", err)
	}
	if _, err := a.BookmarkAdd(ctx, "illust", 1, 2, nil); err == nil ||
		!strings.Contains(err.Error(), "restrict 只能是 0（公开）或 1（非公开）: 2") {
		t.Fatalf("restrict 校验: %v", err)
	}
	if _, err := a.BookmarkAdd(ctx, "manga", 1, 0, nil); err == nil ||
		!strings.Contains(err.Error(), "不支持的收藏类型: manga") {
		t.Fatalf("add kind 校验: %v", err)
	}
	if _, err := a.BookmarkRemove(ctx, "illust", 1, "   "); err == nil ||
		!strings.Contains(err.Error(), "收藏 ID 不能为空") {
		t.Fatalf("空 bookmarkId: %v", err)
	}
}
