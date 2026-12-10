// Package paths 计算应用数据目录与各类文件落点。
//
// 落点规则见 `docs/PACKAGING.md` §10：
//   - dev 模式（所有平台）：锚定仓库根下的 `data` / `config`，方便开发时数据留在
//     仓库内；仓库根由编译期写入的源码路径推断。
//   - release + Windows：先判安装态——exe 同级存在 `Uninstall.exe`（MyGo NSIS 必写）
//     时固定用 `%LOCALAPPDATA%\pyxidanthera`，
//     避免 NSIS 卸载的 `RMDir /r "$INSTDIR"` 删除安装目录内的用户数据；便携 zip
//     （无 Uninstall.exe）优先用 exe 同级 `pyxidanthera/{data,config}`，
//     不可写才回退同一固定目录。`LOCALAPPDATA` 缺失时回退 home。
//   - release + macOS：`~/Library/Application Support/pyxidanthera/{data,config}`；
//     不用 exe 同级：.app bundle 签名/公证后只读，写入必失败。
//   - release + Linux（及其它 Unix）：遵循 XDG，data 与 config 分开：
//     `$XDG_DATA_HOME/pyxidanthera/data`（默认 `~/.local/share/pyxidanthera/data`）、
//     `$XDG_CONFIG_HOME/pyxidanthera/config`（默认 `~/.config/pyxidanthera/config`）。
//
// 目录创建失败只记日志不中断——后续真正读写（DB / 设置保存）会再次失败并把错误
// 暴露给调用方（对齐 Rust 的 eprintln 语义）。
package paths

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// AppName 是应用目录名与默认输出目录的最后一段。
const AppName = "pyxidanthera"

const legacyAppName = "pixiv-tool"

// Paths 聚合应用数据/配置/日志目录，对应 Rust `AppPaths`。
type Paths struct {
	// DataDir 是用户数据根（DB、缓存、译文、日志）。
	DataDir string
	// ConfigDir 是设置、账户索引与登录 profile 根。
	ConfigDir string
	// LogsDir 恒为 DataDir/logs。
	LogsDir string
}

// AppPaths 计算应用目录并确保 data/config/logs 三个目录存在。
//
// dev 由调用方决定（MyGo 侧为 `mygo.IsDev()`）；本包不 import mygo，保持基础层
// 无宿主依赖。目录创建失败仅记 warn 日志，不返回错误（与 Rust 一致）。
func AppPaths(dev bool) Paths {
	if dev {
		return devPaths(repoRoot())
	}
	p := releasePaths(AppName)
	ensureDir(p.DataDir)
	ensureDir(p.ConfigDir)
	ensureDir(p.LogsDir)
	return p
}

