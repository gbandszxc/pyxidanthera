package store

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHistoryPaginationBounds(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	for _, tc := range []struct{ page, size int64 }{
		{0, 20}, {-1, 20}, {math.MinInt64, 20}, {1, -1}, {1, 0}, {1, 201},
		{1, math.MaxInt64}, {math.MaxInt64, 200},
	} {
		if _, _, err := db.ListHistory(ctx, "all", tc.page, tc.size, ""); err == nil {
			t.Errorf("ListHistory 未拒绝非法分页 %d/%d", tc.page, tc.size)
		}
		if _, _, err := db.ListBrowseHistory(ctx, tc.page, tc.size, nil); err == nil {
			t.Errorf("ListBrowseHistory 未拒绝非法分页 %d/%d", tc.page, tc.size)
		}
	}

	rows, total, err := db.ListHistory(ctx, "all", 1, 200, "")
	if err != nil || total != 0 || rows == nil {
		t.Errorf("边界合法分页 = (%v,%d,%v)，期望空且非 nil 切片", rows, total, err)
	}
	browseRows, _, err := db.ListBrowseHistory(ctx, 1, 200, nil)
	if err != nil || browseRows == nil {
		t.Errorf("浏览历史边界合法分页 = (%v,%v)", browseRows, err)
	}
	rows, _, err = db.ListHistory(ctx, "all", math.MaxInt64, 1, "")
	if err != nil || len(rows) != 0 {
		t.Errorf("极大页码应成功返回空列表，得到 (%v,%v)", rows, err)
	}
}

func TestHistoryUnionOrderingAndFilter(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	a := NewNovelInsert()
	a.NovelID = 1
	a.Title = "小说A"
	a.SeriesID = new(int64(10))
	a.PageCount = new(int64(2))
	a.CapturedAt = "2026-02-01T00:00:00+00:00"
	if err := db.InsertNovel(ctx, a); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}
	if err := db.InsertNovel(ctx, testNovel(2, "小说B", "2026-03-01T00:00:00+00:00")); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}
	c := NewIllustrationInsert()
	c.ArtworkID = 100
	c.Title = "插画C"
	c.IllustType = 2
	c.CapturedAt = "2026-04-01T00:00:00+00:00"
	if err := db.InsertIllustration(ctx, c); err != nil {
		t.Fatalf("InsertIllustration: %v", err)
	}

	rows, total, err := db.ListHistory(ctx, "all", 1, 10, "")
	if err != nil {
		t.Fatalf("ListHistory(all): %v", err)
	}
	if total != 3 {
		t.Errorf("total = %d，期望 3", total)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d，期望 3", len(rows))
	}
	if rows[0].Category != "illustration" || rows[0].IllustType == nil || *rows[0].IllustType != 2 || rows[0].SeriesID != nil {
		t.Errorf("首行 = %+v，期望插画且 illust_type=2", rows[0])
	}
	if rows[1].Category != "novel" || rows[1].SeriesID != nil {
		t.Errorf("第二行 = %+v，期望小说B 无系列", rows[1])
	}
	if rows[2].SeriesID == nil || *rows[2].SeriesID != 10 || rows[2].Pages == nil || *rows[2].Pages != 2 {
		t.Errorf("第三行 = %+v，期望小说A series=10 pages=2", rows[2])
	}

	rows, total, err = db.ListHistory(ctx, "novel", 1, 10, "")
	if err != nil {
		t.Fatalf("ListHistory(novel): %v", err)
	}
	if total != 2 {
		t.Errorf("小说分类 total = %d，期望 2", total)
	}
	for _, r := range rows {
		if r.Category != "novel" {
			t.Errorf("分类过滤混入 %q", r.Category)
		}
	}

	rows, total, err = db.ListHistory(ctx, "all", 1, 10, "插画")
	if err != nil {
		t.Fatalf("ListHistory(keyword): %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != 100 {
		t.Errorf("keyword 过滤 total=%d rows=%+v", total, rows)
	}

	if _, _, err := db.ListHistory(ctx, "manga", 1, 10, ""); err == nil ||
		err.Error() != "未知历史分类: manga" {
		t.Errorf("非法分类错误 = %v，期望「未知历史分类: manga」", err)
	}
}

