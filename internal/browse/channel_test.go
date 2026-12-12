package browse

import "testing"

// TestParseChannelAssemblesSections 覆盖四板块、ranking rank、标签板块与热门标签。
func TestParseChannelAssemblesSections(t *testing.T) {
	body := browseFixture(t, `{
		"page": {
			"follow": [1],
			"recommend": {"ids": [2]},
			"ranking": {"items": [{"id": "1", "rank": "1"}, {"id": "3", "rank": "2"}], "date": "20260929"},
			"newPost": [4],
			"recommendByTag": [
				{"tag": "オリジナル", "ids": ["2", "1"], "details": {"2": {"methods": ["by_tag"]}}},
				{"tag": "", "ids": ["1"]},
				{"tag": "孤儿板块", "ids": ["999999"]}
			],
			"trendingTags": [
				{"tag": "オリジナル", "ids": [1, 2], "trendingRate": -4},
				{"tag": "未收录译名", "ids": [3], "trendingRate": 1},
				{"tag": ""}
			]
		},
		"tagTranslation": {
			"オリジナル": {"en": "original", "romaji": "orijinaru", "zh": "原创", "zh_tw": "原創"}
		},
		"thumbnails": {"illust": [
			{"id": "1", "illustType": 0, "title": "A", "userId": "9"},
			{"id": "2", "illustType": 0, "title": "B", "userId": "9"},
			{"id": "3", "illustType": 0, "title": "C", "userId": "9"},
			{"id": "4", "illustType": 0, "title": "D", "userId": "9"}
		]},
		"users": {"9": {"userId": "9", "name": "画师九"}}
	}`)
	ch := parseChannel(body, "illust")
	assertBrowseIDs(t, "follow", browseItemIDs(ch.Follow.Items), []int64{1})
	assertBrowseIDs(t, "recommend", browseItemIDs(ch.Recommend.Items), []int64{2})
	assertBrowseIDs(t, "ranking", browseItemIDs(ch.Ranking.Items), []int64{1, 3})
	assertBrowseInt(t, "ranking[0].rank", ch.Ranking.Items[0].Rank, 1)
	assertBrowseInt(t, "ranking[1].rank", ch.Ranking.Items[1].Rank, 2)
	assertBrowseIDs(t, "new_post", browseItemIDs(ch.NewPost.Items), []int64{4})
	if len(ch.TagSections) != 1 || ch.TagSections[0].Tag != "オリジナル" {
		t.Fatalf("标签板块 = %+v", ch.TagSections)
	}
	assertBrowseIDs(t, "tag_sections[0]", browseItemIDs(ch.TagSections[0].Items), []int64{2, 1})
	assertBrowseStr(t, "ranking_date", ch.RankingDate, "20260929")
	if len(ch.TrendingTags) != 2 || ch.TrendingTags[0].Name != "オリジナル" {
		t.Fatalf("热门标签 = %+v", ch.TrendingTags)
	}
	assertBrowseStr(t, "trending[0].translated", ch.TrendingTags[0].TranslatedName, "原创")
	if ch.TrendingTags[1].TranslatedName != nil {
		t.Error("未收录译名应为空")
	}
	if ch.TrendingTags[0].Count != nil {
		t.Error("响应无 illustCount 源字段，count 应为空")
	}
}

// TestParseChannelNormalizesNovelRankingDate 覆盖 `2026-09-30` → `20260930`。
func TestParseChannelNormalizesNovelRankingDate(t *testing.T) {
	ch := parseChannel(browseFixture(t, `{"page": {"ranking": {"items": [], "date": "2026-09-30"}}}`), "novel")
	assertBrowseStr(t, "ranking_date", ch.RankingDate, "20260930")
}

