package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func saucenaoEntry(source, searchedAt string, resultCount int64) *SaucenaoSearchHistoryEntry {
	return &SaucenaoSearchHistoryEntry{
		SourceType:  "url",
		Source:      source,
		Label:       source,
		ResultCount: resultCount,
		SearchedAt:  searchedAt,
	}
}

func TestSaucenaoHistoryDedupRefreshesAndOrders(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, e := range []*SaucenaoSearchHistoryEntry{
		saucenaoEntry("https://example.com/a.jpg", "2026-01-01T00:00:00+00:00", 3),
		saucenaoEntry("https://example.com/b.jpg", "2026-01-02T00:00:00+00:00", 5),
		// 同 source 重复搜索：刷新 searched_at / result_count，仍是 2 行且置顶。
		saucenaoEntry("https://example.com/a.jpg", "2026-01-03T00:00:00+00:00", 7),
	} {
		if err := db.RecordSaucenaoSearchHistory(ctx, e); err != nil {
			t.Fatalf("RecordSaucenaoSearchHistory: %v", err)
		}
	}

	rows, err := db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListSaucenaoSearchHistory: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("行数 = %d，期望 UNIQUE(source) 去重后 2 行", len(rows))
	}
	if rows[0].Source != "https://example.com/a.jpg" || rows[0].ResultCount != 7 ||
		rows[0].SearchedAt != "2026-01-03T00:00:00+00:00" {
		t.Errorf("刷新后首行 = %+v", rows[0])
	}
	if rows[1].Source != "https://example.com/b.jpg" {
		t.Errorf("次行 = %+v", rows[1])
	}

	// 乱序写入仍按 searched_at 倒序。
	if err := db.RecordSaucenaoSearchHistory(ctx, saucenaoEntry("https://example.com/c.jpg", "2026-01-02T12:00:00+00:00", 1)); err != nil {
		t.Fatalf("RecordSaucenaoSearchHistory(c): %v", err)
	}
	rows, err = db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListSaucenaoSearchHistory: %v", err)
	}
	sources := make([]string, len(rows))
	for i := range rows {
		sources[i] = rows[i].Source
	}
	want := []string{
		"https://example.com/a.jpg",
		"https://example.com/c.jpg",
		"https://example.com/b.jpg",
	}
	if !slices.Equal(sources, want) {
		t.Errorf("排序 = %v，期望 %v", sources, want)
	}

	// file 来源同样去重（source_type 只是标注，不参与去重键）。
	e := saucenaoEntry("C:/pic/a.jpg", "2026-01-04T00:00:00+00:00", 0)
	e.SourceType = "file"
	if err := db.RecordSaucenaoSearchHistory(ctx, e); err != nil {
		t.Fatalf("RecordSaucenaoSearchHistory(file): %v", err)
	}
	rows, err = db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep)
	if err != nil || len(rows) != 4 {
		t.Fatalf("file 来源后行数 = %d (%v)，期望 4", len(rows), err)
	}
	if rows[0].SourceType != "file" || rows[0].Label != "C:/pic/a.jpg" {
		t.Errorf("file 行 = %+v", rows[0])
	}
}

func TestSaucenaoHistoryTrimsToKeepLimit(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	total := SaucenaoSearchHistoryKeep + 5
	for i := range total {
		ts := fmt.Sprintf("2026-01-%02dT%02d:00:00+00:00", 1+i/24, i%24)
		if err := db.RecordSaucenaoSearchHistory(ctx, saucenaoEntry(fmt.Sprintf("src-%d", i), ts, int64(i))); err != nil {
			t.Fatalf("RecordSaucenaoSearchHistory(%d): %v", i, err)
		}
	}

	rows, err := db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListSaucenaoSearchHistory: %v", err)
	}
	if len(rows) != SaucenaoSearchHistoryKeep {
		t.Fatalf("行数 = %d，期望 %d", len(rows), SaucenaoSearchHistoryKeep)
	}
	if rows[0].Source != fmt.Sprintf("src-%d", total-1) || rows[0].ResultCount != int64(total-1) {
		t.Errorf("首行 = %+v，期望最新一条", rows[0])
	}
	if rows[SaucenaoSearchHistoryKeep-1].Source != fmt.Sprintf("src-%d", total-SaucenaoSearchHistoryKeep) {
		t.Errorf("末行 = %+v，期望最旧的保留条目", rows[SaucenaoSearchHistoryKeep-1])
	}
	for _, r := range rows {
		if r.Source == fmt.Sprintf("src-%d", total-SaucenaoSearchHistoryKeep-1) {
			t.Errorf("超出上限的最旧条目未被裁剪")
		}
	}
}

func TestSaucenaoHistoryListLimitValidation(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	if err := db.RecordSaucenaoSearchHistory(ctx, saucenaoEntry("https://example.com/a.jpg", "2026-01-01T00:00:00+00:00", 1)); err != nil {
		t.Fatalf("RecordSaucenaoSearchHistory: %v", err)
	}
	rows, err := db.ListSaucenaoSearchHistory(ctx, 1)
	if err != nil || len(rows) != 1 {
		t.Errorf("limit=1 => %d (%v)", len(rows), err)
	}
	for _, limit := range []int64{0, -1, SaucenaoSearchHistoryKeep + 1} {
		if _, err := db.ListSaucenaoSearchHistory(ctx, limit); err == nil {
			t.Errorf("limit=%d 未被拒绝", limit)
		}
	}
}

func TestSaucenaoHistoryDeleteAndClearCounts(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, name := range []string{"a", "b", "c"} {
		if err := db.RecordSaucenaoSearchHistory(ctx, saucenaoEntry("https://example.com/"+name+".jpg", "2026-01-01T00:00:00+00:00", 1)); err != nil {
			t.Fatalf("RecordSaucenaoSearchHistory: %v", err)
		}
	}
	rows, err := db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListSaucenaoSearchHistory: %v", err)
	}
	target := rows[0].ID

	if n, err := db.DeleteSaucenaoSearchHistory(ctx, target); err != nil || n != 1 {
		t.Errorf("删除存在条目 = (%d,%v)", n, err)
	}
	if n, err := db.DeleteSaucenaoSearchHistory(ctx, target); err != nil || n != 0 {
		t.Errorf("重复删除 = (%d,%v)，期望幂等 0", n, err)
	}
	if rows, err := db.ListSaucenaoSearchHistory(ctx, SaucenaoSearchHistoryKeep); err != nil || len(rows) != 2 {
		t.Errorf("删除后剩 %d 条 (%v)", len(rows), err)
	}

	if n, err := db.ClearSaucenaoSearchHistory(ctx); err != nil || n != 2 {
		t.Errorf("清空 = (%d,%v)，期望 2", n, err)
	}
	if n, err := db.ClearSaucenaoSearchHistory(ctx); err != nil || n != 0 {
		t.Errorf("二次清空 = (%d,%v)，期望 0", n, err)
	}
}