func TestHistoryPreviewAndCoverFiles(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()
	dir := t.TempDir()

	txtPath := filepath.Join(dir, "n.txt")
	if err := os.WriteFile(txtPath, []byte("标题行\n  正文第二行  \n\n第三行\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	novel := testNovel(1, "有文件", "2026-02-01T00:00:00+00:00")
	novel.TxtPath = new(txtPath)
	if err := db.InsertNovel(ctx, novel); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}

	missingTxt := filepath.Join(dir, "missing.txt")
	gonset := testNovel(2, "缺文件", "2026-02-02T00:00:00+00:00")
	gonset.TxtPath = new(missingTxt)
	if err := db.InsertNovel(ctx, gonset); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}

	longTxt := filepath.Join(dir, "long.txt")
	if err := os.WriteFile(longTxt, []byte(strings.Repeat("字", 300)), 0o644); err != nil {
		t.Fatal(err)
	}
	longNovel := testNovel(3, "长文", "2026-02-03T00:00:00+00:00")
	longNovel.TxtPath = new(longTxt)
	if err := db.InsertNovel(ctx, longNovel); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}

	coverPath := filepath.Join(dir, "cover.png")
	if err := os.WriteFile(coverPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingJpg := filepath.Join(dir, "gone.jpg")

	withCover := NewIllustrationInsert()
	withCover.ArtworkID = 10
	withCover.Title = "有封面"
	withCover.SavedPaths = mustJSON(t, []string{coverPath, missingJpg})
	withCover.CapturedAt = "2026-02-04T00:00:00+00:00"
	if err := db.InsertIllustration(ctx, withCover); err != nil {
		t.Fatalf("InsertIllustration: %v", err)
	}
	missingCover := NewIllustrationInsert()
	missingCover.ArtworkID = 11
	missingCover.Title = "缺封面"
	missingCover.SavedPaths = mustJSON(t, []string{missingJpg})
	missingCover.CapturedAt = "2026-02-05T00:00:00+00:00"
	if err := db.InsertIllustration(ctx, missingCover); err != nil {
		t.Fatalf("InsertIllustration: %v", err)
	}

	rows, total, err := db.ListHistory(ctx, "all", 1, 10, "")
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if total != 5 {
		t.Fatalf("total = %d，期望 5", total)
	}
	find := func(id int64, category string) *HistoryRow {
		for i := range rows {
			if rows[i].ID == id && rows[i].Category == category {
				return &rows[i]
			}
		}
		return nil
	}

	if r := find(1, "novel"); r == nil || r.PreviewText == nil || *r.PreviewText != "标题行\n正文第二行\n第三行" {
		t.Errorf("小说预览 = %+v，期望去掉空行与首尾空白的 3 行文本", r)
	}
	if r := find(1, "novel"); r == nil || r.FileRemoved {
		t.Errorf("小说文件存在却标记 file_removed")
	}
	if r := find(2, "novel"); r == nil || !r.FileRemoved || r.PreviewText != nil {
		t.Errorf("缺失小说文件应 file_removed=true 且无预览: %+v", r)
	}
	if r := find(3, "novel"); r == nil || r.PreviewText == nil || utf8.RuneCountInString(*r.PreviewText) != 180 {
		t.Errorf("超长预览未截断到 180 字符: %+v", r)
	}

	if r := find(10, "illustration"); r == nil || r.CoverPath == nil || *r.CoverPath != coverPath || r.FileRemoved {
		t.Errorf("插画封面 = %+v，期望第一条图片存在且未标记移除", r)
	}
	if r := find(11, "illustration"); r == nil || r.CoverPath != nil || !r.FileRemoved {
		t.Errorf("插画缺封面应 file_removed=true 且 cover_path=nil: %+v", r)
	}
}