// TestParseChannelMissingSections 覆盖缺板块输出空列表不报错。
func TestParseChannelMissingSections(t *testing.T) {
	ch := parseChannel(browseFixture(t, `{"thumbnails": {"novel": []}}`), "novel")
	for label, list := range map[string]BrowseList{
		"follow": ch.Follow, "recommend": ch.Recommend, "ranking": ch.Ranking, "new_post": ch.NewPost,
	} {
		if len(list.Items) != 0 {
			t.Errorf("%s 应为空列表", label)
		}
	}
	if len(ch.TagSections) != 0 || len(ch.TrendingTags) != 0 {
		t.Errorf("缺板块应输出空数组: sections=%v tags=%v", ch.TagSections, ch.TrendingTags)
	}
	if ch.RankingDate != nil {
		t.Error("缺日期应为空")
	}
	wire := BrowseWire(t, ch)
	for _, key := range []string{"follow", "recommend", "ranking", "new_post"} {
		list, ok := wire[key].(map[string]any)
		if !ok {
			t.Errorf("%s 应为对象，实际 %v", key, wire[key])
			continue
		}
		if items, ok := list["items"].([]any); !ok || len(items) != 0 {
			t.Errorf("%s.items 应为 []，实际 %v", key, list["items"])
		}
	}
	for _, key := range []string{"tag_sections", "trending_tags"} {
		if arr, ok := wire[key].([]any); !ok || len(arr) != 0 {
			t.Errorf("%s 应为 []，实际 %v", key, wire[key])
		}
	}
	if _, ok := wire["ranking_date"]; ok {
		t.Error("ranking_date 缺失时应省略")
	}
}

// TestParseChannelReadsNovelNewNovelsFallback 覆盖 newPost 缺失回退 newNovels。
func TestParseChannelReadsNovelNewNovelsFallback(t *testing.T) {
	novelOnly := browseFixture(t, `{
		"page": {"newNovels": ["101", "102"]},
		"thumbnails": {"novel": [
			{"id": "101", "title": "新小说甲", "userId": "9"},
			{"id": "102", "title": "新小说乙", "userId": "9"}
		]},
		"users": {"9": {"userId": "9", "name": "小说作者"}}
	}`)
	ch := parseChannel(novelOnly, "novel")
	assertBrowseIDs(t, "new_post", browseItemIDs(ch.NewPost.Items), []int64{101, 102})
	for _, item := range ch.NewPost.Items {
		if item.Kind != "novel" {
			t.Errorf("novel 频道条目 kind = %q", item.Kind)
		}
	}
	both := browseFixture(t, `{
		"page": {"newPost": ["102"], "newNovels": ["101"]},
		"thumbnails": {"novel": [
			{"id": "101", "title": "旧回退", "userId": "9"},
			{"id": "102", "title": "主字段", "userId": "9"}
		]},
		"users": {"9": {"userId": "9", "name": "小说作者"}}
	}`)
	chBoth := parseChannel(both, "novel")
	assertBrowseIDs(t, "new_post(newPost 优先)", browseItemIDs(chBoth.NewPost.Items), []int64{102})
}

// TestChannelPathSelectsServerR18Mode 覆盖 kind 别名、模式与非法值。
func TestChannelPathSelectsServerR18Mode(t *testing.T) {
	all := new("all")
	r18 := new("r18")
	for _, tc := range []struct{ kind, seg string }{
		{"illustration", "illust"},
		{"illust", "illust"},
		{"manga", "manga"},
		{"novel", "novel"},
	} {
		path, err := channelPath(tc.kind, nil)
		if err != nil || path != "/ajax/top/"+tc.seg+"?lang=zh" {
			t.Errorf("channelPath(%q,nil) = %q,%v", tc.kind, path, err)
		}
		allPath, err := channelPath(tc.kind, all)
		if err != nil || allPath != path {
			t.Errorf("channelPath(%q,all) = %q,%v", tc.kind, allPath, err)
		}
		r18Path, err := channelPath(tc.kind, r18)
		if err != nil || r18Path != "/ajax/top/"+tc.seg+"?lang=zh&mode=r18" {
			t.Errorf("channelPath(%q,r18) = %q,%v", tc.kind, r18Path, err)
		}
	}
	for _, mode := range []*string{nil, all, r18} {
		for _, kind := range []string{"video", "", "unknown"} {
			if _, err := channelPath(kind, mode); err == nil {
				t.Errorf("非法频道 %q 应拒绝", kind)
			}
		}
	}
	for _, kind := range []string{"illustration", "illust", "manga", "novel"} {
		for _, mode := range []string{"safe", "R18", "", "all&r=1"} {
			if _, err := channelPath(kind, &mode); err == nil {
				t.Errorf("%s 接受了非法模式 %q", kind, mode)
			}
		}
	}
}