// LegacyCandidates 返回首次启动可检查的旧版目录，计算过程中不创建目录。
func LegacyCandidates() []Paths {
	if runtime.GOOS != "windows" {
		return []Paths{releasePaths(legacyAppName)}
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	candidates := []Paths{
		pathsAt(exeDir()),
		pathsAt(filepath.Join(windowsLocalRoot(localAppData, homeDir()), legacyAppName)),
	}
	if localAppData != "" {
		candidates = append(candidates, pathsAt(filepath.Join(localAppData, "Programs", "Pixiv Tool")))
	}
	if programFiles := os.Getenv("ProgramFiles"); programFiles != "" {
		candidates = append(candidates, pathsAt(filepath.Join(programFiles, "Pixiv Tool")))
	}
	return candidates
}

func releasePaths(name string) Paths {
	switch runtime.GOOS {
	case "windows":
		return pathsAt(windowsBaseDir(exeDir(), os.Getenv("LOCALAPPDATA"), homeDir()))
	case "darwin":
		return pathsAt(filepath.Join(homeDir(), "Library", "Application Support", name))
	default:
		dataDir := filepath.Join(xdgRoot("XDG_DATA_HOME", filepath.Join(homeDir(), ".local", "share"), name), "data")
		configDir := filepath.Join(xdgRoot("XDG_CONFIG_HOME", filepath.Join(homeDir(), ".config"), name), "config")
		return Paths{DataDir: dataDir, ConfigDir: configDir, LogsDir: filepath.Join(dataDir, "logs")}
	}
}

// devPaths 按给定仓库根构造 dev 目录并确保存在（抽出以便测试不碰真实仓库数据）。
func devPaths(root string) Paths {
	p := pathsAt(root)
	ensureDir(p.DataDir)
	ensureDir(p.ConfigDir)
	ensureDir(p.LogsDir)
	return p
}

func pathsAt(root string) Paths {
	dataDir := filepath.Join(root, "data")
	configDir := filepath.Join(root, "config")
	logsDir := filepath.Join(dataDir, "logs")
	return Paths{DataDir: dataDir, ConfigDir: configDir, LogsDir: logsDir}
}

// DefaultOutputDir 返回默认输出目录 `~/Downloads/pyxidanthera`（跨平台统一；
// 用户可在设置页自改），对应 Rust `default_output_dir`。
func DefaultOutputDir() string {
	return filepath.Join(homeDir(), "Downloads", AppName)
}

// AnchorOutputDir 把用户输出目录锚定为绝对路径：绝对路径原样返回，相对路径
// 锚定 dataDir（SPEC §4.4；抓取任务与译文导出共用同一语义）。
func AnchorOutputDir(outputDir, dataDir string) string {
	if filepath.IsAbs(outputDir) {
		return outputDir
	}
	return filepath.Join(dataDir, outputDir)
}

// SettingsFile 返回 `<config>/settings.json`。
func (p Paths) SettingsFile() string {
	return filepath.Join(p.ConfigDir, "settings.json")
}

// AccountsFile 返回 `<config>/accounts.json`（账户索引，不含 cookie）。
func (p Paths) AccountsFile() string {
	return filepath.Join(p.ConfigDir, "accounts.json")
}

// DBFile 返回 `<data>/app.db`（SQLite 主库）。
func (p Paths) DBFile() string {
	return filepath.Join(p.DataDir, "app.db")
}

// LogFile 返回 `<data>/logs/app.log`。
func (p Paths) LogFile() string {
	return filepath.Join(p.LogsDir, "app.log")
}

// AvatarCacheDir 返回 `<data>/cache`，头像原图与图片缓存共用该根。
func (p Paths) AvatarCacheDir() string {
	return filepath.Join(p.DataDir, "cache")
}

// ImageCacheDir 返回 `<data>/cache/img`（pximg 代理磁盘缓存）。
func (p Paths) ImageCacheDir() string {
	return filepath.Join(p.DataDir, "cache", "img")
}

// UgoiraCacheDir 返回 `<data>/cache/img/ugoira/<artworkID>`（动图帧与 manifest）。
func (p Paths) UgoiraCacheDir(artworkID int64) string {
	return filepath.Join(p.ImageCacheDir(), "ugoira", strconv.FormatInt(artworkID, 10))
}

// TranslationsDir 返回 `<data>/translations`，clear_cache("translation") 的删除目标。
func (p Paths) TranslationsDir() string {
	return filepath.Join(p.DataDir, "translations")
}

// TranslationV2Dir 返回 `<data>/translations/v2`（v2 Job 目录根）。
func (p Paths) TranslationV2Dir() string {
	return filepath.Join(p.TranslationsDir(), "v2")
}

// LegacyTranslationDir 返回 `<data>/translations/<novelID>`（v1 只读旧缓存目录）。
func (p Paths) LegacyTranslationDir(novelID int64) string {
	return filepath.Join(p.TranslationsDir(), strconv.FormatInt(novelID, 10))
}

// LoginWebviewProfileDir 返回 `<config>/login-webview-profile`（WebView2 登录 profile）。
func (p Paths) LoginWebviewProfileDir() string {
	return filepath.Join(p.ConfigDir, "login-webview-profile")
}

// LoginBrowserProfileDir 返回 `<config>/login-browser-profile`（Chromium --user-data-dir）。
func (p Paths) LoginBrowserProfileDir() string {
	return filepath.Join(p.ConfigDir, "login-browser-profile")
}

// RecaptchaProfileDir 返回 `<config>/recaptcha-webview-profile`（持久保留，不清空）。
func (p Paths) RecaptchaProfileDir() string {
	return filepath.Join(p.ConfigDir, "recaptcha-webview-profile")
}

// FallbackImageCacheDir 返回 `<系统临时目录>/pixiv-tool-img-cache`：AppState 未就绪时
// `pixiv-img` 协议的兜底缓存位置。
func FallbackImageCacheDir() string {
	return filepath.Join(os.TempDir(), "pixiv-tool-img-cache")
}

// ensureDir 创建目录；失败仅记 warn（与 Rust 的 eprintln 一致）。
func ensureDir(dir string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Warn("创建目录失败", "dir", dir, "err", err)
	}
}

