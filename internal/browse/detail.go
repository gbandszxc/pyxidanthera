package browse

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"log/slog"
)

// marshalWire 把契约结构序列化为 IPC 原样返回的 JSON。
// 这些结构只含可序列化字段，失败仅可能是内部实现错误，按 Client 错误上报。
func marshalWire(v any) (json.RawMessage, error) {
	raw, err := jsonv2.Marshal(v)
	if err != nil {
		return nil, clientError("浏览响应序列化失败: %s", err)
	}
	return json.RawMessage(raw), nil
}

// WorkDetailIllust 返回插画/漫画/动图详情：
// /ajax/illust/{id} + /pages +（动图）/ugoira_meta。
// ugoira 元数据获取失败降级为 nil（V1 显示封面帧）。
func (a *API) WorkDetailIllust(ctx context.Context, id int64) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	main, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d", id))
	if err != nil {
		return nil, err
	}
	item, series := parseIllustDetail(main)
	pagesBody, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d/pages", id))
	if err != nil {
		return nil, err
	}
	pages := parseIllustPages(pagesBody)
	var ugoira *BrowseUgoira
	if item.Kind == "ugoira" {
		meta, metaErr := client.GetJSON(ctx, fmt.Sprintf("/ajax/illust/%d/ugoira_meta", id))
		if metaErr == nil {
			ugoira = parseUgoira(meta)
		} else {
			slog.Warn("ugoira 元数据获取失败，降级为封面帧", "work_id", id, "error", metaErr)
		}
	}
	return marshalWire(BrowseIllustDetail{
		DetailKind: "illust",
		Item:       item,
		Pages:      nonNilSlice(pages),
		Ugoira:     ugoira,
		Series:     series,
		// 详情体 bookmarkData 三态：null/缺失 → 字段省略。
		BookmarkState: parseBookmarkData(field(main, "bookmarkData")),
	})
}

// WorkDetailNovel 返回小说详情：/ajax/novel/{id}（content 原文保留 [newpage] 等标记）。
func (a *API) WorkDetailNovel(ctx context.Context, id int64) (json.RawMessage, error) {
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/novel/%d", id))
	if err != nil {
		return nil, err
	}
	item, series := parseNovelDetail(body)
	return marshalWire(BrowseNovelDetail{
		DetailKind:     "novel",
		Item:           item,
		Content:        asStrOr(field(body, "content"), ""),
		EmbeddedImages: parseNovelEmbeddedImages(body),
		Series:         series,
		// 详情体 bookmarkData 三态：null/缺失 → 字段省略。
		BookmarkState: parseBookmarkData(field(body, "bookmarkData")),
	})
}

// Related 返回相关推荐：/ajax/illust|novel/{id}/recommend/init（一次性池，
// page 无效，next_page=null）。manga/ugoira 走 illust 端点。limit 默认 30，钳制 1..30。
func (a *API) Related(ctx context.Context, kind string, id int64, limit *int64) (json.RawMessage, error) {
	var seg, fallback string
	switch kind {
	case "novel":
		seg, fallback = "novel", "novel"
	case "illust", "manga", "ugoira":
		seg, fallback = "illust", "illust"
	default:
		return nil, clientError("不支持的类型: %s", kind)
	}
	lim := int64(30)
	if limit != nil {
		lim = *limit
	}
	if lim < 1 {
		lim = 1
	}
	if lim > 30 {
		lim = 30
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	body, err := client.GetJSON(ctx, fmt.Sprintf("/ajax/%s/%d/recommend/init?limit=%d&lang=zh", seg, id, lim))
	if err != nil {
		return nil, err
	}
	list := listFromItems(parseRelated(body, fallback))
	return marshalWire(list)
}
