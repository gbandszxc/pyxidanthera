package browse

// parseWorkThumb 把单个缩略作品对象（索引表条目 / 搜索 data 项 / street 缩略项）
// 解析为 BrowseWorkItem。缺 id 返回 nil（整条跳过），其余字段容错兜底。
func parseWorkThumb(v any, fallbackKind string) *BrowseWorkItem {
	id, ok := asI64Loose(field(v, "id"))
	if !ok {
		return nil
	}
	kind := kindOf(v, fallbackKind)
	isNovel := kind == "novel"
	// 封面兜底链：顶层 url → urls.square/medium（详情）→ pages[0].urls 尺寸键
	// （street 卡片实测无 url/urls）。尺寸键优先 540x540，再任意字符串值。
	var cover *string
	if s := strField(v, "url"); s != nil {
		cover = s
	} else if s := stringAtPointer(v, "/urls/square"); s != nil {
		cover = s
	} else if s := stringAtPointer(v, "/urls/medium"); s != nil {
		cover = s
	} else if urls := jsonPointer(v, "/pages/0/urls"); urls != nil {
		for _, key := range []string{"540x540", "360x360", "1200x1200_standard"} {
			if s, ok := jsonObj(urls)[key].(string); ok {
				cover = &s
				break
			}
		}
		if cover == nil {
			for _, val := range jsonObj(urls) {
				if s, ok := val.(string); ok {
					cover = &s
					break
				}
			}
		}
	}
	var textLength *int64
	if isNovel {
		textLength = firstI64(v, "textCount", "characterCount", "wordCount")
	}
	var createDate *string
	if s := strField(v, "createDate"); s != nil {
		createDate = s
	} else {
		createDate = strField(v, "updateDate")
	}
	bookmarkID, bookmarkRestrict := parseWorkBookmark(v)

	var seriesID *int64
	if sid, ok := asI64Loose(field(v, "seriesId")); ok && sid != 0 {
		seriesID = &sid
	}
	return &BrowseWorkItem{
		ID:               id,
		Kind:             kind,
		Title:            titleField(v, id),
		AuthorID:         looseIntOr(field(v, "userId"), 0),
		AuthorName:       strOrDefault(v, "userName"),
		ProfileImg:       strField(v, "profileImageUrl"),
		Cover:            cover,
		PageCount:        looseIntOr(field(v, "pageCount"), 1),
		XRestrict:        looseIntPtr(field(v, "xRestrict")),
		Tags:             parseTags(field(v, "tags")),
		CreateDate:       createDate,
		TextLength:       textLength,
		SeriesID:         seriesID,
		SeriesTitle:      strField(v, "seriesTitle"),
		Rank:             looseIntPtr(field(v, "rank")),
		LikeCount:        looseIntPtr(field(v, "likeCount")),
		BookmarkCount:    looseIntPtr(field(v, "bookmarkCount")),
		ViewCount:        looseIntPtr(field(v, "viewCount")),
		BookmarkID:       bookmarkID,
		BookmarkRestrict: bookmarkRestrict,
	}
}

// parseWorkCounts 解析详情 body 的三项计数（/ajax/illust/{id} 与 /ajax/novel/{id} 同名）。
func parseWorkCounts(body any) WorkCounts {
	return WorkCounts{
		LikeCount:     looseIntPtr(field(body, "likeCount")),
		BookmarkCount: looseIntPtr(field(body, "bookmarkCount")),
		ViewCount:     looseIntPtr(field(body, "viewCount")),
	}
}

// parseWorkBookmark 从条目自带 bookmarkData 提取当前查看者收藏态；
// null/缺失/id 为空 → 两个 nil（与 parse_bookmark_data 的列表用途一致）。
func parseWorkBookmark(v any) (*string, *int64) {
	data := jsonObj(field(v, "bookmarkData"))
	if data == nil {
		return nil, nil
	}
	var id string
	switch raw := data["id"].(type) {
	case string:
		if raw == "" {
			return nil, nil
		}
		id = raw
	default:
		var ok bool
		id, ok = jsonNumberString(raw)
		if !ok || id == "" {
			return nil, nil
		}
	}
	private, _ := asBoolLoose(data["private"])
	var restrict int64
	if private {
		restrict = 1
	}
	return &id, &restrict
}

