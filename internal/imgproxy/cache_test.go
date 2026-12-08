package imgproxy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeWithMtime 写入指定大小的文件并把 mtime 拨到若干秒前。
func writeWithMtime(t *testing.T, path string, size int, secsAgo int) {
	t.Helper()
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	stamp := time.Now().Add(-time.Duration(secsAgo) * time.Second)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("设置 mtime 失败: %v", err)
	}
}

func TestTrimCacheDeletesOldestFirstAndSkipsKeep(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.jpg")
	old := filepath.Join(dir, "old.jpg")
	mid := filepath.Join(dir, "mid.jpg")
	writeWithMtime(t, keep, 900, 300) // 最旧，但必须保留
	writeWithMtime(t, old, 200, 200)
	writeWithMtime(t, mid, 300, 100)

	// 总量 1400 > 1000：先删 old(200) → 1200，仍超，再删 mid(300) → 900。
	trimCache(dir, keep, 1000)
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("本次刚写的文件不应被删")
	}
	for _, path := range []string{old, mid} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s 应已被删除", path)
		}
	}
}

func TestTrimCacheNoopUnderLimit(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.jpg")
	b := filepath.Join(dir, "b.jpg")
	writeWithMtime(t, a, 100, 300)
	writeWithMtime(t, b, 100, 100)
	trimCache(dir, b, 1000)
	for _, path := range []string{a, b} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("未超上限不应删除 %s", path)
		}
	}
}

func TestCacheClassBoundariesFollowSizeLimits(t *testing.T) {
	const small, large = 100, 300
	cases := []struct {
		size int64
		want cacheClass
	}{
		{100, classSmall},
		{101, classLarge},
		{300, classLarge},
		{301, classOriginal},
	}
	for _, tc := range cases {
		if got := cacheClassOf(tc.size, small, large); got != tc.want {
			t.Errorf("cacheClassOf(%d) = %v，期望 %v", tc.size, got, tc.want)
		}
	}
}

func TestTrimCachePartitionEvictsOverBudgetClassOldestFirst(t *testing.T) {
	dir := t.TempDir()
	// 上限 1000 → 预算 小图 600 / 大图 250 / 原图 150。
	// 小图与大图都在预算内，只有原图档超预算：从旧到新删到预算内。
	smallOld := filepath.Join(dir, "small_old.jpg")
	smallNew := filepath.Join(dir, "small_new.jpg")
	large := filepath.Join(dir, "large.jpg")
	origOld := filepath.Join(dir, "orig_old.jpg")
	origNew := filepath.Join(dir, "orig_new.jpg")
	writeWithMtime(t, smallOld, 80, 400)
	writeWithMtime(t, smallNew, 80, 300)
	writeWithMtime(t, large, 200, 250)
	writeWithMtime(t, origOld, 400, 200)
	writeWithMtime(t, origNew, 400, 100)

	trimCachePartitioned(dir, smallOld, 1000, 100, 300)
	for _, path := range []string{smallOld, smallNew, large} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("预算内档位不应被删: %s", path)
		}
	}
	for _, path := range []string{origOld, origNew} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("超预算原图档应从旧到新清空: %s", path)
		}
	}
}

func TestTrimCacheKeepsEverythingWhileUnderGlobalLimit(t *testing.T) {
	dir := t.TempDir()
	// 总量未超上限时即使某档超过自身预算也不删——分区只在全局超限时生效。
	small := filepath.Join(dir, "small.jpg")
	orig := filepath.Join(dir, "orig.jpg")
	writeWithMtime(t, small, 80, 200)
	writeWithMtime(t, orig, 400, 100)
	trimCachePartitioned(dir, small, 2000, 100, 300)
	for _, path := range []string{small, orig} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("全局未超上限不应删除 %s", path)
		}
	}
}

func TestTrimCacheProtectsKeepAndOversizedSingleFile(t *testing.T) {
	dir := t.TempDir()
	// 上限 500 → 原图预算 75。keep（本次刚写，最旧）受保护；
	// 档内其余文件删除后仍超预算，keep 自己留下（总量短暂越上限）。
	keep := filepath.Join(dir, "keep.jpg")
	other := filepath.Join(dir, "other.jpg")
	writeWithMtime(t, keep, 400, 500)
	writeWithMtime(t, other, 350, 100)
	trimCachePartitioned(dir, keep, 500, 100, 300)
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("本次刚写入的文件不应被删")
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Error("档内其余超预算文件应被删除")
	}
}

func TestWriteCacheFileLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "abc.jpg")
	if err := writeCacheFile(path, []byte("JPEGBYTES")); err != nil {
		t.Fatalf("写缓存失败: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "JPEGBYTES" {
		t.Fatalf("读缓存 = %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("列目录失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "abc.jpg" {
		t.Fatalf("目录应只留正式缓存文件，实际 %v", entries)
	}
}
