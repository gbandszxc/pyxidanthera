package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDefaultOutputDirIsDownloadsSubdir 迁移自 Rust `default_output_dir_is_downloads_subdir`。
func TestDefaultOutputDirIsDownloadsSubdir(t *testing.T) {
	got := filepath.ToSlash(DefaultOutputDir())
	if !strings.HasSuffix(got, "Downloads/pyxidanthera") {
		t.Fatalf("默认输出目录必须以 Downloads/pyxidanthera 结尾，实际 %q", got)
	}
}

// TestAnchorOutputDirRelativeAndAbsolute 迁移自 Rust `anchor_output_dir_relative_and_absolute`。
func TestAnchorOutputDirRelativeAndAbsolute(t *testing.T) {
	dataDir := t.TempDir()
	if got := AnchorOutputDir("downloads", dataDir); got != filepath.Join(dataDir, "downloads") {
		t.Fatalf("相对路径必须锚定 dataDir，实际 %q", got)
	}
	abs := filepath.Join(t.TempDir(), "abs-out")
	if got := AnchorOutputDir(abs, dataDir); got != abs {
		t.Fatalf("绝对路径必须原样返回，实际 %q", got)
	}
}

// TestDevPathsCreatesDirectories 对应 Rust `app_paths_creates_directories`，但用临时仓库根，
// 避免测试创建真实的 <repo>/data、<repo>/config。
func TestDevPathsCreatesDirectories(t *testing.T) {
	root := t.TempDir()
	paths := devPaths(root)
	for _, dir := range []string{paths.DataDir, paths.ConfigDir, paths.LogsDir} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("目录未创建: %s (err=%v)", dir, err)
		}
	}
	if paths.LogsDir != filepath.Join(paths.DataDir, "logs") {
		t.Fatalf("logs_dir 必须是 data_dir/logs，实际 %q", paths.LogsDir)
	}
}

// TestRepoRootFindsModule 保护 dev 模式锚点：仓库根必须能从源码路径或 cwd 推断到含 go.mod 的目录。
func TestRepoRootFindsModule(t *testing.T) {
	root := repoRoot()
	if root == "." {
		t.Fatalf("无法推断仓库根")
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("仓库根 %q 缺少 go.mod: %v", root, err)
	}
}

// TestWindowsBaseDirPortable 保护 portable 判定：使用可执行文件同级的品牌目录。
func TestWindowsBaseDirPortable(t *testing.T) {
	exe := t.TempDir()
	localAppData := filepath.Join(t.TempDir(), "local")
	base := windowsBaseDir(exe, localAppData, t.TempDir())
	if base != filepath.Join(exe, AppName) {
		t.Fatalf("exe 目录可写时必须 portable，实际 base=%q", base)
	}
	if fixed := filepath.Join(localAppData, AppName); base == fixed {
		t.Fatalf("便携态不得落固定目录 %q", fixed)
	}
	for _, name := range []string{"data", "config"} {
		if info, err := os.Stat(filepath.Join(base, name)); err != nil || !info.IsDir() {
			t.Fatalf("portable 判定必须创建 %s 目录: %v", name, err)
		}
	}
}

// TestWindowsBaseDirFallsBack 保护 exe 目录不可写时的回退分支（对齐 paths.rs:74-133）。
func TestWindowsBaseDirFallsBack(t *testing.T) {
	// 让 exeDir 挂在普通文件之下，MkdirAll 必然失败（模拟 Program Files 只读）。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("写阻塞文件失败: %v", err)
	}
	exe := filepath.Join(blocker, "portable")
	localAppData := filepath.Join(t.TempDir(), "local")
	got := windowsBaseDir(exe, localAppData, filepath.Join(t.TempDir(), "home"))
	want := filepath.Join(localAppData, AppName)
	if got != want {
		t.Fatalf("不可写时必须回退 LOCALAPPDATA，实际 %q 期望 %q", got, want)
	}

	// LOCALAPPDATA 缺失时回退 home。
	home := filepath.Join(t.TempDir(), "home")
	got = windowsBaseDir(exe, "", home)
	want = filepath.Join(home, AppName)
	if got != want {
		t.Fatalf("LOCALAPPDATA 缺失时必须回退 home，实际 %q 期望 %q", got, want)
	}
}

