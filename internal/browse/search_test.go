package browse

import (
	"strings"
	"testing"
	"unicode"
)

// TestSanitizeSearchWordRules 覆盖 `?`/`#`/控制字符剥离、trim、空与超长。
func TestSanitizeSearchWordRules(t *testing.T) {
	if got, err := sanitizeSearchWord("  東方 Project "); err != nil || got != "東方 Project" {
		t.Errorf("trim 结果 = %q,%v", got, err)
	}
	if got, err := sanitizeSearchWord("a?b#c"); err != nil || got != "abc" {
		t.Errorf("剥离保留字符 = %q,%v", got, err)
	}
	if got, err := sanitizeSearchWord("a\r\nb"); err != nil || got != "ab" {
		t.Errorf("剥离控制字符 = %q,%v", got, err)
	}
	for _, raw := range []string{"   ", "?#"} {
		if _, err := sanitizeSearchWord(raw); err == nil {
			t.Errorf("%q 清空后应报错", raw)
		}
	}
	if _, err := sanitizeSearchWord(strings.Repeat("あ", 201)); err == nil {
		t.Error("201 字应报超长")
	}
	if _, err := sanitizeSearchWord(strings.Repeat("あ", 200)); err != nil {
		t.Errorf("200 字应合法: %v", err)
	}
}

