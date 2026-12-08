package browse

import (
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"
)

// bwTestJSON 把 JSON 文本解析为通用树（encoding/json/v2，与客户端一致）。
func bwTestJSON(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := jsonv2.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("测试 JSON 解析失败: %v\n%s", err, raw)
	}
	return v
}

func TestParseDetailMetadataNestedTagsAndCounts(t *testing.T) {
	illust := bwTestJSON(t, `{
		"illustId": "42", "illustType": 1,
		"tags": {"authorId": "9", "tags": [{"tag": "BanG Dream!"}, {"tag": "中文"}]},
		"illustComment": "第一行<br>第二行",
		"likeCount": 0, "bookmarkCount": 1234, "viewCount": 56789
	}`)
	item, _ := parseIllustDetail(illust)
	if got, want := item.Tags, []string{"BanG Dream!", "中文"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("illust 详情标签 = %v, want %v", got, want)
	}
	if item.LikeCount == nil || *item.LikeCount != 0 {
		t.Fatalf("点赞零值必须保留: %v", item.LikeCount)
	}
	if item.BookmarkCount == nil || *item.BookmarkCount != 1234 {
		t.Fatalf("收藏数 = %v", item.BookmarkCount)
	}
	if item.ViewCount == nil || *item.ViewCount != 56789 {
		t.Fatalf("浏览数 = %v", item.ViewCount)
	}
	if item.Description == nil || *item.Description != "第一行<br>第二行" {
		t.Fatalf("illust 描述 = %v", item.Description)
	}

	novel := bwTestJSON(t, `{
		"id": "42",
		"tags": {"authorId": "9", "tags": [{"tag": "SF"}]},
		"description": "第一行<br>第二行",
		"likeCount": 0, "bookmarkCount": 1234, "viewCount": 56789
	}`)
	nitem, _ := parseNovelDetail(novel)
	if got, want := nitem.Tags, []string{"SF"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("novel 详情标签 = %v, want %v", got, want)
	}
	if nitem.LikeCount == nil || *nitem.LikeCount != 0 {
		t.Fatalf("novel 点赞零值必须保留: %v", nitem.LikeCount)
	}
	if nitem.Description == nil || *nitem.Description != "第一行<br>第二行" {
		t.Fatalf("novel 描述 = %v", nitem.Description)
	}
}

func TestParseIllustDetailFields(t *testing.T) {
	body := bwTestJSON(t, `{
		"illustId": "9000021",
		"illustTitle": "標題",
		"illustComment": "说明 <strong>html</strong>",
		"illustType": 2,
		"pageCount": 4,
		"createDate": "2026-09-28T15:06:28+09:00",
		"userId": "28640", "userName": "作者",
		"urls": {"regular": "https://i.pximg.net/img-master/p0_master1200.jpg"},
		"width": 4093, "height": 2894,
		"viewCount": 111, "likeCount": 22, "bookmarkCount": 33,
		"bookmarkData": {"id": "abc"},
		"xRestrict": 0,
		"tags": [{"tag": "風景"}, {"tag": "空"}],
		"seriesNavData": {"seriesId": 55, "title": "系列", "order": 3}
	}`)
	item, series := parseIllustDetail(body)
	if item.ID != 9000021 {
		t.Fatalf("id = %d", item.ID)
	}
	if item.Kind != "ugoira" {
		t.Fatalf("kind = %q", item.Kind)
	}
	if item.Cover == nil || *item.Cover != "https://i.pximg.net/img-master/p0_master1200.jpg" {
		t.Fatalf("cover = %v", item.Cover)
	}
	if item.Bookmarked == nil || !*item.Bookmarked {
		t.Fatalf("bookmarkData 非空即已收藏: %v", item.Bookmarked)
	}
	if got, want := item.Tags, []string{"風景", "空"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if item.BookmarkCount == nil || *item.BookmarkCount != 33 {
		t.Fatalf("bookmark_count = %v", item.BookmarkCount)
	}
	if series == nil {
		t.Fatalf("系列缺失")
	}
	if series.ID != 55 || series.Title != "系列" || series.Order != 3 {
		t.Fatalf("系列 = %+v", series)
	}
	if series.NextID != nil {
		t.Fatalf("illust 系列不应有 next_id: %v", series.NextID)
	}
	// 匿名访问：bookmarkData 为 null → 未收藏；键缺失 → None（省略字段）。
	anon, _ := parseIllustDetail(bwTestJSON(t, `{"illustId":"1","bookmarkData":null,"illustType":0}`))
	if anon.Bookmarked == nil || *anon.Bookmarked {
		t.Fatalf("bookmarkData=null 应解析为已收藏=false: %v", anon.Bookmarked)
	}
	missing, _ := parseIllustDetail(bwTestJSON(t, `{"illustId":"1"}`))
	if missing.Bookmarked != nil {
		t.Fatalf("bookmarkData 键缺失应省略: %v", missing.Bookmarked)
	}
}

func TestParseDetailSeriesRequiresPositiveID(t *testing.T) {
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":0,"title":"x"}}`)); series != nil {
		t.Fatalf("seriesId=0 → 无系列")
	}
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"title":"无 id"}}`)); series != nil {
		t.Fatalf("seriesId 缺失 → 无系列")
	}
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":"55","title":"数字串"}}`)); series == nil || series.ID != 55 {
		t.Fatalf("数字串 seriesId 仍解析: %+v", series)
	}
	if _, series := parseNovelDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":0,"title":"x"}}`)); series != nil {
		t.Fatalf("novel seriesId=0 → 无系列")
	}
	_, series := parseNovelDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":"55","title":"数字串","next":{"id":"9000013"}}}`))
	if series == nil || series.ID != 55 || series.NextID == nil || *series.NextID != 9000013 {
		t.Fatalf("novel 系列/next.id = %+v", series)
	}
}

