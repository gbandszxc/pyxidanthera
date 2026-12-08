package browse

// parseBookmarkData 解析 bookmarkData 三态：
// 未收藏（null / 键缺失 / id 缺失或空）→ nil；已收藏 `{id, private}` → 状态。
// id 数字/字符串两形态统一 String 化；private 兼容 bool 与 "true"/"false" 字符串。
func parseBookmarkData(v any) *BrowseBookmarkState {
	data := jsonObj(v)
	if data == nil {
		return nil
	}
	var id string
	switch raw := data["id"].(type) {
	case string:
		if raw == "" {
			return nil
		}
		id = raw
	default:
		s, ok := jsonNumberString(raw)
		if !ok || s == "" {
			return nil
		}
		id = s
	}
	private, _ := asBoolLoose(data["private"])
	var restrict int64
	if private {
		restrict = 1
	}
	return &BrowseBookmarkState{BookmarkID: id, Restrict: restrict}
}

// parseBookmarkList 解析收藏列表 body → BrowseBookmarkList。
// next = offset + works.len()；终止条件 works.len() < limit 或
// offset + works.len() >= total（total 缺失时只按满页判断；works[] 缺 id 的
// 条目跳过但按原条数推进游标，与服务端分页一致）。
func parseBookmarkList(body any, fallbackKind string, offset, limit int64) BrowseBookmarkList {
	rawWorks, worksPresent := jsonObj(body)["works"]
	arr := jsonArr(rawWorks)
	items := make([]BrowseWorkItem, 0, len(arr))
	for _, w := range arr {
		if item := parseWorkThumb(w, fallbackKind); item != nil {
			items = append(items, *item)
		}
	}
	total := looseIntPtr(field(body, "total"))
	var next *int64
	// Rust `match works { Some(arr) if arr.len() >= limit => ... }`：works 键
	// 存在且是数组才可能推进游标。
	if worksPresent && arr != nil && int64(len(arr)) >= limit {
		candidate := offset + int64(len(arr))
		if total != nil {
			if candidate < *total {
				next = &candidate
			}
		} else {
			next = &candidate
		}
	}
	return BrowseBookmarkList{Items: nonNilSlice(items), Total: total, Next: next}
}

// parseBookmarkTagGroup 解析收藏标签数组 `[{tag, cnt}]`。空 tag 名原样保留
// （「未分类」聚合标签的本地化展示由前端负责）；cnt 缺失容错为 0。
func parseBookmarkTagGroup(v any) []BrowseBookmarkTag {
	arr := jsonArr(v)
	tags := make([]BrowseBookmarkTag, 0, len(arr))
	for _, t := range arr {
		name, ok := field(t, "tag").(string)
		if !ok {
			continue
		}
		tags = append(tags, BrowseBookmarkTag{Name: name, Count: looseIntOr(field(t, "cnt"), 0)})
	}
	return tags
}

// parseBookmarkTags 解析 /ajax/user/{uid}/(illusts|novels)/bookmark/tags body
// （一次返回 public/private 两组；缺键容错为空组）。
func parseBookmarkTags(body any) BrowseBookmarkTags {
	return BrowseBookmarkTags{
		Public:  nonNilSlice(parseBookmarkTagGroup(field(body, "public"))),
		Private: nonNilSlice(parseBookmarkTagGroup(field(body, "private"))),
	}
}

// parseBookmarkAddID 解析 add 响应 → bookmarkId（两端点响应形状不同）：
// 插画 body 是对象取 last_bookmark_id；小说 body 直接是 bookmarkId 字符串。
// 两种形状统一兼容，空 id 视为失败。
func parseBookmarkAddID(body any) (string, error) {
	if s, ok := body.(string); ok {
		if s != "" {
			return s, nil
		}
	} else if obj := jsonObj(body); obj != nil {
		if raw, exists := obj["last_bookmark_id"]; exists {
			if s := envelopeMessageString(raw); s != "" {
				return s, nil
			}
		}
	}
	return "", clientError("收藏响应缺少 bookmark id")
}