// homeDir 返回用户 home：Windows 优先 USERPROFILE，兼容 HOMEDRIVE+HOMEPATH；
// 其它平台读 HOME；都拿不到时返回 "."（与 Rust 一致）。
func homeDir() string {
	if runtime.GOOS == "windows" {
		if home := os.Getenv("USERPROFILE"); home != "" {
			return home
		}
		drive := os.Getenv("HOMEDRIVE")
		path := os.Getenv("HOMEPATH")
		if drive != "" && path != "" {
			return drive + path
		}
		return "."
	}
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	return "."
}

// exeDir 返回可执行文件所在目录；失败回退 "."（与 Rust current_exe 的处理一致）。
func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// windowsBaseDir 实现 Windows release 的数据根判定，顺序即语义：
//
//  1. 安装态（exe 同级存在 `Uninstall.exe`，MyGo NSIS 必写）→ 固定目录
//     `LOCALAPPDATA/pyxidanthera`（缺失时 home）。NSIS 默认装到
//     `%LOCALAPPDATA%\Programs\...`（当前用户可写），但卸载段是
//     `RMDir /r "$INSTDIR"`；若继续用「exe 同级可写即 portable」，用户数据会
//     随卸载被整目录删除。固定目录与旧 MSI 版同名，自动复用既有用户数据。
//  2. 便携态（无 `Uninstall.exe`）：exe 同级的 data 与 config 都能创建 → exe
//     目录，保持 zip 解压即用；否则回退固定目录（如解压到只读位置）。
//
// 注意 Rust `all` 的短路语义：data 创建失败则不再尝试 config。
func windowsBaseDir(exeDir, localAppData, home string) string {
	installed := fileExists(filepath.Join(exeDir, "Uninstall.exe"))
	return windowsBaseDirWith(exeDir, installed, localAppData, home)
}

// windowsBaseDirWith 是判定核心；installed 由调用方检测，便于覆盖四种分支。
func windowsBaseDirWith(exeDir string, installed bool, localAppData, home string) string {
	if installed {
		return windowsFixedBase(localAppData, home)
	}
	portable := filepath.Join(exeDir, AppName)
	if portableDirsWritable(portable) {
		return portable
	}
	return windowsFixedBase(localAppData, home)
}

// portableDirsWritable 尝试创建 exe 同级的 data 与 config；保持 Rust `all` 的
// 短路语义：data 失败则不再尝试 config。
func portableDirsWritable(exeDir string) bool {
	for _, dir := range []string{
		filepath.Join(exeDir, "data"),
		filepath.Join(exeDir, "config"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false
		}
	}
	return true
}

// windowsFixedBase 返回安装态或被卸载器覆盖风险时的固定数据根；
// LOCALAPPDATA 缺失时回退 home（对齐旧 Rust 的 `var_os("LOCALAPPDATA").unwrap_or_else(home)`）。
func windowsFixedBase(localAppData, home string) string {
	return filepath.Join(windowsLocalRoot(localAppData, home), AppName)
}

func windowsLocalRoot(localAppData, home string) string {
	if localAppData == "" {
		return home
	}
	return localAppData
}

// fileExists 判断路径是否存在（含目录）；任何 stat 失败都视为不存在。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// repoRoot 推断 dev 模式的仓库根：优先用编译期写入本文件的绝对路径；若源码
// 路径被 -trimpath 抹平，则从 cwd 向上找 go.mod。`mygo build` 带 -trimpath 但
// 那只影响 release，dev 构建保留绝对路径。
func repoRoot() string {
	if _, file, _, ok := runtime.Caller(0); ok {
		root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
		if isRepoRoot(root) {
			return root
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		for dir := cwd; ; dir = filepath.Dir(dir) {
			if isRepoRoot(dir) {
				return dir
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
		}
	}
	return "."
}

// isRepoRoot 用 go.mod 判定目录是否为模块根，避免把 trimpath 的相对模块路径当根。
func isRepoRoot(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil && !info.IsDir()
}

// xdgRoot 计算 XDG 根：环境变量非空时用它，否则用 fallback。
func xdgRoot(env, fallback, name string) string {
	if value := os.Getenv(env); value != "" {
		return filepath.Join(value, name)
	}
	return filepath.Join(fallback, name)
}