func TestParseDetailSeriesOrderUsesOrderField(t *testing.T) {
	nav := `{"seriesId":55,"title":"系列","order":5}`
	for name, parse := range map[string]func(any) (BrowseWorkItem, *BrowseSeriesRef){
		"illust": parseIllustDetail,
		"novel":  parseNovelDetail,
	} {
		_, series := parse(bwTestJSON(t, `{"seriesNavData":`+nav+`}`))
		if series == nil || series.Order != 5 {
			t.Fatalf("%s 取 order: %+v", name, series)
		}
	}
	for name, parse := range map[string]func(any) (BrowseWorkItem, *BrowseSeriesRef){
		"illust": parseIllustDetail,
		"novel":  parseNovelDetail,
	} {
		_, series := parse(bwTestJSON(t, `{"seriesNavData":{"seriesId":55,"title":"系列","order":"18"}}`))
		if series == nil || series.Order != 18 {
			t.Fatalf("%s 数字串 order: %+v", name, series)
		}
	}
	// order 优先于 orderNumber。
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":55,"order":7,"orderNumber":2}}`)); series == nil || series.Order != 7 {
		t.Fatalf("order 应优先: %+v", series)
	}
	// 仅旧名兜底。
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":55,"orderNumber":3}}`)); series == nil || series.Order != 3 {
		t.Fatalf("orderNumber 兜底: %+v", series)
	}
	// 缺话序 → 1；order 键存在但不可解析 → 1（不回退 orderNumber）。
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":55}}`)); series == nil || series.Order != 1 {
		t.Fatalf("缺序回退 1: %+v", series)
	}
	if _, series := parseIllustDetail(bwTestJSON(t, `{"seriesNavData":{"seriesId":55,"order":"x","orderNumber":9}}`)); series == nil || series.Order != 1 {
		t.Fatalf("order 不可解析应回退 1 而非 orderNumber: %+v", series)
	}
}

func TestParseIllustPagesURLsAndFallback(t *testing.T) {
	body := bwTestJSON(t, `[
		{"urls":{"small":"s.jpg","regular":"r.jpg","original":"o.jpg"},"width":800,"height":600},
		{"urls":{"regular":"r2.jpg"},"width":1,"height":1},
		{"urls":{}},
		{}
	]`)
	pages := parseIllustPages(body)
	if len(pages) != 2 {
		t.Fatalf("三档 URL 皆空的页应跳过，len = %d", len(pages))
	}
	if pages[0].Original != "o.jpg" || pages[0].Medium == nil || *pages[0].Medium != "r.jpg" ||
		pages[0].Small == nil || *pages[0].Small != "s.jpg" {
		t.Fatalf("第一页档位 = %+v", pages[0])
	}
	if pages[1].Original != "r2.jpg" || pages[1].Small != nil {
		t.Fatalf("original 缺失应回退 regular: %+v", pages[1])
	}
	if pages := parseIllustPages(bwTestJSON(t, `{}`)); len(pages) != 0 {
		t.Fatalf("非数组响应应为空: %v", pages)
	}
}

