package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

func TestLegacyImportCopiesHistoryAndSettingsOnlyAfterConfirmation(t *testing.T) {
	ctx := context.Background()
	source := legacyImportTestPaths(t)
	destination := legacyImportTestPaths(t)
	writeImportFixture(t, source.SettingsFile(), `{"language":"ja-JP"}`)
	writeImportFixture(t, source.AccountsFile(), `{"active":"42"}`)
	writeImportFixture(t, filepath.Join(source.TranslationsDir(), "42", "translation.md"), "旧译文")
	db, err := store.Open(ctx, source.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() // 维持 WAL，验证导入能读到尚未 checkpoint 的记录。
	if err := db.RecordBrowseHistory(ctx, &store.BrowseHistoryEntry{
		Kind: "novel", WorkID: 42, Title: "旧历史", AuthorID: 2, AuthorName: "作者", VisitedAt: store.NowISO(),
	}); err != nil {
		t.Fatal(err)
	}

	asked := 0
	confirm := func(accept bool) func(paths.Paths) (bool, error) {
		return func(found paths.Paths) (bool, error) {
			asked++
			if found != source {
				t.Fatalf("检测到错误的源目录：%+v", found)
			}
			return accept, nil
		}
	}
	if err := prepareLegacyImport(ctx, destination, []paths.Paths{source}, confirm(false)); err != nil {
		t.Fatal(err)
	}
	for _, path := range legacyImportFiles(destination) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("跳过后出现导入文件 %q：%v", path, err)
		}
	}
	if err := prepareLegacyImport(ctx, destination, []paths.Paths{source}, confirm(true)); err != nil {
		t.Fatal(err)
	}
	assertImportFixture(t, destination.SettingsFile(), `{"language":"ja-JP"}`)
	assertImportFixture(t, filepath.Join(destination.TranslationsDir(), "42", "translation.md"), "旧译文")
	assertImportFixture(t, source.SettingsFile(), `{"language":"ja-JP"}`)
	if _, err := os.Stat(destination.AccountsFile()); !os.IsNotExist(err) {
		t.Fatalf("独立凭据空间不沿用旧账号索引：%v", err)
	}
	imported, err := store.Open(ctx, destination.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer imported.Close()
	title, err := imported.BrowseHistoryTitle(ctx, "novel", 42)
	if err != nil || title != "旧历史" {
		t.Fatalf("读导入历史：%q，%v", title, err)
	}
	if err := prepareLegacyImport(ctx, destination, []paths.Paths{source}, confirm(true)); err != nil || asked != 2 {
		t.Fatalf("初始化后不应再次提示：询问 %d 次，%v", asked, err)
	}
}

func TestLegacyImportResumesAfterInterruptedPublication(t *testing.T) {
	destination := legacyImportTestPaths(t)
	writeImportFixture(t, destination.SettingsFile(), "已发布的设置")
	writeImportFixture(t, filepath.Join(destination.DataDir, legacyImportStage, "ready"), "")
	writeImportFixture(t, filepath.Join(destination.DataDir, legacyImportStage, "translations", "42.md"), "待发布的译文")

	err := prepareLegacyImport(context.Background(), destination, nil, func(paths.Paths) (bool, error) {
		t.Fatal("中断前已确认，无须再次询问")
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertImportFixture(t, destination.SettingsFile(), "已发布的设置")
	assertImportFixture(t, filepath.Join(destination.TranslationsDir(), "42.md"), "待发布的译文")
	if _, err := os.Stat(filepath.Join(destination.DataDir, legacyImportStage)); !os.IsNotExist(err) {
		t.Fatalf("恢复后暂存目录仍存在：%v", err)
	}
}

func legacyImportTestPaths(t *testing.T) paths.Paths {
	t.Helper()
	return paths.Paths{
		DataDir:   filepath.Join(t.TempDir(), "data"),
		ConfigDir: filepath.Join(t.TempDir(), "config"),
	}
}

func writeImportFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertImportFixture(t *testing.T, path, want string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil || string(content) != want {
		t.Fatalf("文件 %q = %q，期望 %q：%v", path, content, want, err)
	}
}
