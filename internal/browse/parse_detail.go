package browse

// parseIllustDetail 解析 /ajax/illust/{id} body → (item, series)。
// 字段级容错对齐 Rust parse_illust_detail：缺字段兜底零值/空值，id 缺失为 0。
func parseIllustDetail(body any) (BrowseWorkItem, *BrowseSeriesRef) {
	id := looseIntOr(field(body, "illustId"), 0)
	kind := "illust"
	if n, ok := asI64Loose(field(body, "illustType")); ok {
		switch n {
		case 1:
			kind = "manga"
		case 2:
			kind = "ugoira"
		}
	}
	// /ajax/illust/{id} 响应无作者头像字段；cover 取 urls.regular（契约指定）。
	var cover *string
	if s, ok := jsonPointer(body, "/urls/regular").(string); ok && s != "" {
		cover = &s
	}
	// bookmarkData 非空（非 null）即当前用户已收藏；键缺失则省略该字段。
	var bookmarked *bool
	if raw, exists := jsonObj(body)["bookmarkData"]; exists {
		v := raw != nil
		bookmarked = &v
	}
	item := BrowseWorkItem{
		ID:            id,
		Kind:          kind,
		Title:         titleField(body, id),
		AuthorID:      looseIntOr(field(body, "userId"), 0),
		AuthorName:    strOrDefault(body, "userName"),
		Cover:         cover,
		PageCount:     looseIntOr(field(body, "pageCount"), 1),
		XRestrict:     looseIntPtr(field(body, "xRestrict")),
		Tags:          parseTags(field(body, "tags")),
		CreateDate:    strField(body, "createDate"),
		Description:   strField(body, "illustComment"),
		Width:         looseIntPtr(field(body, "width")),
		Height:        looseIntPtr(field(body, "height")),
		ViewCount:     looseIntPtr(field(body, "viewCount")),
		LikeCount:     looseIntPtr(field(body, "likeCount")),
		BookmarkCount: looseIntPtr(field(body, "bookmarkCount")),
		Bookmarked:    bookmarked,
		SeriesID:      looseIntPtr(jsonPointer(body, "/seriesNavData/seriesId")),
		SeriesTitle:   stringValueOrNil(jsonPointer(body, "/seriesNavData/title")),
	}
	return item, parseSeriesNav(field(body, "seriesNavData"), false)
}

// parseSeriesNav 解析 seriesNavData → 系列入口。seriesId 缺失/非数字/≤0 → nil
// （不产出假入口）；话序取 order（兼容早期调研误记的 orderNumber，缺省 1）。
func parseSeriesNav(nav any, withNext bool) *BrowseSeriesRef {
	if jsonObj(nav) == nil {
		return nil
	}
	sid, ok := asI64Loose(field(nav, "seriesId"))
	if !ok || sid <= 0 {
		return nil
	}
	ref := &BrowseSeriesRef{
		ID:    sid,
		Title: strOrDefault(nav, "title"),
		Order: seriesOrder(nav),
	}
	if withNext {
		ref.NextID = looseIntPtr(jsonPointer(nav, "/next/id"))
	}
	return ref
}

// seriesOrder 取当前话序：真实字段 order 优先；仅当 order 键不存在时才看
// orderNumber（与 Rust `get("order").or_else(get("orderNumber"))` 的键存在性
// 语义一致；值不可解析时一律回退 1）。
func seriesOrder(nav any) int64 {
	obj := jsonObj(nav)
	if obj == nil {
		return 1
	}
	for _, key := range []string{"order", "orderNumber"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if n, ok := asI64Loose(raw); ok {
			return n
		}
		return 1
	}
	return 1
}