func TestParseUgoiraFramesAndMissingSrc(t *testing.T) {
	u := parseUgoira(bwTestJSON(t, `{
		"src":"https://i.pximg.net/img-zip-ugoira/x_ugoira600x600.zip",
		"originalSrc":"https://i.pximg.net/x_ugoira1920x1080.zip",
		"mime_type":"image/jpeg",
		"frames":[{"file":"000000.jpg","delay":65},{"file":"000001.jpg","delay":10},{"file":"bad"}]
	}`))
	if u == nil {
		t.Fatalf("ugoira 应解析成功")
	}
	if u.Src != "https://i.pximg.net/img-zip-ugoira/x_ugoira600x600.zip" {
		t.Fatalf("src = %q", u.Src)
	}
	if len(u.Frames) != 2 {
		t.Fatalf("缺 file/delay 的帧应跳过，len = %d", len(u.Frames))
	}
	if u.Frames[0].File != "000000.jpg" || u.Frames[0].Delay != 65 {
		t.Fatalf("frame = %+v", u.Frames[0])
	}
	if parseUgoira(bwTestJSON(t, `{"frames":[]}`)) != nil {
		t.Fatalf("缺 src → nil（降级封面帧）")
	}
}

func TestParseNovelDetailFields(t *testing.T) {
	body := bwTestJSON(t, `{
		"id":"9000012",
		"title":"相対性理論",
		"content":"第一章[newpage]第二章",
		"description":"<p>简介</p>",
		"coverUrl":"https://i.pximg.net/novel-cover.jpg",
		"userId":"28640","userName":"作者",
		"pageCount":2,
		"tags":[{"tag":"SF"}],
		"seriesNavData":{"seriesType":"novel","seriesId":1093870,"title":"系列","order":2,
			"next":{"id":"9000013","title":"下一话"}},
		"characterCount":12345,
		"readingTime":1500,
		"bookmarkCount":66,
		"xRestrict":0,
		"createDate":"2026-07-21T00:00:00+09:00"
	}`)
	item, series := parseNovelDetail(body)
	if item.ID != 9000012 || item.Kind != "novel" {
		t.Fatalf("item = %+v", item)
	}
	if item.Cover == nil || *item.Cover != "https://i.pximg.net/novel-cover.jpg" {
		t.Fatalf("cover = %v", item.Cover)
	}
	if item.TextLength == nil || *item.TextLength != 12345 {
		t.Fatalf("text_length = %v", item.TextLength)
	}
	if item.ReadingTime == nil || *item.ReadingTime != 1500 {
		t.Fatalf("reading_time = %v", item.ReadingTime)
	}
	if item.BookmarkCount == nil || *item.BookmarkCount != 66 {
		t.Fatalf("bookmark_count = %v", item.BookmarkCount)
	}
	if series == nil || series.ID != 1093870 || series.Order != 2 {
		t.Fatalf("series = %+v", series)
	}
	if series.NextID == nil || *series.NextID != 9000013 {
		t.Fatalf("next_id = %v", series.NextID)
	}
	if _, series := parseNovelDetail(bwTestJSON(t, `{"id":"1","content":"c"}`)); series != nil {
		t.Fatalf("无系列应为 nil")
	}
}

