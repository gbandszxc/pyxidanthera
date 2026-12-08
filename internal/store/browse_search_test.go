package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func browseSearchEntry(word, kind, searchedAt string) *BrowseSearchHistoryEntry {
	return &BrowseSearchHistoryEntry{
		Word:        word,
		Kind:        kind,
		CreatorOnly: true,
		SearchedAt:  searchedAt,
	}
}

func TestBrowseSearchHistoryDedupRefreshesAndOrders(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, e := range []*BrowseSearchHistoryEntry{
		browseSearchEntry("風", "illust", "2026-01-01T00:00:00+00:00"),
		browseSearchEntry("海", "novel", "2026-01-02T00:00:00+00:00"),
		// 同词同 kind 同过滤器重复搜索：刷新 searched_at，仍是 2 行且置顶。
		browseSearchEntry("風", "illust", "2026-01-03T00:00:00+00:00"),
	} {
		if err := db.RecordBrowseSearchHistory(ctx, e); err != nil {
			t.Fatalf("RecordBrowseSearchHistory: %v", err)
		}
	}

	rows, err := db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListBrowseSearchHistory: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("行数 = %d，期望六元组 UNIQUE 去重后 2 行", len(rows))
	}
	if rows[0].Word != "風" || rows[0].SearchedAt != "2026-01-03T00:00:00+00:00" {
		t.Errorf("刷新后首行 = %+v", rows[0])
	}
	if rows[1].Word != "海" {
		t.Errorf("次行 = %+v", rows[1])
	}

	// 同词同 kind 但过滤器不同 → 不同条目（去重键是六元组）。
	withFilter := browseSearchEntry("風", "illust", "2026-01-04T00:00:00+00:00")
	withFilter.Order = "date_d"
	withFilter.SMode = "s_tag"
	if err := db.RecordBrowseSearchHistory(ctx, withFilter); err != nil {
		t.Fatalf("RecordBrowseSearchHistory(带过滤器): %v", err)
	}
	rows, err = db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep)
	if err != nil || len(rows) != 3 {
		t.Fatalf("不同过滤器行数 = %d (%v)，期望 3", len(rows), err)
	}
	if rows[0].Word != "風" || rows[0].Order != "date_d" || rows[0].SMode != "s_tag" {
		t.Errorf("首行 = %+v，期望带过滤器的新条目", rows[0])
	}
	if rows[1].Word != "風" || rows[1].Order != "" {
		t.Errorf("次行 = %+v，期望无过滤器的旧条目未被误覆盖", rows[1])
	}

	// 乱序写入同样按 searched_at 倒序。
	if err := db.RecordBrowseSearchHistory(ctx, browseSearchEntry("空", "manga", "2026-01-03T12:00:00+00:00")); err != nil {
		t.Fatalf("RecordBrowseSearchHistory(空): %v", err)
	}
	rows, err = db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListBrowseSearchHistory: %v", err)
	}
	words := make([]string, len(rows))
	for i := range rows {
		words[i] = rows[i].Word
	}
	if !slices.Equal(words, []string{"風", "空", "風", "海"}) {
		t.Errorf("排序 = %v，期望 [風 空 風 海]", words)
	}
}

func TestBrowseSearchHistoryTrimsToKeepLimit(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	total := BrowseSearchHistoryKeep + 5
	for i := range total {
		ts := fmt.Sprintf("2026-01-%02dT%02d:00:00+00:00", 1+i/24, i%24)
		if err := db.RecordBrowseSearchHistory(ctx, browseSearchEntry(fmt.Sprintf("词-%d", i), "manga", ts)); err != nil {
			t.Fatalf("RecordBrowseSearchHistory(%d): %v", i, err)
		}
	}

	rows, err := db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListBrowseSearchHistory: %v", err)
	}
	if len(rows) != BrowseSearchHistoryKeep {
		t.Fatalf("行数 = %d，期望 %d", len(rows), BrowseSearchHistoryKeep)
	}
	if rows[0].Word != fmt.Sprintf("词-%d", total-1) {
		t.Errorf("首行 = %+v，期望最新一条", rows[0])
	}
	if rows[BrowseSearchHistoryKeep-1].Word != fmt.Sprintf("词-%d", total-BrowseSearchHistoryKeep) {
		t.Errorf("末行 = %+v", rows[BrowseSearchHistoryKeep-1])
	}
	for _, r := range rows {
		if r.Word == fmt.Sprintf("词-%d", total-BrowseSearchHistoryKeep-1) {
			t.Errorf("超出上限的最旧条目未被裁剪")
		}
	}
}

func TestBrowseSearchHistoryListLimitValidation(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	if err := db.RecordBrowseSearchHistory(ctx, browseSearchEntry("詞", "novel", "2026-01-01T00:00:00+00:00")); err != nil {
		t.Fatalf("RecordBrowseSearchHistory: %v", err)
	}
	rows, err := db.ListBrowseSearchHistory(ctx, 1)
	if err != nil || len(rows) != 1 {
		t.Errorf("limit=1 => %d (%v)", len(rows), err)
	}
	for _, limit := range []int64{0, -1, BrowseSearchHistoryKeep + 1} {
		if _, err := db.ListBrowseSearchHistory(ctx, limit); err == nil {
			t.Errorf("limit=%d 未被拒绝", limit)
		}
	}
}

func TestBrowseSearchHistoryDeleteAndClearCounts(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, word := range []string{"a", "b", "c"} {
		if err := db.RecordBrowseSearchHistory(ctx, browseSearchEntry(word, "illust", "2026-01-01T00:00:00+00:00")); err != nil {
			t.Fatalf("RecordBrowseSearchHistory: %v", err)
		}
	}
	rows, err := db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep)
	if err != nil {
		t.Fatalf("ListBrowseSearchHistory: %v", err)
	}
	target := rows[0].ID

	if n, err := db.DeleteBrowseSearchHistory(ctx, target); err != nil || n != 1 {
		t.Errorf("删除存在条目 = (%d,%v)", n, err)
	}
	if n, err := db.DeleteBrowseSearchHistory(ctx, target); err != nil || n != 0 {
		t.Errorf("重复删除 = (%d,%v)，期望幂等 0", n, err)
	}
	if rows, err := db.ListBrowseSearchHistory(ctx, BrowseSearchHistoryKeep); err != nil || len(rows) != 2 {
		t.Errorf("删除后剩 %d 条 (%v)", len(rows), err)
	}

	if n, err := db.ClearBrowseSearchHistory(ctx); err != nil || n != 2 {
		t.Errorf("清空 = (%d,%v)，期望 2", n, err)
	}
	if n, err := db.ClearBrowseSearchHistory(ctx); err != nil || n != 0 {
		t.Errorf("二次清空 = (%d,%v)，期望 0", n, err)
	}
}
