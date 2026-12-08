package ugoira

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractFramesWritesOnlyWhitelistedSingleSegmentEntries(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "frames")
	zipBytes := buildZip(t,
		zipEntry{"000.jpg", []byte("frame-0")},
		zipEntry{"001.jpg", []byte("frame-1")},
		zipEntry{"../escaped.jpg", []byte("evil")},
		zipEntry{"sub/002.jpg", []byte("evil-2")},
		zipEntry{"003.jpg", []byte("not-wanted")},
	)
	wanted := []Frame{{File: "000.jpg", Delay: 100}, {File: "001.jpg", Delay: 80}}
	if err := extractFrames(zipBytes, dir, wanted); err != nil {
		t.Fatalf("解包应成功: %v", err)
	}

	assertFileContent(t, filepath.Join(dir, "000.jpg"), "frame-0")
	assertFileContent(t, filepath.Join(dir, "001.jpg"), "frame-1")
	for _, relative := range []string{"003.jpg", "sub", "escaped.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, relative)); err == nil {
			t.Errorf("白名单外/越界条目不应落盘: %s", relative)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escaped.jpg")); err == nil {
		t.Error("路径穿越条目写出了缓存目录之外")
	}
}

func TestExtractFramesRejectsEncodedAndWindowsTraversal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "frames")
	zipBytes := buildZip(t,
		zipEntry{"000.jpg", []byte("ok")},
		zipEntry{`..\escaped.jpg`, []byte("evil")},
		zipEntry{"%2e%2e/evil.jpg", []byte("evil")},
		zipEntry{"/abs.jpg", []byte("evil")},
		zipEntry{"C:x.jpg", []byte("evil")},
		zipEntry{"a\x00b.jpg", []byte("evil")},
	)
	if err := extractFrames(zipBytes, dir, []Frame{{File: "000.jpg"}}); err != nil {
		t.Fatalf("解包应成功: %v", err)
	}
	assertFileContent(t, filepath.Join(dir, "000.jpg"), "ok")
	for _, path := range []string{
		filepath.Join(dir, "escaped.jpg"),
		filepath.Join(filepath.Dir(dir), "escaped.jpg"),
		filepath.Join(dir, "evil.jpg"),
		filepath.Join(dir, "abs.jpg"),
		filepath.Join(dir, "x.jpg"),
		filepath.Join(dir, "a\x00b.jpg"),
	} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("穿越条目不应落盘: %s", path)
		}
	}
}

func TestExtractFramesErrorsWhenWantedFrameMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "frames")
	zipBytes := buildZip(t, zipEntry{"000.jpg", []byte("frame-0")})
	err := extractFrames(zipBytes, dir, []Frame{{File: "000.jpg"}, {File: "001.jpg"}})
	if err == nil {
		t.Fatal("缺帧应报错")
	}
	if !strings.Contains(err.Error(), "缺少帧文件") || !strings.Contains(err.Error(), "001.jpg") {
		t.Fatalf("错误文案 = %q", err)
	}
}

func TestExtractFramesClearsStaleFilesFromPreviousZip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "frames")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.jpg"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	zipBytes := buildZip(t, zipEntry{"000.jpg", []byte("frame-0")})
	if err := extractFrames(zipBytes, dir, []Frame{{File: "000.jpg"}}); err != nil {
		t.Fatalf("解包应成功: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.jpg")); err == nil {
		t.Error("旧 zip 残留帧必须清理")
	}
}

func TestExtractFramesEnforcesSizeLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "frames")
	big := make([]byte, maxFrameBytes+(1<<20)) // 9 MiB，Deflate 后很小，解压时撑爆上限
	zipBytes := buildZip(t, zipEntry{"big.jpg", big})
	err := extractFrames(zipBytes, dir, []Frame{{File: "big.jpg"}})
	if err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("超限帧应被拒绝，实际 %v", err)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("%s 内容 = %q，期望 %q", path, data, want)
	}
}