func TestParseNovelEmbeddedImagesPrefersDisplayTier(t *testing.T) {
	images := parseNovelEmbeddedImages(bwTestJSON(t, `{
		"textEmbeddedImages":{
			"25163259":{"novelImageId":"25163259","urls":{
				"1200x1200":"https://i.pximg.net/c/1200x1200/a.jpg",
				"480mw":"https://i.pximg.net/c/480x960/a.jpg",
				"original":"https://i.pximg.net/novel-cover-original/a.jpg"}},
			"25163261":{"urls":{"original":"https://i.pximg.net/orig/b.jpg"}},
			"25163263":{"urls":{"480mw":"https://i.pximg.net/c/480x960/c.jpg"}},
			"25163264":{"novelImageId":"25163264"},
			"25163266":{"urls":{}}
		}
	}`))
	if len(images) != 3 {
		t.Fatalf("无可用 URL 的条目应跳过，len = %d", len(images))
	}
	if images["25163259"] != "https://i.pximg.net/c/1200x1200/a.jpg" ||
		images["25163261"] != "https://i.pximg.net/orig/b.jpg" ||
		images["25163263"] != "https://i.pximg.net/c/480x960/c.jpg" {
		t.Fatalf("档位回退错误: %v", images)
	}
	if _, exists := images["25163264"]; exists {
		t.Fatalf("缺 urls 的条目不应出现")
	}
	if images := parseNovelEmbeddedImages(bwTestJSON(t, `{"id":"1"}`)); len(images) != 0 {
		t.Fatalf("缺字段应为空表: %v", images)
	}
	if images := parseNovelEmbeddedImages(bwTestJSON(t, `{"textEmbeddedImages":[]}`)); len(images) != 0 {
		t.Fatalf("非对象应为空表: %v", images)
	}
}

func TestParseRelatedAcceptsIllustsAndNovelsKeys(t *testing.T) {
	illusts := bwTestJSON(t, `{"illusts":[
		{"id":"1","illustType":0,"title":"A"},
		{"title":"缺 id 跳过"}
	],"nextIds":["2","3"]}`)
	items := parseRelated(illusts, "illust")
	if len(items) != 1 || items[0].ID != 1 {
		t.Fatalf("illust 推荐 = %+v", items)
	}
	novels := bwTestJSON(t, `{"novels":[{"id":"9","type":"novel","title":"N"}]}`)
	items = parseRelated(novels, "novel")
	if len(items) != 1 || items[0].Kind != "novel" {
		t.Fatalf("novel 推荐 = %+v", items)
	}
	if items := parseRelated(bwTestJSON(t, `{}`), "illust"); len(items) != 0 {
		t.Fatalf("缺推荐数组应为空: %v", items)
	}
	// illusts 键存在但非数组 → 不回退 novels（键存在性语义）。
	presence := bwTestJSON(t, `{"illusts":"junk","novels":[{"id":"9","type":"novel"}]}`)
	if items := parseRelated(presence, "novel"); len(items) != 0 {
		t.Fatalf("illusts 非数组不应回退 novels: %v", items)
	}
}

func TestMarshalDetailWireShape(t *testing.T) {
	raw, err := marshalWire(BrowseIllustDetail{
		DetailKind: "illust",
		Item:       BrowseWorkItem{},
		Pages:      []BrowseIllustPage{},
		Ugoira:     nil,
		Series:     nil,
	})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if _, exists := m["bookmarkState"]; exists {
		t.Fatalf("未收藏应省略 bookmarkState: %s", raw)
	}
	if m["ugoira"] != nil {
		t.Fatalf("ugoira 应序列化为 null: %s", raw)
	}
	pages, ok := m["pages"].([]any)
	if !ok || len(pages) != 0 {
		t.Fatalf("pages 应为 []: %s", raw)
	}
	if m["detail_kind"] != "illust" {
		t.Fatalf("detail_kind = %v", m["detail_kind"])
	}

	state := &BrowseBookmarkState{BookmarkID: "3", Restrict: 1}
	raw, err = marshalWire(BrowseIllustDetail{
		DetailKind:    "illust",
		Pages:         []BrowseIllustPage{},
		BookmarkState: state,
	})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	m = map[string]any{}
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	stateMap, ok := m["bookmarkState"].(map[string]any)
	if !ok || stateMap["bookmarkId"] != "3" || stateMap["restrict"] != float64(1) {
		t.Fatalf("bookmarkState = %v（wire 名必须为 camelCase）", m["bookmarkState"])
	}

	raw, err = marshalWire(BrowseNovelDetail{
		DetailKind:     "novel",
		EmbeddedImages: map[string]string{},
	})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	m = map[string]any{}
	if err := jsonv2.Unmarshal(raw, &m); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	imgs, ok := m["embedded_images"].(map[string]any)
	if !ok || len(imgs) != 0 {
		t.Fatalf("空内嵌图应序列化为 {}: %s", raw)
	}
}