// parseIndex 解析 `thumbnails.illust|novel` 索引表：id → 条目（缺 id 的条目跳过）。
func parseIndex(body any, key string) map[int64]any {
	index := make(map[int64]any)
	for _, item := range jsonArr(jsonPointer(body, "/thumbnails/"+key)) {
		if id, ok := asI64Loose(field(item, "id")); ok {
			index[id] = item
		}
	}
	return index
}

// usersIndex 解析频道页 `users` 对象索引表：userId → 用户对象。
func usersIndex(body any) map[int64]any {
	index := make(map[int64]any)
	for key, user := range jsonObj(field(body, "users")) {
		if id, err := parseIntKey(key); err == nil {
			index[id] = user
		}
	}
	return index
}

// usersIndexArray 解析 watch_list 的 `users` 数组形状：userId → 用户对象。
func usersIndexArray(body any) map[int64]any {
	index := make(map[int64]any)
	for _, user := range jsonArr(field(body, "users")) {
		if id, ok := asI64Loose(field(user, "userId")); ok {
			index[id] = user
		}
	}
	return index
}

// valueIDAndRank 提取列表项 id：兼容标量 id 与 `{id, rank}` 对象两种形态。
func valueIDAndRank(v any) (int64, *int64, bool) {
	if obj := jsonObj(v); obj != nil {
		id, ok := asI64Loose(obj["id"])
		if !ok {
			return 0, nil, false
		}
		return id, looseIntPtr(obj["rank"]), true
	}
	id, ok := asI64Loose(v)
	if !ok {
		return 0, nil, false
	}
	return id, nil, true
}

// itemsFromIDs 按 id 列表顺序映射索引表（索引缺项跳过不报错）；
// 作者名/头像缺失时回退 users 索引表（imageBig 优先）。
func itemsFromIDs(ids []any, index, users map[int64]any, fallbackKind string) []BrowseWorkItem {
	items := make([]BrowseWorkItem, 0, len(ids))
	for _, idv := range ids {
		id, rank, ok := valueIDAndRank(idv)
		if !ok {
			continue
		}
		thumb, ok := index[id]
		if !ok {
			continue
		}
		item := parseWorkThumb(thumb, fallbackKind)
		if item == nil {
			continue
		}
		if rank != nil {
			item.Rank = rank
		}
		if user, ok := users[item.AuthorID]; ok {
			if item.AuthorName == "" {
				item.AuthorName = strOrDefault(user, "name")
			}
			if item.ProfileImg == nil {
				if s := strField(user, "imageBig"); s != nil {
					item.ProfileImg = s
				} else {
					item.ProfileImg = strField(user, "image")
				}
			}
		}
		items = append(items, *item)
	}
	return items
}

// listFromItems 包装无分页语义的列表。
func listFromItems(items []BrowseWorkItem) BrowseList {
	return BrowseList{Items: nonNilSlice(items)}
}

// ----------------------------------------------------------------------
// 小型共享辅助
// ----------------------------------------------------------------------

// looseIntOr 宽松解析整数，失败返回 def。
func looseIntOr(v any, def int64) int64 {
	if n, ok := asI64Loose(v); ok {
		return n
	}
	return def
}

// looseIntPtr 宽松解析整数，失败返回 nil（保留 0 值）。
func looseIntPtr(v any) *int64 {
	if n, ok := asI64Loose(v); ok {
		return &n
	}
	return nil
}

// strOrDefault 取非空字符串字段，缺失/空返回空串。
func strOrDefault(v any, key string) string {
	if s := strField(v, key); s != nil {
		return *s
	}
	return ""
}

// strOrEmpty 把可选字符串指针解为值，nil 为空串。
func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
