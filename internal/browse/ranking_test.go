package browse

import "testing"

// TestNormalizeYMDForms 覆盖三种实测日期形态与非法值原样返回。
func TestNormalizeYMDForms(t *testing.T) {
	cases := map[string]string{
		"20260930":   "20260930",
		"2026-09-30": "20260930",
		"2026年9月30日": "20260930",
		"2026-9-3":   "20260903",
		"":           "",
		"本周":         "本周",
		"2026-13-01": "2026-13-01",
	}
	for raw, want := range cases {
		if got := normalizeYMD(raw); got != want {
			t.Errorf("normalizeYMD(%q) = %q, 期望 %q", raw, got, want)
		}
	}
}

// TestValidateRankingModesTable 覆盖两套模式白名单与 date 校验。
func TestValidateRankingModesTable(t *testing.T) {
	for _, kind := range []string{"illust", "manga", "ugoira"} {
		for _, mode := range RankingModesIllust {
			if err := validateRanking(kind, mode); err != nil {
				t.Errorf("%s/%s 应合法: %v", kind, mode, err)
			}
		}
		if err := validateRanking(kind, "male"); err == nil {
			t.Errorf("%s/male 应拒绝", kind)
		}
	}
	for _, mode := range RankingModesNovel {
		if err := validateRanking("novel", mode); err != nil {
			t.Errorf("novel/%s 应合法: %v", mode, err)
		}
	}
	if err := validateRanking("novel", "rookie"); err == nil {
		t.Error("novel/rookie 应拒绝")
	}
	if err := validateRanking("video", "daily"); err == nil {
		t.Error("非法 kind 应拒绝")
	}
	if err := validateRankingDate(nil); err != nil {
		t.Errorf("nil date 应合法: %v", err)
	}
	if err := validateRankingDate(new("20260929")); err != nil {
		t.Errorf("合法 date 被拒: %v", err)
	}
	for _, bad := range []string{"2026-09-29", "2026093", "abcdefgh", ""} {
		if err := validateRankingDate(new(bad)); err == nil {
			t.Errorf("非法 date %q 应报错", bad)
		}
	}
}

// TestParseRankingIllustNextSemantics 覆盖 next 数字/false/缺失三态与日期字段。
func TestParseRankingIllustNextSemantics(t *testing.T) {
	content := browseFixture(t, `{
		"rank": 1, "illust_id": "100", "title": "T", "date": "2026-09-28",
		"tags": ["tag1"], "url": "https://i.pximg.net/t.jpg",
		"illust_type": 0, "illust_page_count": 1,
		"user_id": "7", "user_name": "u", "profile_img": "https://i.pximg.net/p.jpg"
	}`)
	items := make([]any, 50)
	for i := range items {
		items[i] = content
	}
	body := map[string]any{
		"contents": items, "rank_total": 500, "next": 2,
		"date": "20260929", "prev_date": "20260928", "next_date": "20260930",
	}
	r := parseRankingIllust(body, 1)
	assertBrowseInt(t, "next_page", r.NextPage, 2)
	assertBrowseStr(t, "date", r.Date, "20260929")
	assertBrowseStr(t, "prev_date", r.PrevDate, "20260928")
	assertBrowseStr(t, "next_date", r.NextDate, "20260930")
	assertBrowseInt(t, "rank", r.Items[0].Rank, 1)
	if r.Items[0].AuthorName != "u" || len(r.Items[0].Tags) != 1 || r.Items[0].Tags[0] != "tag1" {
		t.Errorf("条目字段 = %+v", r.Items[0])
	}
	r = parseRankingIllust(map[string]any{"contents": items, "next": false}, 2)
	if r.NextPage != nil {
		t.Errorf("next=false 应无下一页，实际 %d", *r.NextPage)
	}
	r = parseRankingIllust(map[string]any{"contents": items}, 1)
	assertBrowseInt(t, "next_page(估算)", r.NextPage, 2)
}