// TestSearchPathBuildsArtworksAndNovels 覆盖路径参数顺序、默认值与白名单。
func TestSearchPathBuildsArtworksAndNovels(t *testing.T) {
	path, err := searchPath("illust", "東方", new("date"), new("r18"), new("s_tag"), nil, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "/ajax/search/artworks/%E6%9D%B1%E6%96%B9?order=date&mode=r18&s_mode=s_tag&type=illust&ai_type=0&p=2&lang=zh"
	if path != want {
		t.Errorf("artworks 路径 = %q, 期望 %q", path, want)
	}
	path, err = searchPath("novel", "オリジナル", nil, nil, nil, new("manga"), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = "/ajax/search/novels/%E3%82%AA%E3%83%AA%E3%82%B8%E3%83%8A%E3%83%AB?order=date_d&mode=all&p=1&lang=zh"
	if path != want {
		t.Errorf("novels 路径 = %q, 期望 %q（不带 type/ai_type）", path, want)
	}
	path, err = searchPath("manga", "w", nil, nil, nil, new("ugoira"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "type=ugoira") || !strings.Contains(path, "p=1") {
		t.Errorf("显式 type/页码下限不符: %q", path)
	}
	bad := []struct {
		kind, word                  string
		order, mode, sMode, typeArg *string
	}{
		{"illust", "w", new("bogus"), nil, nil, nil},
		{"illust", "w", nil, new("x"), nil, nil},
		{"illust", "w", nil, nil, new("y"), nil},
		{"illust", "w", nil, nil, nil, new("z")},
		{"video", "w", nil, nil, nil, nil},
		{"illust", "", nil, nil, nil, nil},
	}
	for _, tc := range bad {
		if _, err := searchPath(tc.kind, tc.word, tc.order, tc.mode, tc.sMode, tc.typeArg, 1, nil); err == nil {
			t.Errorf("非法参数应报错: kind=%q order=%v mode=%v sMode=%v type=%v", tc.kind, tc.order, tc.mode, tc.sMode, tc.typeArg)
		}
	}
}

// TestSearchPathPercentEncodesNonASCII 覆盖空格与 `%` 编码、路径全 ASCII。
func TestSearchPathPercentEncodesNonASCII(t *testing.T) {
	path, err := searchPath("illust", "風景 100%", nil, nil, nil, nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, "/ajax/search/artworks/%E9%A2%A8%E6%99%AF%20100%25?") {
		t.Errorf("编码不符: %q", path)
	}
	for _, r := range path {
		if r > unicode.MaxASCII {
			t.Errorf("路径出现非 ASCII 字节: %q", path)
		}
	}
}

// TestSearchPathUsersIRITierFilter 覆盖 users入り 档位拼接、白名单冲突与编码。
func TestSearchPathUsersIRITierFilter(t *testing.T) {
	path, err := searchPath("illust", "東方", new("date_d"), new("all"), new("s_tag"), nil, 1, new("1000"))
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := "/ajax/search/artworks/%E6%9D%B1%E6%96%B9%201000users%E5%85%A5%E3%82%8A?"
	if !strings.HasPrefix(path, wantPrefix) {
		t.Errorf("users入り 拼接前缀不符: %q", path)
	}
	for _, r := range path {
		if r > unicode.MaxASCII {
			t.Errorf("拼接后路径出现非 ASCII 字节: %q", path)
		}
	}
	path, err = searchPath("novel", "オリジナル", nil, nil, nil, nil, 1, new("500"))
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix = "/ajax/search/novels/%E3%82%AA%E3%83%AA%E3%82%B8%E3%83%8A%E3%83%AB%20500users%E5%85%A5%E3%82%8A?"
	if !strings.HasPrefix(path, wantPrefix) {
		t.Errorf("novel users入り 前缀不符: %q", path)
	}
	path, err = searchPath("illust", "東方", nil, nil, nil, nil, 1, nil)
	if err != nil || !strings.HasPrefix(path, "/ajax/search/artworks/%E6%9D%B1%E6%96%B9?") {
		t.Errorf("缺省不拼词不符: %q,%v", path, err)
	}
	for _, level := range UsersIRILevels {
		if _, err := searchPath("illust", "w", nil, nil, nil, nil, 1, new(level)); err != nil {
			t.Errorf("合法档位 %q 被拒: %v", level, err)
		}
	}
	for _, bad := range []string{"300", "50", "", "users入り", "1000users入り", " 1000", "abc"} {
		if _, err := searchPath("illust", "w", nil, nil, nil, nil, 1, new(bad)); err == nil {
			t.Errorf("非法档位 %q 应报错", bad)
		}
	}
	if _, err := searchPath("illust", "w", nil, nil, new("s_tag_full"), nil, 1, new("1000")); err == nil {
		t.Error("s_tag_full 与档位组合应报错")
	}
	for _, sm := range []string{"s_tag", "s_tc"} {
		if _, err := searchPath("illust", "w", nil, nil, new(sm), nil, 1, new("1000")); err != nil {
			t.Errorf("s_mode %q 不应冲突: %v", sm, err)
		}
	}
	if _, err := searchPath("illust", "w", nil, nil, nil, nil, 1, new("1000")); err != nil {
		t.Errorf("s_mode 缺省不应冲突: %v", err)
	}
}

// TestUserSearchPathBuildsAndValidates 覆盖 query 编码、creator 标志与页码下限。
func TestUserSearchPathBuildsAndValidates(t *testing.T) {
	path, err := userSearchPath("Lycoris arts", new("s_usr"), true, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := "/ajax/search/users?nick=Lycoris%20arts&s_mode=s_usr&p=2&i=1&lang=zh"; path != want {
		t.Errorf("用户搜索路径 = %q, 期望 %q", path, want)
	}
	path, err = userSearchPath("lily", nil, false, 1)
	if err != nil || path != "/ajax/search/users?nick=lily&s_mode=s_usr&p=1&i=0&lang=zh" {
		t.Errorf("缺省 s_mode/i 不符: %q,%v", path, err)
	}
	path, err = userSearchPath("莉可丽丝", new("s_usr_full"), true, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "/ajax/search/users?nick=%E8%8E%89%E5%8F%AF%E4%B8%BD%E4%B8%9D&s_mode=s_usr_full&p=1&i=1&lang=zh"; path != want {
		t.Errorf("非 ASCII 编码不符: %q", path)
	}
	if _, err := userSearchPath("w", new("s_tc"), true, 1); err == nil {
		t.Error("白名单外 s_mode 应报错")
	}
	if _, err := userSearchPath("  ", nil, true, 1); err == nil {
		t.Error("空词应报错")
	}
	if _, err := userSearchPath(strings.Repeat("a", 201), nil, true, 1); err == nil {
		t.Error("超长词应报错")
	}
	path, err = userSearchPath("w", nil, true, 0)
	if err != nil || !strings.Contains(path, "p=1") {
		t.Errorf("页码下限 1 不符: %q,%v", path, err)
	}
}

// TestParseSearchArtworksAndNovels 覆盖容器选择、total/lastPage 分页与类型细分。
func TestParseSearchArtworksAndNovels(t *testing.T) {
	artworks := browseFixture(t, `{
		"illustManga": {
			"data": [
				{"id": "1", "illustType": 0, "title": "A", "userId": "2", "userName": "u"},
				{"id": "3", "illustType": 2, "title": "G"}
			],
			"total": 2345, "lastPage": 3
		}
	}`)
	list := parseSearch(artworks, "illust", 2)
	if len(list.Items) != 2 || list.Items[1].Kind != "ugoira" {
		t.Fatalf("artworks items = %+v", list.Items)
	}
	assertBrowseInt(t, "total", list.Total, 2345)
	assertBrowseInt(t, "next_page", list.NextPage, 3)
	if list.IsLastPage == nil || *list.IsLastPage {
		t.Error("p=2 < lastPage=3 应为非末页")
	}
	assertBrowseInt(t, "last_page", list.LastPage, 3)

	novels := browseFixture(t, `{
		"novel": {
			"data": [{"id": "9", "type": "novel", "title": "N", "seriesId": 1, "seriesTitle": "S"}],
			"total": 30, "lastPage": 1
		}
	}`)
	list = parseSearch(novels, "novel", 1)
	assertBrowseInt(t, "total", list.Total, 30)
	if list.NextPage != nil {
		t.Errorf("p=1 >= lastPage=1 应无下一页，实际 %v", *list.NextPage)
	}
	if list.IsLastPage == nil || !*list.IsLastPage {
		t.Error("末页标记应为 true")
	}
	assertBrowseInt(t, "last_page", list.LastPage, 1)
	assertBrowseInt(t, "series_id", list.Items[0].SeriesID, 1)
}

// TestParseSearchMissingContainer 覆盖容器缺失的 fail-closed 空列表。
func TestParseSearchMissingContainer(t *testing.T) {
	list := parseSearch(browseFixture(t, `{}`), "illust", 1)
	if len(list.Items) != 0 || list.Total != nil || list.NextPage != nil || list.LastPage != nil {
		t.Errorf("空 body 结果 = %+v", list)
	}
}

// TestParseSearchPreservesAvailableCounts 覆盖零值保留与缺失不冒充零。
func TestParseSearchPreservesAvailableCounts(t *testing.T) {
	body := browseFixture(t, `{"novel": {"data": [
		{"id": "1", "bookmarkCount": 0},
		{"id": "2", "bookmarkCount": "88", "likeCount": 3, "viewCount": "100"},
		{"id": "3", "bookmarkCount": null}
	]}}`)
	list := parseSearch(body, "novel", 1)
	wire := BrowseWire(t, list)
	items := wire["items"].([]any)
	first := items[0].(map[string]any)
	if first["bookmark_count"] != float64(0) {
		t.Errorf("零值必须保留，实际 %v", first["bookmark_count"])
	}
	if _, ok := first["like_count"]; ok {
		t.Error("缺失值不应出现")
	}
	second := items[1].(map[string]any)
	if second["bookmark_count"] != float64(88) || second["like_count"] != float64(3) || second["view_count"] != float64(100) {
		t.Errorf("字符串数字容错失败: %v", second)
	}
	third := items[2].(map[string]any)
	if _, ok := third["bookmark_count"]; ok {
		t.Error("null 不能冒充零")
	}
}

// TestParseUserSearchMapsUsersWorksPages 覆盖用户/最近作品映射与 total 推导分页。
func TestParseUserSearchMapsUsersWorksPages(t *testing.T) {
	body := userSearchFixture(t)
	list := parseUserSearch(body, 1)
	if len(list.Items) != 2 {
		t.Fatalf("用户数 = %d", len(list.Items))
	}
	first := list.Items[0]
	if first.ID != 11 || first.Name != "Lycoris" || first.PixivID != "lyc0riss" {
		t.Errorf("用户字段 = %+v", first)
	}
	if first.Avatar != "https://i.pximg.net/u/img11" {
		t.Errorf("avatar = %q, 期望 imageBig 优先", first.Avatar)
	}
	if first.Comment == nil || *first.Comment != "self intro" {
		t.Errorf("comment = %v", first.Comment)
	}
	if first.IsFollowed == nil || !*first.IsFollowed {
		t.Error("is_followed 应为 true")
	}
	if len(first.Works) != 3 {
		t.Fatalf("最近作品数 = %d, 期望 3（999 缺索引项应跳过）", len(first.Works))
	}
	if first.Works[0].ID != 101 || first.Works[0].Kind != "illust" {
		t.Errorf("works[0] = %+v", first.Works[0])
	}
	if first.Works[1].Kind != "manga" {
		t.Errorf("illustType=1 应细分为 manga，实际 %q", first.Works[1].Kind)
	}
	if first.Works[2].Kind != "novel" {
		t.Errorf("works[2] kind = %q", first.Works[2].Kind)
	}
	assertBrowseInt(t, "novel 字数", first.Works[2].TextLength, 800)

	wire := BrowseWire(t, list)
	second := wire["items"].([]any)[1].(map[string]any)
	if second["name"] != "22" {
		t.Errorf("空名应回落 id 字符串，实际 %v", second["name"])
	}
	if works, ok := second["works"].([]any); !ok || len(works) != 0 {
		t.Errorf("空 works 恒序列化为 []，实际 %v", second["works"])
	}
	if _, ok := second["comment"]; ok {
		t.Error("空 comment 应视为缺失")
	}
	assertBrowseInt(t, "total", list.Total, 25)
	assertBrowseInt(t, "next_page", list.NextPage, 2)
	if list.IsLastPage == nil || *list.IsLastPage {
		t.Error("p=1/3 应为非末页")
	}
	last := parseUserSearch(body, 3)
	if last.NextPage != nil || last.IsLastPage == nil || !*last.IsLastPage {
		t.Errorf("末页语义不符: next=%v last=%v", last.NextPage, last.IsLastPage)
	}
	empty := parseUserSearch(browseFixture(t, `{"page": {"total": 0}, "users": []}`), 1)
	if len(empty.Items) != 0 {
		t.Errorf("空用户列表 = %d", len(empty.Items))
	}
	assertBrowseInt(t, "total=0", empty.Total, 0)
	if empty.NextPage != nil || empty.IsLastPage == nil || !*empty.IsLastPage {
		t.Error("total=0 应 fail-closed 为末页")
	}
	emptyWire := BrowseWire(t, empty)
	if emptyWire["total"] != float64(0) {
		t.Errorf("total=0 必须保留，实际 %v", emptyWire["total"])
	}
}

// TestParseUserSearchMissingBody 覆盖 users/page 全缺的容错。
func TestParseUserSearchMissingBody(t *testing.T) {
	list := parseUserSearch(browseFixture(t, `{}`), 1)
	if len(list.Items) != 0 || list.Total != nil {
		t.Errorf("空 body 结果 = %+v", list)
	}
	if list.NextPage != nil || list.IsLastPage == nil || !*list.IsLastPage {
		t.Error("total 缺失应 fail-closed 为末页")
	}
}

// TestParseWorkCountsReadsThreeFields 覆盖三字段读取、缺失与字符串数字容错。
func TestParseWorkCountsReadsThreeFields(t *testing.T) {
	counts := parseWorkCounts(browseFixture(t, `{"likeCount": 3033, "bookmarkCount": 4610, "viewCount": 51994}`))
	assertBrowseInt(t, "like_count", counts.LikeCount, 3033)
	assertBrowseInt(t, "bookmark_count", counts.BookmarkCount, 4610)
	assertBrowseInt(t, "view_count", counts.ViewCount, 51994)
	counts = parseWorkCounts(browseFixture(t, `{"bookmarkCount": "88"}`))
	if counts.LikeCount != nil || counts.ViewCount != nil {
		t.Error("缺失字段应为空")
	}
	assertBrowseInt(t, "bookmark_count", counts.BookmarkCount, 88)
	wire := BrowseWire(t, WorkCountsResult{Counts: map[string]WorkCounts{"42": counts}})
	bucket, ok := wire["counts"].(map[string]any)
	if !ok {
		t.Fatalf("counts 线格式 = %v", wire)
	}
	entry, ok := bucket["42"].(map[string]any)
	if !ok || entry["bookmark_count"] != float64(88) {
		t.Errorf("counts 条目 = %v", bucket)
	}
	if _, ok := entry["like_count"]; ok {
		t.Error("缺失计数不应出现")
	}
	empty := BrowseWire(t, WorkCountsResult{Counts: map[string]WorkCounts{}})
	if bucket, ok := empty["counts"].(map[string]any); !ok || len(bucket) != 0 {
		t.Errorf("空 counts 必须序列化为 {}，实际 %v", empty["counts"])
	}
}

// userSearchFixture 是 /ajax/search/users 实机形状夹具（2 用户 + workIds + 索引表）。
func userSearchFixture(t *testing.T) any {
	t.Helper()
	return browseFixture(t, `{
		"page": {
			"userIds": [11, 22],
			"workIds": {
				"11": [
					{"id": "101", "type": "illust", "created_at": "2026-01-01"},
					{"id": "102", "type": "illust", "created_at": "2026-01-02"},
					{"id": "999", "type": "illust", "created_at": "2026-01-03"},
					{"id": "103", "type": "novel", "created_at": "2026-01-04"}
				],
				"22": []
			},
			"total": 25
		},
		"users": [
			{"userId": "11", "name": "Lycoris", "pixivId": "lyc0riss",
			 "image": "https://i.pximg.net/u/img11_s", "imageBig": "https://i.pximg.net/u/img11",
			 "comment": "self intro", "isFollowed": true},
			{"userId": "22", "name": "", "pixivId": "", "image": "", "comment": ""}
		],
		"thumbnails": {
			"illust": [
				{"id": "101", "illustType": 0, "title": "I1", "url": "https://i.pximg.net/t101",
				 "userId": "11", "userName": "Lycoris", "pageCount": 1, "xRestrict": 0},
				{"id": "102", "illustType": 1, "title": "M1", "url": "https://i.pximg.net/t102",
				 "userId": "11", "userName": "Lycoris", "pageCount": 3, "xRestrict": 1}
			],
			"novel": [
				{"id": "103", "type": "novel", "title": "N1", "url": "https://i.pximg.net/t103",
				 "userId": "11", "userName": "Lycoris", "textCount": 800, "bookmarkCount": 7}
			]
		}
	}`)
}