// stringValueOrNil 取字符串值（接受空串，不做非空过滤）。
func stringValueOrNil(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

// parseIllustPages 解析 /ajax/illust/{id}/pages 数组 → 每页 URL 档位。
// original 缺失时回退 regular/small；三档皆空跳过该页。
func parseIllustPages(body any) []BrowseIllustPage {
	arr := jsonArr(body)
	pages := make([]BrowseIllustPage, 0, len(arr))
	for _, p := range arr {
		urlAt := func(seg string) *string {
			if s, ok := jsonPointer(p, "/urls/"+seg).(string); ok && s != "" {
				return &s
			}
			return nil
		}
		original := urlAt("original")
		if original == nil {
			original = urlAt("regular")
		}
		if original == nil {
			original = urlAt("small")
		}
		if original == nil {
			continue
		}
		pages = append(pages, BrowseIllustPage{
			Small:    urlAt("small"),
			Medium:   urlAt("regular"),
			Original: *original,
			Width:    looseIntPtr(field(p, "width")),
			Height:   looseIntPtr(field(p, "height")),
		})
	}
	return pages
}

// parseUgoira 解析 /ajax/illust/{id}/ugoira_meta → src + frames。
// src 缺失 → nil（V1 动图降级为封面帧展示）；缺 file/delay 的帧跳过。
func parseUgoira(body any) *BrowseUgoira {
	src := strField(body, "src")
	if src == nil {
		return nil
	}
	frames := make([]BrowseUgoiraFrame, 0)
	for _, f := range jsonArr(field(body, "frames")) {
		file := strField(f, "file")
		delay, ok := asI64Loose(field(f, "delay"))
		if file == nil || !ok {
			continue
		}
		frames = append(frames, BrowseUgoiraFrame{File: *file, Delay: delay})
	}
	return &BrowseUgoira{Src: *src, Frames: nonNilSlice(frames)}
}

// novelImageTiers 是正文内嵌图档位偏好：1200x1200 足够正文宽度且明显小于原图。
var novelImageTiers = []string{"1200x1200", "original", "480mw", "240mw", "128x128"}

// parseNovelEmbeddedImages 解析 `textEmbeddedImages` → 图片 id → pximg URL。
// 无任何可用 URL 的条目跳过；无内嵌图返回空表（序列化为 {}）。
func parseNovelEmbeddedImages(body any) map[string]string {
	images := make(map[string]string)
	table := jsonObj(field(body, "textEmbeddedImages"))
	if table == nil {
		return images
	}
	for id, entry := range table {
		urls := field(entry, "urls")
		var url string
		found := false
		for _, tier := range novelImageTiers {
			if s := strField(urls, tier); s != nil {
				url = *s
				found = true
				break
			}
		}
		if !found {
			continue
		}
		images[id] = url
	}
	return images
}

// parseNovelDetail 解析 /ajax/novel/{id} body → (item, series)。
func parseNovelDetail(body any) (BrowseWorkItem, *BrowseSeriesRef) {
	id := looseIntOr(field(body, "id"), 0)
	item := BrowseWorkItem{
		ID:            id,
		Kind:          "novel",
		Title:         titleField(body, id),
		AuthorID:      looseIntOr(field(body, "userId"), 0),
		AuthorName:    strOrDefault(body, "userName"),
		Cover:         strField(body, "coverUrl"),
		PageCount:     looseIntOr(field(body, "pageCount"), 1),
		XRestrict:     looseIntPtr(field(body, "xRestrict")),
		Tags:          parseTags(field(body, "tags")),
		CreateDate:    strField(body, "createDate"),
		Description:   strField(body, "description"),
		TextLength:    looseIntPtr(field(body, "characterCount")),
		LikeCount:     looseIntPtr(field(body, "likeCount")),
		ViewCount:     looseIntPtr(field(body, "viewCount")),
		BookmarkCount: looseIntPtr(field(body, "bookmarkCount")),
		ReadingTime:   looseIntPtr(field(body, "readingTime")),
		SeriesID:      looseIntPtr(jsonPointer(body, "/seriesNavData/seriesId")),
		SeriesTitle:   stringValueOrNil(jsonPointer(body, "/seriesNavData/title")),
	}
	return item, parseSeriesNav(field(body, "seriesNavData"), true)
}

// parseRelated 解析 /ajax/illust|novel/{id}/recommend/init body → items。
// 推荐数组在 illusts（illust 端点）或 novels（novel 端点），条目为完整缩略对象。
// 注意或回退按「键存在性」：illusts 键存在但非数组时不再看 novels（与 Rust
// `get("illusts").or_else(|| get("novels"))` 一致）。
func parseRelated(body any, fallbackKind string) []BrowseWorkItem {
	raw, exists := jsonObj(body)["illusts"]
	if !exists {
		raw = jsonObj(body)["novels"]
	}
	arr := jsonArr(raw)
	items := make([]BrowseWorkItem, 0, len(arr))
	for _, v := range arr {
		if item := parseWorkThumb(v, fallbackKind); item != nil {
			items = append(items, *item)
		}
	}
	return items
}