// TestWindowsBaseDirInstallerUsesFixedDataDir 保护安装态：`Uninstall.exe` 存在时
// 即使 exe 同级可写也必须用固定目录，否则 NSIS 卸载的 `RMDir /r "$INSTDIR"`
// 会连带删掉用户数据。
func TestWindowsBaseDirInstallerUsesFixedDataDir(t *testing.T) {
	exe := t.TempDir()
	if err := os.WriteFile(filepath.Join(exe, "Uninstall.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatalf("写 Uninstall.exe 失败: %v", err)
	}
	localAppData := filepath.Join(t.TempDir(), "local")
	home := filepath.Join(t.TempDir(), "home")

	got := windowsBaseDir(exe, localAppData, home)
	want := filepath.Join(localAppData, AppName)
	if got != want {
		t.Fatalf("安装态必须用固定数据目录，实际 %q 期望 %q", got, want)
	}
	for _, name := range []string{"data", "config"} {
		if _, err := os.Stat(filepath.Join(exe, AppName, name)); !os.IsNotExist(err) {
			t.Fatalf("安装态不得在 exe 目录创建 %s（卸载会删除）: %v", name, err)
		}
	}

	// LOCALAPPDATA 缺失时回退 home/pyxidanthera。
	if got := windowsBaseDirWith(exe, true, "", home); got != filepath.Join(home, AppName) {
		t.Fatalf("安装态且 LOCALAPPDATA 缺失时必须回退 home，实际 %q", got)
	}
}

// 安装态数据目录必须独立于程序所在目录。
func TestInstalledDataIndependentOfExe(t *testing.T) {
	root := t.TempDir()
	for _, prefix := range []string{"", "portable", "路径 含空格", "app/sub"} {
		for _, hasLocal := range []bool{false, true} {
			local, home := "", filepath.Join(root, "home")
			want := home
			if hasLocal {
				local = filepath.Join(root, "local")
				want = local
			}
			if got := windowsBaseDirWith(filepath.Join(root, prefix), true, local, home); got != filepath.Join(want, AppName) {
				t.Fatalf("安装路径影响数据锚点 %s", got)
			}
		}
	}
}

func TestWindowsBaseDirSelection(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("写阻塞文件失败: %v", err)
	}
	localAppData := filepath.Join(t.TempDir(), "local")
	home := filepath.Join(t.TempDir(), "home")
	fixed := filepath.Join(localAppData, AppName)
	portableExe := t.TempDir()
	installedExe := t.TempDir()

	cases := []struct {
		name         string
		exe          string
		installed    bool
		localAppData string
		home         string
		want         string
	}{
		{"安装态且可写", installedExe, true, localAppData, home, fixed},
		{"便携且可写", portableExe, false, localAppData, home, filepath.Join(portableExe, AppName)},
		{"便携且不可写", filepath.Join(blocker, "portable"), false, localAppData, home, fixed},
		{"安装态且 LOCALAPPDATA 缺失", installedExe, true, "", home, filepath.Join(home, AppName)},
	}
	for _, tc := range cases {
		if got := windowsBaseDirWith(tc.exe, tc.installed, tc.localAppData, tc.home); got != tc.want {
			t.Fatalf("%s：got %q want %q", tc.name, got, tc.want)
		}
	}
}

// TestXDGRoot 保护 Linux XDG 解析：环境变量非空时用它，否则默认目录。
func TestXDGRoot(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	if got := xdgRoot("XDG_DATA_HOME", "/home/u/.local/share", AppName); got != filepath.Join("/home/u/.local/share", AppName) {
		t.Fatalf("XDG 变量为空时必须用默认目录，实际 %q", got)
	}
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	if got := xdgRoot("XDG_DATA_HOME", "/home/u/.local/share", AppName); got != filepath.Join(xdg, AppName) {
		t.Fatalf("XDG 变量非空时必须用它，实际 %q", got)
	}
}

// TestPathHelpers 保护各类落点与 Rust 调用点一致。
func TestPathHelpers(t *testing.T) {
	p := Paths{DataDir: filepath.Join("root", "data"), ConfigDir: filepath.Join("root", "config"), LogsDir: filepath.Join("root", "data", "logs")}
	cases := map[string]string{
		p.SettingsFile():            filepath.Join("root", "config", "settings.json"),
		p.AccountsFile():            filepath.Join("root", "config", "accounts.json"),
		p.DBFile():                  filepath.Join("root", "data", "app.db"),
		p.LogFile():                 filepath.Join("root", "data", "logs", "app.log"),
		p.AvatarCacheDir():          filepath.Join("root", "data", "cache"),
		p.ImageCacheDir():           filepath.Join("root", "data", "cache", "img"),
		p.UgoiraCacheDir(123):       filepath.Join("root", "data", "cache", "img", "ugoira", "123"),
		p.TranslationsDir():         filepath.Join("root", "data", "translations"),
		p.TranslationV2Dir():        filepath.Join("root", "data", "translations", "v2"),
		p.LegacyTranslationDir(456): filepath.Join("root", "data", "translations", "456"),
		p.LoginWebviewProfileDir():  filepath.Join("root", "config", "login-webview-profile"),
		p.LoginBrowserProfileDir():  filepath.Join("root", "config", "login-browser-profile"),
		p.RecaptchaProfileDir():     filepath.Join("root", "config", "recaptcha-webview-profile"),
		FallbackImageCacheDir():     filepath.Join(os.TempDir(), "pixiv-tool-img-cache"),
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("路径落点错误: got %q want %q", got, want)
		}
	}
}
