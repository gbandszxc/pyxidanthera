// sources.go 实现「来源」解析：把单篇 / 系列 / 用户全集展开为待抓 id 列表。
//
// 语义对齐 Rust `core/sources.rs`：
//   - 系列：目录游标取**全部话**（`GetSeriesContentAll`，每批 30、last_order
//     = 末条 contentOrder），按 contentOrder 升序（缺失用 1-based 遍历序兜底
//     的归一在 pixiv 包内完成）；
//   - 用户（小说）：先展开每个 series（序号为 series 内 order，游标取全目录，
//     去重），再补不属任何系列的散篇（order=nil）；
//   - 用户（插画）：illusts + manga 全部 id（各自保持解析顺序）；
//   - 非法 id（解析失败）由 pixiv 包在解析层跳过。
package crawl

import (
	"context"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// NovelSourceKind 是小说来源类型。
type NovelSourceKind int

const (
	// NovelSingle 是单篇小说。
	NovelSingle NovelSourceKind = iota
	// NovelSeries 是系列（整包语义）。
	NovelSeries
	// NovelUser 是用户全部小说。
	NovelUser
)

// NovelSource 是小说来源；构造后只读，可比较。
type NovelSource struct {
	Kind NovelSourceKind
	ID   int64
}

// IllustSourceKind 是插画来源类型（插画没有「系列抓取」：pixiv 系列插画
// 本身就是一个多页作品）。
type IllustSourceKind int

const (
	// IllustSingle 是单幅作品。
	IllustSingle IllustSourceKind = iota
	// IllustUser 是用户全部插画 / 漫画。
	IllustUser
)

// IllustSource 是插画来源。
type IllustSource struct {
	Kind IllustSourceKind
	ID   int64
}

// NovelItem 是解析结果的一项：小说 id 与系列内话序（散篇 / 单篇为 nil）。
type NovelItem struct {
	NovelID int64
	Order   *int64
}

// Resolve 把小说来源展开为 (novel_id, series_order) 列表。
//
// - Single → [(id, nil)]
// - Series → 系列目录游标取全部话，按 contentOrder 升序（容忍跳号）
// - User → 先展开每个 series（序号为 series 内 order），再补散篇（order=nil）
func (s NovelSource) Resolve(ctx context.Context, api *pixiv.API) ([]NovelItem, error) {
	switch s.Kind {
	case NovelSeries:
		catalog, err := api.GetSeriesContentAll(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		items := make([]NovelItem, 0, len(catalog.Items))
		for _, it := range catalog.Items {
			order := it.ContentOrder
			items = append(items, NovelItem{NovelID: it.NovelID, Order: &order})
		}
		return items, nil
	case NovelUser:
		profile, err := api.GetUserProfileAll(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		seen := make(map[int64]struct{}, len(profile.Novels))
		items := make([]NovelItem, 0, len(profile.Novels))
		for _, series := range profile.NovelSeries {
			// 标题暂不参与解析（NovelData 自带 seriesNavData）。
			catalog, err := api.GetSeriesContentAll(ctx, series.ID)
			if err != nil {
				return nil, err
			}
			for _, it := range catalog.Items {
				if _, ok := seen[it.NovelID]; ok {
					continue
				}
				seen[it.NovelID] = struct{}{}
				order := it.ContentOrder
				items = append(items, NovelItem{NovelID: it.NovelID, Order: &order})
			}
		}
		// 散篇 = profile.novels - 已归入系列的 id。
		for _, id := range profile.Novels {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			items = append(items, NovelItem{NovelID: id})
		}
		return items, nil
	default:
		id := s.ID
		items := []NovelItem{{NovelID: id}}
		return items, nil
	}
}

// Resolve 把插画来源展开为 artwork id 列表：
// Single → [id]；User → illusts 在前、manga 在后。
func (s IllustSource) Resolve(ctx context.Context, api *pixiv.API) ([]int64, error) {
	if s.Kind == IllustUser {
		profile, err := api.GetUserProfileAll(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(profile.Illusts)+len(profile.Manga))
		ids = append(ids, profile.Illusts...)
		ids = append(ids, profile.Manga...)
		return ids, nil
	}
	return []int64{s.ID}, nil
}
