package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func testNovel(id int64, title, capturedAt string) *NovelInsert {
	row := NewNovelInsert()
	row.NovelID = id
	row.Title = title
	row.CapturedAt = capturedAt
	return row
}

func TestNovelInsertQueryPagination(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, tc := range []struct {
		id int64
		ts string
	}{
		{1, "2026-01-01T00:00:00+00:00"},
		{2, "2026-01-03T00:00:00+00:00"},
		{3, "2026-01-02T00:00:00+00:00"},
	} {
		if err := db.InsertNovel(ctx, testNovel(tc.id, fmt.Sprintf("小说%d", tc.id), tc.ts)); err != nil {
			t.Fatalf("InsertNovel(%d): %v", tc.id, err)
		}
	}

	rows, total, err := db.ListNovels(ctx, NewNovelFilter())
	if err != nil {
		t.Fatalf("ListNovels: %v", err)
	}
	if total != 3 {
		t.Errorf("total = %d，期望 3", total)
	}
	ids := make([]int64, len(rows))
	for i := range rows {
		ids[i] = rows[i].NovelID
	}
	if !slices.Equal(ids, []int64{2, 3, 1}) {
		t.Errorf("captured_at 倒序 = %v，期望 [2 3 1]", ids)
	}

	filter := NewNovelFilter()
	filter.Keyword = "小说2"
	rows, total, err = db.ListNovels(ctx, filter)
	if err != nil {
		t.Fatalf("ListNovels(keyword): %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].NovelID != 2 {
		t.Errorf("keyword 过滤 total=%d rows=%v", total, ids)
	}

	filter = NewNovelFilter()
	filter.Page = 2
	filter.PageSize = 2
	rows, total, err = db.ListNovels(ctx, filter)
	if err != nil {
		t.Fatalf("ListNovels(page2): %v", err)
	}
	if total != 3 || len(rows) != 1 || rows[0].NovelID != 1 {
		t.Errorf("第 2 页 total=%d rows=%d，期望 3/1", total, len(rows))
	}

	if ok, err := db.IsNovelDownloaded(ctx, 1); err != nil || !ok {
		t.Errorf("IsNovelDownloaded(1) = (%v,%v)，期望 true", ok, err)
	}
	if ok, err := db.IsNovelDownloaded(ctx, 99); err != nil || ok {
		t.Errorf("IsNovelDownloaded(99) = (%v,%v)，期望 false", ok, err)
	}
}

func TestInsertOrReplaceOverwritesNovel(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	if err := db.InsertNovel(ctx, testNovel(7, "旧标题", "2026-01-01T00:00:00+00:00")); err != nil {
		t.Fatalf("第一次插入: %v", err)
	}
	row := NewNovelInsert()
	row.NovelID = 7
	row.Title = "新标题"
	row.PageCount = new(int64(3))
	if err := db.InsertNovel(ctx, row); err != nil {
		t.Fatalf("覆写插入: %v", err)
	}

	got, err := db.GetNovel(ctx, 7)
	if err != nil {
		t.Fatalf("GetNovel: %v", err)
	}
	if got.Title != "新标题" || got.PageCount == nil || *got.PageCount != 3 {
		t.Errorf("覆写后 title=%q page_count=%v", got.Title, got.PageCount)
	}
	_, total, err := db.ListNovels(ctx, NewNovelFilter())
	if err != nil {
		t.Fatalf("ListNovels: %v", err)
	}
	if total != 1 {
		t.Errorf("INSERT OR REPLACE 后 total = %d，期望 1", total)
	}
}

func TestUpdateNovelPathsPartial(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := t.Context()
	const ts = "2026-01-01T00:00:00+00:00"
	if err := db.InsertTask(ctx, &TaskInsert{TaskID: "5", SourceType: "single", SourceID: "5", Category: "novel", Status: "running", Pages: "[]", CreatedAt: ts, UpdatedAt: ts}); err != nil {
		t.Fatal(err)
	}
	task, err := db.GetTask(ctx, "5")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertNovel(ctx, testNovel(6, "其他小说", ts)); err != nil {
		t.Fatal(err)
	}
	other, err := db.GetNovel(ctx, 6)
	if err != nil {
		t.Fatal(err)
	}
	// 每个字段三种操作（保留、清空、赋值），穷举两步的 9 × 9 条路径。
	for first := range 9 {
		for second := range 9 {
			row := testNovel(5, "小说", ts)
			row.EpubPath = new("保留.epub")
			if err := db.InsertNovel(ctx, row); err != nil {
				t.Fatal(err)
			}
			want := &NovelRow{NovelID: 5, Title: row.Title, CapturedAt: ts, EpubPath: row.EpubPath, Status: "ok"}
			for step, choice := range []int{first, second} {
				paths := [...]*string{nil, new(""), new(fmt.Sprintf("目录/作品'%d", step))}
				txt, md := paths[choice/3], paths[choice%3]
				if txt != nil {
					want.TxtPath = txt
				}
				if md != nil {
					want.MdPath = md
				}
				if err := db.UpdateNovelPaths(ctx, 5, txt, md); err != nil {
					t.Fatal(err)
				}
				if got, err := db.GetNovel(ctx, 5); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("操作 %d/%d 第 %d 步小说字段不符，错误 %v", first, second, step+1, err)
				}
			}
		}
	}
	if got, err := db.GetNovel(ctx, 6); err != nil || !reflect.DeepEqual(got, other) {
		t.Fatalf("误改其他小说，错误 %v", err)
	}
	if got, err := db.GetTask(ctx, "5"); err != nil || !reflect.DeepEqual(got, task) {
		t.Fatalf("回写路径误改同 ID 任务，错误 %v", err)
	}
}

func TestNovelDeleteAllWithFiles(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	dir := t.TempDir()
	txt := filepath.Join(dir, "n.txt")
	if err := os.WriteFile(txt, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := testNovel(1, "T", NowISO())
	row.TxtPath = new(txt)
	if err := db.InsertNovel(ctx, row); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}

	deleted, err := db.DeleteAllNovels(ctx, true)
	if err != nil {
		t.Fatalf("DeleteAllNovels: %v", err)
	}
	if deleted != 1 {
		t.Errorf("删除条数 = %d，期望 1", deleted)
	}
	if _, err := os.Stat(txt); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("txt 文件未被删除: %v", err)
	}
	if _, err := db.GetNovel(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("记录未被删除: %v", err)
	}
}

func TestDeleteNovelsBatchWithFiles(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.txt")
	f2 := filepath.Join(dir, "b.md")
	for _, p := range []string{f1, f2} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r1 := testNovel(1, "A", NowISO())
	r1.TxtPath = new(f1)
	r2 := testNovel(2, "B", NowISO())
	r2.MdPath = new(f2)
	for _, r := range []*NovelInsert{r1, r2} {
		if err := db.InsertNovel(ctx, r); err != nil {
			t.Fatalf("InsertNovel: %v", err)
		}
	}

	deleted, err := db.DeleteNovels(ctx, []int64{1, 2}, true)
	if err != nil {
		t.Fatalf("DeleteNovels: %v", err)
	}
	if deleted != 2 {
		t.Errorf("批量删除条数 = %d，期望 2", deleted)
	}
	rows, total, err := db.ListNovels(ctx, NewNovelFilter())
	if err != nil {
		t.Fatalf("ListNovels: %v", err)
	}
	if total != 0 || len(rows) != 0 {
		t.Errorf("批量删除后 total=%d rows=%d", total, len(rows))
	}
	for _, p := range []string{f1, f2} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("文件 %s 未被删除: %v", p, err)
		}
	}
}
