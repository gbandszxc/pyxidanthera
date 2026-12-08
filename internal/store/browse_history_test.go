package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func browseEntry(kind string, id int64, title, visitedAt string) *BrowseHistoryEntry {
	return &BrowseHistoryEntry{
		Kind:       kind,
		WorkID:     id,
		Title:      title,
		AuthorID:   1,
		AuthorName: "作者",
		PageCount:  2,
		XRestrict:  1,
		VisitedAt:  visitedAt,
	}
}

func TestBrowseHistoryRecordListExportTitle(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, e := range []*BrowseHistoryEntry{
		browseEntry("illust", 1, "插画一", "2026-01-01T00:00:00+00:00"),
		browseEntry("manga", 2, "漫画二", "2026-01-02T00:00:00+00:00"),
		browseEntry("novel", 3, "小说三", "2026-01-03T00:00:00+00:00"),
	} {
		if err := db.RecordBrowseHistory(ctx, e); err != nil {
			t.Fatalf("RecordBrowseHistory: %v", err)
		}
	}

	rows, total, err := db.ListBrowseHistory(ctx, 1, 10, nil)
	if err != nil {
		t.Fatalf("ListBrowseHistory: %v", err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("total=%d rows=%d，期望 3", total, len(rows))
	}
	ids := []int64{rows[0].WorkID, rows[1].WorkID, rows[2].WorkID}
	if !slices.Equal(ids, []int64{3, 2, 1}) {
		t.Errorf("visited_at 倒序 = %v，期望 [3 2 1]", ids)
	}

	kind := "illust"
	rows, total, err = db.ListBrowseHistory(ctx, 1, 10, &kind)
	if err != nil {
		t.Fatalf("按 kind 过滤: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].WorkID != 1 {
		t.Errorf("kind 过滤 total=%d rows=%+v", total, rows)
	}

	badKind := "user"
	if _, _, err := db.ListBrowseHistory(ctx, 1, 10, &badKind); err == nil ||
		err.Error() != "未知浏览历史类别: user" {
		t.Errorf("非法 kind 错误 = %v，期望「未知浏览历史类别: user」", err)
	}

	if title, err := db.BrowseHistoryTitle(ctx, "manga", 2); err != nil || title != "漫画二" {
		t.Errorf("BrowseHistoryTitle = (%q,%v)", title, err)
	}
	if _, err := db.BrowseHistoryTitle(ctx, "manga", 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("缺失标题错误 = %v，期望 ErrNotFound", err)
	}

	exported, err := db.ExportBrowseHistory(ctx)
	if err != nil {
		t.Fatalf("ExportBrowseHistory: %v", err)
	}
	if len(exported) != 3 || exported[0].WorkID != 3 {
		t.Errorf("导出顺序/条数 = %+v", exported)
	}

	// 同 kind+work_id 再访问：覆写并按新 visited_at 置顶，行数不变。
	if err := db.RecordBrowseHistory(ctx, browseEntry("illust", 1, "插画一（重访）", "2026-01-04T00:00:00+00:00")); err != nil {
		t.Fatalf("RecordBrowseHistory(重访): %v", err)
	}
	rows, total, err = db.ListBrowseHistory(ctx, 1, 10, nil)
	if err != nil || total != 3 || rows[0].WorkID != 1 || rows[0].Title != "插画一（重访）" {
		t.Errorf("重访后 total=%d rows[0]=%+v err=%v", total, rows[0], err)
	}
}

func TestBrowseHistoryImportUpsertOnlyNewer(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	if err := db.RecordBrowseHistory(ctx, browseEntry("illust", 1, "旧标题", "2026-01-01T00:00:00+00:00")); err != nil {
		t.Fatalf("RecordBrowseHistory: %v", err)
	}

	newer := BrowseHistoryRow{
		WorkID: 1, Kind: "illust", Title: "新标题", AuthorID: 2, AuthorName: "新作者",
		Cover: "cover.png", PageCount: 3, XRestrict: 0, VisitedAt: "2026-02-01T00:00:00+00:00",
	}
	written, err := db.ImportBrowseHistory(ctx, []BrowseHistoryRow{newer})
	if err != nil || written != 1 {
		t.Fatalf("导入更新行 = (%d,%v)，期望 1", written, err)
	}
	if rows, _, err := db.ListBrowseHistory(ctx, 1, 10, nil); err != nil || rows[0].Title != "新标题" {
		t.Errorf("更新后 rows[0]=%+v err=%v", rows, err)
	}

	older := newer
	older.Title = "更旧标题"
	older.VisitedAt = "2025-12-01T00:00:00+00:00"
	written, err = db.ImportBrowseHistory(ctx, []BrowseHistoryRow{older})
	if err != nil || written != 0 {
		t.Fatalf("导入更旧行 = (%d,%v)，期望 0", written, err)
	}
	if rows, _, _ := db.ListBrowseHistory(ctx, 1, 10, nil); rows[0].Title != "新标题" {
		t.Errorf("更旧行不应覆盖，rows[0]=%+v", rows[0])
	}

	equal := newer
	equal.Title = "同刻标题"
	written, err = db.ImportBrowseHistory(ctx, []BrowseHistoryRow{equal})
	if err != nil || written != 0 {
		t.Fatalf("同 visited_at 不应覆盖 = (%d,%v)", written, err)
	}

	if written, err := db.ImportBrowseHistory(ctx, []BrowseHistoryRow{{
		WorkID: 2, Kind: "manga", Title: "新记录", VisitedAt: "2026-02-02T00:00:00+00:00",
	}}); err != nil || written != 1 {
		t.Errorf("导入新键 = (%d,%v)，期望 1", written, err)
	}
	exported, err := db.ExportBrowseHistory(ctx)
	if err != nil || len(exported) != 2 {
		t.Errorf("导入后导出条数 = %d (%v)，期望 2", len(exported), err)
	}
}

func TestBrowseHistoryImportChunking(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	const total = 501 // 跨越 500 行的事务分块边界
	rows := make([]BrowseHistoryRow, 0, total)
	for i := range total {
		rows = append(rows, BrowseHistoryRow{
			WorkID:    int64(i + 1),
			Kind:      "illust",
			Title:     fmt.Sprintf("作品-%d", i+1),
			VisitedAt: "2026-01-01T00:00:00.000000+00:00",
		})
	}
	written, err := db.ImportBrowseHistory(ctx, rows)
	if err != nil || written != total {
		t.Fatalf("首次导入 = (%d,%v)，期望 %d", written, err, total)
	}
	exported, err := db.ExportBrowseHistory(ctx)
	if err != nil || len(exported) != total {
		t.Fatalf("导入后条数 = %d (%v)", len(exported), err)
	}

	// 相同 visited_at 不覆盖。
	if written, err := db.ImportBrowseHistory(ctx, rows); err != nil || written != 0 {
		t.Errorf("重复导入 = (%d,%v)，期望 0", written, err)
	}

	// 全部更新为更新的时间：501 行都应写回。
	for i := range rows {
		rows[i].VisitedAt = "2026-01-02T00:00:00.000000+00:00"
	}
	if written, err := db.ImportBrowseHistory(ctx, rows); err != nil || written != total {
		t.Errorf("更新时间后导入 = (%d,%v)，期望 %d", written, err, total)
	}
	exported, err = db.ExportBrowseHistory(ctx)
	if err != nil {
		t.Fatalf("导出: %v", err)
	}
	for _, row := range exported {
		if row.VisitedAt != "2026-01-02T00:00:00.000000+00:00" {
			t.Fatalf("行 %d 未被更新: %s", row.WorkID, row.VisitedAt)
		}
	}
}

func TestClearBrowseHistory(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, id := range []int64{1, 2} {
		if err := db.RecordBrowseHistory(ctx, browseEntry("illust", id, "t", "2026-01-01T00:00:00+00:00")); err != nil {
			t.Fatalf("RecordBrowseHistory: %v", err)
		}
	}
	if n, err := db.ClearBrowseHistory(ctx); err != nil || n != 2 {
		t.Errorf("首次清空 = (%d,%v)，期望 2", n, err)
	}
	if n, err := db.ClearBrowseHistory(ctx); err != nil || n != 0 {
		t.Errorf("二次清空 = (%d,%v)，期望 0", n, err)
	}
	if rows, err := db.ExportBrowseHistory(ctx); err != nil || rows == nil || len(rows) != 0 {
		t.Errorf("清空后导出 = %v (%v)，期望空且非 nil", rows, err)
	}
}
