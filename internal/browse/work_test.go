package browse

import (
	"testing"

	jsonv2 "encoding/json/v2"
)

// browseFixture 把 JSON 字面量解码为 any（与客户端 GetJSON 的树形一致）。
func browseFixture(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := jsonv2.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("测试 JSON 非法: %v", err)
	}
	return v
}

// browseItemIDs 提取列表 id 序列，便于与 Rust Vec 断言对照。
func browseItemIDs(items []BrowseWorkItem) []int64 {
	ids := make([]int64, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

// assertBrowseIDs 断言 id 序列。
func assertBrowseIDs(t *testing.T, label string, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s id 数量 = %d, 期望 %d (%v)", label, len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s id[%d] = %d, 期望 %d", label, i, got[i], want[i])
		}
	}
}

// assertBrowseInt 断言必有的整型指针字段。
func assertBrowseInt(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, 期望 %d", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %d, 期望 %d", label, *got, want)
	}
}

// assertBrowseStr 断言必有的字符串指针字段。
func assertBrowseStr(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, 期望 %q", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %q, 期望 %q", label, *got, want)
	}
}

// TestParseWorkThumbIllustFull 覆盖缩略项全字段与 illustType 细分。
func TestParseWorkThumbIllustFull(t *testing.T) {
	v := browseFixture(t, `{
		"id": "123",
		"illustType": 1,
		"title": "作品名",
		"userId": "456",
		"userName": "画师",
		"profileImageUrl": "https://i.pximg.net/user.png",
		"url": "https://i.pximg.net/c/540x540/x.jpg",
		"pageCount": 3,
		"xRestrict": 1,
		"tags": ["風景", "夕日"],
		"createDate": "2026-09-28T15:06:28+09:00"
	}`)
	item := parseWorkThumb(v, "illust")
	if item == nil {
		t.Fatal("完整缩略项不应跳过")
	}
	if item.ID != 123 || item.Kind != "manga" {
		t.Errorf("id/kind = %d/%q, 期望 123/manga（illustType=1）", item.ID, item.Kind)
	}
	if item.Title != "作品名" || item.AuthorID != 456 || item.AuthorName != "画师" {
		t.Errorf("标题/作者字段不符: %+v", item)
	}
	assertBrowseStr(t, "profile_img", item.ProfileImg, "https://i.pximg.net/user.png")
	assertBrowseStr(t, "cover", item.Cover, "https://i.pximg.net/c/540x540/x.jpg")
	assertBrowseInt(t, "page_count", &item.PageCount, 3)
	assertBrowseInt(t, "x_restrict", item.XRestrict, 1)
	if len(item.Tags) != 2 || item.Tags[0] != "風景" || item.Tags[1] != "夕日" {
		t.Errorf("tags = %v", item.Tags)
	}
	if item.CreateDate == nil {
		t.Error("create_date 不应缺失")
	}
	if item.TextLength != nil {
		t.Error("非 novel 不读字数")
	}
}

// TestParseWorkThumbNovelShape 覆盖 type 字符串、对象形 tags、字数与系列字段。
func TestParseWorkThumbNovelShape(t *testing.T) {
	v := browseFixture(t, `{
		"id": 789,
		"type": "novel",
		"title": "小说",
		"userId": "1",
		"userName": "作者",
		"url": "https://i.pximg.net/novel-cover.jpg",
		"tags": [{"name": "ファンタジー", "translatedName": "奇幻"}],
		"textCount": 4200,
		"seriesId": 1093870,
		"seriesTitle": "系列名"
	}`)
	item := parseWorkThumb(v, "illust")
	if item == nil {
		t.Fatal("不应跳过")
	}
	if item.Kind != "novel" {
		t.Errorf("kind = %q, 期望 novel", item.Kind)
	}
	assertBrowseInt(t, "text_length", item.TextLength, 4200)
	if len(item.Tags) != 1 || item.Tags[0] != "ファンタジー" {
		t.Errorf("对象形 tags 取 name，实际 %v", item.Tags)
	}
	assertBrowseInt(t, "series_id", item.SeriesID, 1093870)
	assertBrowseStr(t, "series_title", item.SeriesTitle, "系列名")
	assertBrowseInt(t, "page_count", &item.PageCount, 1)
}

