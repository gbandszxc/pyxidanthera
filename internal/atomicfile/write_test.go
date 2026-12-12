package atomicfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWritePreservesTargetAndCleansTemporaryFiles(t *testing.T) {
	for _, pattern := range []string{".pixiv-tool-*", ".pixiv-tool-export-*", ".img-*.tmp", "settings.json.tmp-*"} {
		dir := filepath.Join(t.TempDir(), "output")
		path := filepath.Join(dir, "result")
		opts := Options{Pattern: pattern}
		if err := Write(path, nil, opts); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("未启用建目录时不应创建 %s", dir)
		}
		opts.CreateDir = true
		for _, n := range []int{1, 4096, 0, 65537} {
			data := bytes.Repeat([]byte{byte(n)}, n)
			if err := Write(path, data, opts); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("替换后数据不完整，长度 %d，%v", n, err)
			}
			opts.Mode = 0o644
		}
		blocked := filepath.Join(dir, "existing")
		if err := os.Mkdir(blocked, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Write(blocked, []byte("no"), opts); err == nil {
			t.Fatal("不应替换已有目录")
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 2 || !files[0].IsDir() || files[0].Name() != "existing" || files[1].Name() != "result" {
			t.Fatalf("替换失败后目录被改写或残留临时文件，%v，%v", files, err)
		}
	}
}