// TestParseRankingIllustReadsR18Flag 覆盖 illust_content_type.sexual 优先级与 is_masked 忽略。
func TestParseRankingIllustReadsR18Flag(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		entry := map[string]any{
			"rank": 1, "illust_id": "100", "title": "T", "date": "2026-09-28",
			"tags": []any{"tag1"}, "url": "https://i.pximg.net/t.jpg",
			"illust_type": 0, "illust_page_count": 1,
			"user_id": "7", "user_name": "u", "profile_img": "https://i.pximg.net/p.jpg",
		}
		for k, v := range extra {
			entry[k] = v
		}
		return entry
	}
	firstX := func(content map[string]any) *int64 {
		return parseRankingIllust(map[string]any{"contents": []any{content}}, 1).Items[0].XRestrict
	}
	assertBrowseInt(t, "sexual=1", firstX(base(map[string]any{"illust_content_type": map[string]any{"sexual": 1}})), 1)
	assertBrowseInt(t, "sexual=2", firstX(base(map[string]any{"illust_content_type": map[string]any{"sexual": 2}})), 2)
	assertBrowseInt(t, "sexual=0", firstX(base(map[string]any{"illust_content_type": map[string]any{"sexual": 0}})), 0)
	assertBrowseInt(t, "sexual 优先", firstX(base(map[string]any{
		"illust_content_type": map[string]any{"sexual": 2}, "x_restrict": 0,
	})), 2)
	assertBrowseInt(t, "顶层兜底", firstX(base(map[string]any{"x_restrict": 1})), 1)
	if firstX(base(nil)) != nil {
		t.Error("两者都缺应为空")
	}
	if firstX(base(map[string]any{"illust_content_type": []any{}})) != nil {
		t.Error("ugoira 空数组形态应为空")
	}
	assertBrowseInt(t, "is_masked 不参与", firstX(base(map[string]any{
		"illust_content_type": map[string]any{"sexual": 0}, "is_masked": true,
	})), 0)
	if firstX(base(map[string]any{"is_masked": true})) != nil {
		t.Error("仅 is_masked 不应判为 R-18")
	}
}

// TestParseRankingNovelShapeAndLastPage 覆盖 novel 平铺结构字段与 50 条分页估算。
func TestParseRankingNovelShapeAndLastPage(t *testing.T) {
	entry := map[string]any{
		"rank": 1, "id": "9000012", "title": "小说", "create_date": "2026-09-01",
		"user_id": "5", "user_name": "作者", "profile_img": "https://i.pximg.net/p.jpg",
		"x_restrict": 1, "tag_a": []any{"ファンタジー"}, "url": "https://i.pximg.net/c.jpg",
		"series_id": 0, "character_count": 3200, "bookmark_count": 88,
	}
	full := make([]any, 50)
	for i := range full {
		full[i] = entry
	}
	r := parseRankingNovel(map[string]any{"display_a": map[string]any{"rank_a": full}, "date": "20260929"}, 1)
	if len(r.Items) != 50 {
		t.Fatalf("items = %d", len(r.Items))
	}
	assertBrowseInt(t, "next_page", r.NextPage, 2)
	assertBrowseStr(t, "date", r.Date, "20260929")
	if r.PrevDate != nil || r.NextDate != nil {
		t.Error("novel 榜无 prev/next date")
	}
	first := r.Items[0]
	if first.Kind != "novel" {
		t.Errorf("kind = %q", first.Kind)
	}
	assertBrowseInt(t, "rank", first.Rank, 1)
	assertBrowseInt(t, "x_restrict", first.XRestrict, 1)
	assertBrowseInt(t, "text_length", first.TextLength, 3200)
	assertBrowseInt(t, "bookmark_count", first.BookmarkCount, 88)
	if first.SeriesID != nil {
		t.Error("series_id=0 应视为无系列")
	}
	r = parseRankingNovel(map[string]any{"display_a": map[string]any{"rank_a": []any{entry}}, "date": "20260929"}, 7)
	if r.NextPage != nil {
		t.Errorf("不足 50 条应末页，实际 %d", *r.NextPage)
	}
}

// TestParseRankingEmptyOrMissingContents 覆盖缺 contents/display_a 的空列表。
func TestParseRankingEmptyOrMissingContents(t *testing.T) {
	r := parseRankingIllust(browseFixture(t, `{}`), 1)
	if len(r.Items) != 0 || r.NextPage != nil {
		t.Errorf("illust 空 body = %+v", r)
	}
	r = parseRankingNovel(browseFixture(t, `{"display_a": {}}`), 1)
	if len(r.Items) != 0 {
		t.Errorf("novel 空 display_a = %+v", r)
	}
	wire := BrowseWire(t, r)
	for _, key := range []string{"date", "prev_date", "next_date", "next_page"} {
		if _, ok := wire[key]; !ok {
			t.Errorf("Rust Option 无 skip，%s 必须序列化为 null", key)
		}
	}
	if items, ok := wire["items"].([]any); !ok || len(items) != 0 {
		t.Errorf("items 应恒为 []，实际 %v", wire["items"])
	}
}

// TestParseRankingDatesNormalizedToYYYMMDD 覆盖日文展示串与短横线日期归一。
func TestParseRankingDatesNormalizedToYYYMMDD(t *testing.T) {
	r := parseRankingNovel(browseFixture(t, `{"display_a":{"rank_a":[]},"date":"2026年9月30日"}`), 1)
	assertBrowseStr(t, "date", r.Date, "20260930")
	r = parseRankingIllust(browseFixture(t, `{"contents": [], "date": "20260930", "prev_date": "2026-09-29"}`), 1)
	assertBrowseStr(t, "date", r.Date, "20260930")
	assertBrowseStr(t, "prev_date", r.PrevDate, "20260929")
}