// TestParseWorkThumbToleratesMissing 覆盖缺 id 跳过与最小条目兜底。
func TestParseWorkThumbToleratesMissing(t *testing.T) {
	if parseWorkThumb(browseFixture(t, `{"title":"x"}`), "illust") != nil {
		t.Error("缺 id 应整条跳过")
	}
	item := parseWorkThumb(browseFixture(t, `{"id":"5","title":""}`), "novel")
	if item == nil {
		t.Fatal("不应跳过")
	}
	if item.Kind != "novel" {
		t.Errorf("无 illustType/type 时应用 fallback，实际 %q", item.Kind)
	}
	if item.Title != "5" {
		t.Errorf("空标题应回退 id 字符串，实际 %q", item.Title)
	}
	if item.AuthorID != 0 || item.Cover != nil || item.Tags != nil {
		t.Errorf("最小条目兜底不符: %+v", item)
	}
}

// TestParseWorkThumbStreetPagesURLs 覆盖 street 缩略项 pages[0].urls 封面档位。
func TestParseWorkThumbStreetPagesURLs(t *testing.T) {
	item := parseWorkThumb(browseFixture(t, `{
		"id": 149279618, "type": "manga", "title": "街卡漫画",
		"userId": "10", "userName": "甲",
		"pages": [{"width": 1200, "height": 800, "urls": {
			"1200x1200_standard": "https://i.pximg.net/c/1200/img-master/big.jpg",
			"540x540": "https://i.pximg.net/c/540x540/img-master/mid.jpg",
			"360x360": "https://i.pximg.net/c/360x360/img-master/small.jpg"
		}}]
	}`), "illust")
	if item == nil {
		t.Fatal("不应跳过")
	}
	assertBrowseStr(t, "cover", item.Cover, "https://i.pximg.net/c/540x540/img-master/mid.jpg")
	only1200 := parseWorkThumb(browseFixture(t, `{
		"id": 1,
		"pages": [{"urls": {"1200x1200_standard": "https://i.pximg.net/big.jpg"}}]
	}`), "illust")
	if only1200 == nil || only1200.Cover == nil {
		t.Error("仅 1200 档时也应取到封面")
	}
}

// TestItemsFromIDsOrderAndMissing 覆盖顺序映射、索引缺项/非法 id 跳过与用户兜底。
func TestItemsFromIDsOrderAndMissing(t *testing.T) {
	body := browseFixture(t, `{
		"thumbnails": {"illust": [
			{"id": "1", "illustType": 0, "title": "A", "userId": "10", "userName": "甲"},
			{"id": "2", "illustType": 0, "title": "B", "userId": "10"},
			{"id": "3", "illustType": 0, "title": "C", "userId": "11"}
		]},
		"users": {
			"10": {"userId": "10", "name": "甲", "imageBig": "https://i.pximg.net/u10_big.png"},
			"11": {"userId": "11", "name": "", "image": "https://i.pximg.net/u11.png"}
		}
	}`)
	index := parseIndex(body, "illust")
	users := usersIndex(body)
	ids := []any{"2", "999", "1", "abc"}
	items := itemsFromIDs(ids, index, users, "illust")
	assertBrowseIDs(t, "items", browseItemIDs(items), []int64{2, 1})
	if items[1].AuthorName != "甲" {
		t.Errorf("users 表兜底作者名失败: %q", items[1].AuthorName)
	}
	assertBrowseStr(t, "profile_img", items[1].ProfileImg, "https://i.pximg.net/u10_big.png")
}

