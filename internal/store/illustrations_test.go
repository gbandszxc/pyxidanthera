package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestIllustrationSavedPathsAndDeleteFiles(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.png")
	f2 := filepath.Join(dir, "b.png")
	for _, p := range []string{f1, f2} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := mustJSON(t, []string{f1, f2})

	insert := func(id int64, paths string) {
		t.Helper()
		row := NewIllustrationInsert()
		row.ArtworkID = id
		row.Title = "T"
		row.SavedPaths = paths
		row.CapturedAt = NowISO()
		if err := db.InsertIllustration(ctx, row); err != nil {
			t.Fatalf("InsertIllustration(%d): %v", id, err)
		}
	}
	insert(42, saved)
	if ok, err := db.IsIllustDownloaded(ctx, 42); err != nil || !ok {
		t.Fatalf("IsIllustDownloaded(42) = (%v,%v)", ok, err)
	}

	// 只删记录：文件保留。
	if n, err := db.DeleteIllustrations(ctx, []int64{42}, false); err != nil || n != 1 {
		t.Fatalf("DeleteIllustrations(false) = (%d,%v)", n, err)
	}
	for _, p := range []string{f1, f2} {
		if !fileExists(p) {
			t.Errorf("delete_files=false 却删掉了 %s", p)
		}
	}

	// 删记录 + 删文件。
	insert(42, saved)
	if n, err := db.DeleteIllustrations(ctx, []int64{42}, true); err != nil || n != 1 {
		t.Fatalf("DeleteIllustrations(true) = (%d,%v)", n, err)
	}
	for _, p := range []string{f1, f2} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("文件 %s 未被删除: %v", p, err)
		}
	}

	// delete_all 返回删除条数。
	insert(43, "[]")
	if n, err := db.DeleteAllIllustrations(ctx, false); err != nil || n != 1 {
		t.Fatalf("DeleteAllIllustrations(false) = (%d,%v)", n, err)
	}
	if _, err := db.GetIllustration(ctx, 43); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteAllIllustrations 后记录仍在: %v", err)
	}
}

func TestSavedPagesRoundtripAndLegacyRows(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	newRow := NewIllustrationInsert()
	newRow.ArtworkID = 1
	newRow.Title = "T"
	newRow.SavedPaths = mustJSON(t, []string{"/a/p0.png", "/a/p2.png"})
	newRow.SavedPages = "[0,2]"
	newRow.CapturedAt = NowISO()
	if err := db.InsertIllustration(ctx, newRow); err != nil {
		t.Fatalf("InsertIllustration: %v", err)
	}
	row, err := db.GetIllustration(ctx, 1)
	if err != nil {
		t.Fatalf("GetIllustration: %v", err)
	}
	if row.SavedPages != "[0,2]" {
		t.Errorf("saved_pages = %q，期望原样 [0,2]", row.SavedPages)
	}

	// 旧行（新列为空）：读取出口按 saved_paths 推断。
	legacy := NewIllustrationInsert()
	legacy.ArtworkID = 2
	legacy.Title = "T"
	legacy.IllustType = 2
	legacy.SavedPaths = mustJSON(t, []string{"/a/u.zip"})
	legacy.SavedPages = ""
	legacy.CapturedAt = NowISO()
	if err := db.InsertIllustration(ctx, legacy); err != nil {
		t.Fatalf("InsertIllustration(legacy): %v", err)
	}
	if row, err := db.GetIllustration(ctx, 2); err != nil || row.SavedPages != "[0]" {
		t.Errorf("ugoira 旧行 saved_pages = %v (%v)，期望 [0]", row, err)
	}

	rows, _, err := db.ListIllustrations(ctx, NewIllustrationFilter())
	if err != nil {
		t.Fatalf("ListIllustrations: %v", err)
	}
	idx := slices.IndexFunc(rows, func(r IllustrationRow) bool { return r.ArtworkID == 1 })
	if idx < 0 || rows[idx].SavedPages != "[0,2]" {
		t.Errorf("list 出口未保留 saved_pages: %+v", rows)
	}
}

func TestNormalizeSavedPages(t *testing.T) {
	cases := []struct {
		name      string
		pages     string
		paths     string
		illustTyp int64
		want      string
	}{
		{"空数组按路径长度推断", "[]", `["a","b","c"]`, 0, "[0,1,2]"},
		{"非法 JSON 同样推断", "not-json", `["a","b"]`, 1, "[0,1]"},
		{"ugoira 只取 0", "", `["a.zip"]`, 2, "[0]"},
		{"ugoira 且路径为空仍为 [0]", "", "[]", 2, "[0]"},
		{"saved_paths 也非法", "", "bad", 0, "[]"},
		{"非数组 JSON 视为非法", `"x"`, `["a"]`, 0, "[0]"},
		{"合法非空数组去重升序", "[2,0,2]", `["a","b","c"]`, 0, "[0,2]"},
		{"浮点页码被忽略后推断", "[1.0]", `["a","b"]`, 0, "[0,1]"},
		{"负数页码被忽略", "[0,-1]", `["a"]`, 0, "[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeSavedPages(tc.pages, tc.paths, tc.illustTyp)
			if got != tc.want {
				t.Errorf("normalizeSavedPages(%q,%q,%d) = %q，期望 %q",
					tc.pages, tc.paths, tc.illustTyp, got, tc.want)
			}
		})
	}
}
