package browse

import (
	"context"
	"strconv"
	"testing"
)

// TestFollowLatestValidation 覆盖端点内联 kind/mode 白名单（客户端未装配也应先拒绝）。
func TestFollowLatestValidation(t *testing.T) {
	a := New(nil, nil)
	ctx := context.Background()
	for _, tc := range []struct{ kind, mode string }{
		{"video", "all"},
		{"illust", "x"},
		{"novel", "safe!"},
	} {
		if _, err := a.FollowLatest(ctx, tc.kind, tc.mode, 1); err == nil {
			t.Errorf("非法 kind/mode %q/%q 应报错", tc.kind, tc.mode)
		}
	}
}

// TestParseStreetFlattensKinds 覆盖 street contents 按 kind 展平与非作品卡组跳过。
func TestParseStreetFlattensKinds(t *testing.T) {
	body := browseFixture(t, `{
		"contents": [
			{"kind": "illust", "thumbnails": [
				{"id": "1", "type": "illust", "title": "A"},
				{"id": "2", "type": "manga", "title": "B"}
			]},
			{"kind": "novel", "thumbnails": [{"id": "3", "type": "novel", "title": "C", "textCount": 100}]},
			{"kind": "collection", "thumbnails": [{"id": "4"}]},
			{"kind": "illust", "pickup": {"type": "comment"}, "thumbnails": []}
		]
	}`)
	list := parseStreet(body)
	assertBrowseIDs(t, "street", browseItemIDs(list.Items), []int64{1, 2, 3})
	if list.Items[2].Kind != "novel" {
		t.Errorf("novel 卡组 kind = %q", list.Items[2].Kind)
	}
	assertBrowseInt(t, "text_length", list.Items[2].TextLength, 100)
}

// TestParseStreetMissingContents 覆盖 contents 缺失/空数组。
func TestParseStreetMissingContents(t *testing.T) {
	for _, raw := range []string{`{}`, `{"contents":[]}`} {
		list := parseStreet(browseFixture(t, raw))
		if len(list.Items) != 0 {
			t.Errorf("%s 应输出空列表，实际 %d 条", raw, len(list.Items))
		}
	}
}

// TestParseDiscoverMapsIDsInOrder 覆盖 recommendedIllusts 顺序与缺项跳过。
func TestParseDiscoverMapsIDsInOrder(t *testing.T) {
	body := browseFixture(t, `{
		"recommendedIllusts": [
			{"illustId": "7", "recommendScore": 1},
			{"illustId": 8},
			{"illustId": "bad"},
			{"recommendScore": 2}
		],
		"thumbnails": {"illust": [
			{"id": "8", "illustType": 0, "title": "B"},
			{"id": "7", "illustType": 0, "title": "A"}
		]}
	}`)
	list := parseDiscover(body)
	assertBrowseIDs(t, "discover", browseItemIDs(list.Items), []int64{7, 8})
}

// TestParseFollowLatestPaginationSemantics 覆盖 isLastPage 三态与 60 条估算。
func TestParseFollowLatestPaginationSemantics(t *testing.T) {
	thumbs := make([]any, 60)
	ids := make([]any, 60)
	for i := range 60 {
		thumbs[i] = map[string]any{"id": strconv.Itoa(i), "title": "t" + strconv.Itoa(i)}
		ids[i] = strconv.Itoa(i)
	}
	mk := func(isLast any, include bool) any {
		page := map[string]any{"ids": ids}
		if include {
			page["isLastPage"] = isLast
		}
		return map[string]any{
			"page":       page,
			"thumbnails": map[string]any{"novel": thumbs},
		}
	}
	last := parseFollowLatest(mk(true, true), "novel", 3)
	if last.NextPage != nil || last.IsLastPage == nil || !*last.IsLastPage {
		t.Errorf("isLastPage=true 应为末页: next=%v last=%v", last.NextPage, last.IsLastPage)
	}
	more := parseFollowLatest(mk(false, true), "novel", 3)
	assertBrowseInt(t, "next_page", more.NextPage, 4)
	if more.IsLastPage == nil || *more.IsLastPage {
		t.Error("isLastPage=false 应为非末页")
	}
	guessed := parseFollowLatest(mk(nil, false), "novel", 1)
	assertBrowseInt(t, "next_page(估算)", guessed.NextPage, 2)
}

// TestParseFollowLatestNovelIndex 覆盖 novel 频道查 thumbnails.novel。
func TestParseFollowLatestNovelIndex(t *testing.T) {
	body := browseFixture(t, `{
		"page": {"ids": [5], "isLastPage": true},
		"thumbnails": {
			"illust": [{"id": "5", "illustType": 0, "title": "插画5"}],
			"novel": [{"id": "5", "type": "novel", "title": "小说5"}]
		}
	}`)
	list := parseFollowLatest(body, "novel", 1)
	if len(list.Items) != 1 || list.Items[0].Title != "小说5" {
		t.Errorf("novel 应查 thumbnails.novel，实际 %+v", list.Items)
	}
}