// TestParseTagsMixedShapes 覆盖字符串数组、对象数组（name/tag）与空/非法值。
func TestParseTagsMixedShapes(t *testing.T) {
	if got := parseTags(browseFixture(t, `["a","b"]`)); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("字符串数组 = %v", got)
	}
	got := parseTags(browseFixture(t, `[{"name":"x"},{"name":""},{"other":1},{"tag":"y"}]`))
	if len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Errorf("对象数组 = %v", got)
	}
	if parseTags(browseFixture(t, `[]`)) != nil {
		t.Error("空数组应视为无标签")
	}
	if parseTags(nil) != nil {
		t.Error("nil 应视为无标签")
	}
	if parseTags(browseFixture(t, `"not-array"`)) != nil {
		t.Error("非数组应视为无标签")
	}
	// 详情形 {tags:[...]}
	if got := parseTags(browseFixture(t, `{"tags":[{"tag":"z"}]}`)); len(got) != 1 || got[0] != "z" {
		t.Errorf("详情 tags 容器 = %v", got)
	}
}

// TestKindOfPriorityOrder 覆盖 illustType 数字优先与非法 type 回落。
func TestKindOfPriorityOrder(t *testing.T) {
	cases := []struct {
		raw      string
		fb, want string
	}{
		{`{"illustType":1,"type":"illust"}`, "novel", "manga"},
		{`{"type":"ugoira"}`, "illust", "ugoira"},
		{`{}`, "illust", "illust"},
		{`{"type":"collection"}`, "illust", "illust"},
		{`{"illustType":3,"type":"manga"}`, "illust", "manga"},
	}
	for _, tc := range cases {
		if got := kindOf(browseFixture(t, tc.raw), tc.fb); got != tc.want {
			t.Errorf("kindOf(%s, %q) = %q, 期望 %q", tc.raw, tc.fb, got, tc.want)
		}
	}
}

// TestWorkItemWireCamelCase 覆盖收藏扩展字段的 camelCase 线格式与可选键省略。
func TestWorkItemWireCamelCase(t *testing.T) {
	item := BrowseWorkItem{BookmarkID: new("2"), BookmarkRestrict: new(int64(1))}
	wire := BrowseWire(t, item)
	if wire["bookmarkId"] != "2" || wire["bookmarkRestrict"] != float64(1) {
		t.Errorf("收藏扩展字段线格式 = %v", wire)
	}
	for _, key := range []string{"profile_img", "cover", "x_restrict", "tags", "rank", "description", "bookmarked"} {
		if _, ok := wire[key]; ok {
			t.Errorf("可选字段 %q 缺失时不应出现", key)
		}
	}
	empty := BrowseWire(t, BrowseIllustDetail{DetailKind: "illust", Item: BrowseWorkItem{}, Pages: []BrowseIllustPage{}})
	if _, ok := empty["bookmarkState"]; ok {
		t.Error("未收藏应省略 bookmarkState")
	}
	if empty["ugoira"] != nil || empty["series"] != nil {
		t.Errorf("ugoira/series 无值应为 null: ugoira=%v series=%v", empty["ugoira"], empty["series"])
	}
	state := BrowseWire(t, BrowseBookmarkState{BookmarkID: "3", Restrict: 1})
	if state["bookmarkId"] != "3" || state["restrict"] != float64(1) {
		t.Errorf("bookmarkState 线格式 = %v", state)
	}
}

// TestListFromItemsEmptyWire 覆盖无分页列表的空 items 与非空键省略。
func TestListFromItemsEmptyWire(t *testing.T) {
	wire := BrowseWire(t, listFromItems(nil))
	items, ok := wire["items"].([]any)
	if !ok || len(items) != 0 {
		t.Errorf("空列表 items 应为 []，实际 %v", wire["items"])
	}
	for _, key := range []string{"total", "next_page", "is_last_page", "last_page"} {
		if _, ok := wire[key]; ok {
			t.Errorf("无分页语义时 %q 应省略", key)
		}
	}
}

// BrowseWire 序列化为通用对象，供线格式断言。
func BrowseWire(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := jsonv2.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var out map[string]any
	if err := jsonv2.Unmarshal(raw, &out); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	return out
}
