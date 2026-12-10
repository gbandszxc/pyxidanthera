// Package update 封装 MyGo 内置更新器（Ed25519 签名校验 + 增量更新），并提供
// 应用内更新所需的检查 / 下载 / 取消 / 安装状态机。
//
// 前端 IPC 契约保持 Rust 版 `Update` 服务的五个方法不变，但底层流程由 MyGo
// 取代 Rust 自写的「从 GitHub Release 挑资产 + 下载 + 打开安装器」：
//
//   - Check 调用 mygo.Updater.Check，返回新版本或「已是最新」；
//   - Download 调用 (*mygo.Update).Install：下载（优先增量，失败自动回退完整
//     归档）、校验签名、把新版文件写到磁盘；进度按 Rust 的参数（200ms 节流 +
//     2s 滑动窗口算速率）经回调推送；
//   - Install 调用 mygo.App.Relaunch：磁盘文件已替换，重启后生效（ADR 0040
//     的「系统交接成功后退出」语义）。
//
// 下载状态只存在内存，进程退出即丢弃；失败下载的临时目录由 MyGo 自己清理。
package update

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
)

// Version 是当前应用版本，默认 "dev"。
//
// 发布构建可用 `-ldflags "-X github.com/gbandszxc/Pyxidanthera/internal/update.Version=1.3.11"`
// 注入；未注入时回退到 MyGo 的 App.Version()（即 mygo.config.ts 的 version），
// 保证与控制 MyGo 更新器比较的版本号一致。
var Version = "dev"

const (
	// releasesURL 是发布列表页（无更新时的跳转目标，也是 OpenDirectory 的
	// 回退目标，与 Rust 的 RELEASES_URL 一致）。
	releasesURL = "https://github.com/gbandszxc/Pyxidanthera/releases"
	// appSlug 是 MyGo 产物使用的 ASCII 名称（对齐 mygo.config.ts 的 slug），用于
	// 生成展示用的更新归档文件名。
	appSlug = "pyxidanthera"
	// progressInterval 是进度推送的最小间隔（照搬 Rust：200ms）。
	progressInterval = 200 * time.Millisecond
	// speedWindow 是速率滑动窗口（照搬 Rust：2s）。
	speedWindow = 2 * time.Second
)

var (
	errUnsupportedInstall = errors.New("无法识别当前安装包类型，请从发布页选择安装包")
	errCheckCancelled     = errors.New("更新检查已取消")
	errCheckFailed        = errors.New("无法访问 GitHub 发布页")
	errInvalidVersion     = errors.New("更新版本无效")
	errVersionNotNewer    = errors.New("更新版本必须高于当前版本")
	errDownloadInProgress = errors.New("已有更新下载正在进行")
	errNoPendingUpdate    = errors.New("请先检查更新，再下载更新包")
	errVersionChanged     = errors.New("更新版本已变化，请重新检查更新")
	errDownloadCancelled  = errors.New("更新下载已取消")
	errSignatureMismatch  = errors.New("更新包签名校验失败，请重新下载")
	errDownloadFailed     = errors.New("更新下载失败，请检查网络或稍后重试")
	errNoDownloadedUpdate = errors.New("尚无已下载的更新包，请先下载")
	errInvalidReleasesURL = errors.New("发布页地址无效")
	errOpenReleasesFailed = errors.New("无法打开发布页，请手动访问")
)

// Updater 是 MyGo 更新器的测试接缝；生产实现直接调用 mygo.Updater。
type Updater interface {
	// Enabled 报告当前构建是否具备自我更新能力（含安装位置可写）。
	Enabled() bool
	// Check 返回比当前版本新的版本；已是最新时返回 (nil, nil)。
	Check(ctx context.Context) (Release, error)
}

// Release 是一个可安装的新版本。
type Release interface {
	// Version 返回新版本号（通常不带 v 前缀）。
	Version() string
	// Install 下载（优先增量，失败自动回退整包）、校验签名并替换磁盘上的
	// 应用文件；运行中的应用不受影响。progress 可能被调用多次，增量失败
	// 回退整包时会从 0 重新上报。
	Install(ctx context.Context, progress func(downloaded, total int64)) error
}

// Option 配置更新服务的可选依赖。
type Option func(*Service)

// WithUpdater 注入 MyGo 更新器（测试用 fake；生产默认即 mygo.Updater）。
func WithUpdater(updater Updater) Option {
	return func(s *Service) { s.updater = updater }
}

// WithCurrentVersion 注入当前版本号来源（用于更新检查结果与下载版本校验）。
func WithCurrentVersion(current func() string) Option {
	return func(s *Service) { s.currentVersion = current }
}

// WithOpenExternal 注入打开外链的宿主能力（用于打开发布页）。
func WithOpenExternal(open func(url string) error) Option {
	return func(s *Service) { s.openExternal = open }
}

// WithRelaunch 注入「退出并重启」的宿主能力（安装后调用）。
func WithRelaunch(relaunch func()) Option {
	return func(s *Service) { s.relaunch = relaunch }
}

// Service 是应用内更新的领域服务：检查、下载（含进度与取消）、安装、打开发布页。
// 同一时刻只允许一个下载；下载结果只保存在内存里。
type Service struct {
	updater        Updater
	currentVersion func() string
	openExternal   func(url string) error
	relaunch       func()

	mu        sync.Mutex
	pending   Release          // 最近一次 Check 发现的新版本，供 Download 使用
	active    *downloadSession // 进行中的下载
	completed *completedUpdate // 已成功替换磁盘文件、等待 Relaunch 的版本
}

// completedUpdate 是一次成功下载（即已安装到磁盘）的结果。
type completedUpdate struct {
	version string
	result  contract.UpdateDownloadResult
}

// downloadSession 是一次进行中的下载，Cancel 通过取消其 context 中止。
type downloadSession struct {
	cancel context.CancelFunc
}

// New 创建更新服务。默认依赖 MyGo 宿主单例（Updater / Shell / App），可用选项替换。
func New(opts ...Option) *Service {
	s := &Service{
		updater:        mygoUpdater{},
		currentVersion: defaultCurrentVersion,
		openExternal:   mygo.Shell.OpenExternal,
		relaunch:       func() { mygo.App.Relaunch() },
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Check 检查是否有新的稳定版；有更新时记住该版本供 Download 使用。
//
// 形状与 Rust 一致：无更新时 latest_version 等于 current_version、release_url
// 指向发布列表；有更新时 release_url 指向该 tag 的发布页。package_type 在
// MyGo 下没有对应概念，保持 null（前端只用它做开发预览）。
func (s *Service) Check(ctx context.Context) (contract.UpdateCheckInfo, error) {
	current := normalizeVersion(s.currentVersion())
	info := contract.UpdateCheckInfo{
		CurrentVersion: current,
		Platform:       platformKey(),
	}
	if !s.updater.Enabled() {
		// MyGo 的 ErrUpdatesDisabled 覆盖开发构建 / 未配置更新 / 安装位置不可写，
		// 统一映射为 Rust「无法识别安装包类型」的等价文案。
		return contract.UpdateCheckInfo{}, errUnsupportedInstall
	}
	release, err := s.updater.Check(ctx)
	if err != nil {
		return contract.UpdateCheckInfo{}, mapCheckError(err)
	}
	if release == nil {
		info.LatestVersion = current
		info.ReleaseURL = releasesURL
		s.mu.Lock()
		s.pending = nil
		s.mu.Unlock()
		return info, nil
	}
	latest := normalizeVersion(release.Version())
	s.mu.Lock()
	s.pending = release
	s.mu.Unlock()
	info.HasUpdate = true
	info.LatestVersion = latest
	// MyGo 的 GitHub 源默认 tagPrefix 为 "v"（release.yml 也以 v 打 tag）。
	info.ReleaseURL = releasesURL + "/tag/v" + latest
	return info, nil
}

// Download 下载并安装指定版本（MyGo 的 Install 同时完成下载、验签与写盘）。
//
// 进度回调按 Rust 参数节流（200ms）并用 2s 滑动窗口计算速率；phase 只取
// "downloading"。同一版本下载成功后重复调用直接返回成功，不重复下载。
func (s *Service) Download(ctx context.Context, version string, progress func(contract.UpdateProgress) error) (contract.UpdateDownloadResult, error) {
	requested, err := validateDownloadVersion(version, s.currentVersion())
	if err != nil {
		return contract.UpdateDownloadResult{}, err
	}
	if progress == nil {
		progress = func(contract.UpdateProgress) error { return nil }
	}

	s.mu.Lock()
	if s.active != nil {
		s.mu.Unlock()
		return contract.UpdateDownloadResult{}, errDownloadInProgress
	}
	if s.completed != nil && s.completed.version == requested {
		result := s.completed.result
		s.mu.Unlock()
		return result, nil
	}
	release := s.pending
	if release == nil {
		s.mu.Unlock()
		return contract.UpdateDownloadResult{}, errNoPendingUpdate
	}
	if normalizeVersion(release.Version()) != requested {
		s.mu.Unlock()
		return contract.UpdateDownloadResult{}, errVersionChanged
	}
	downloadCtx, cancel := context.WithCancel(ctx)
	session := &downloadSession{cancel: cancel}
	s.active = session
	s.mu.Unlock()

	tracker := newProgressTracker(time.Now, progress, updateFileName(requested))
	tracker.initial()
	installErr := release.Install(downloadCtx, tracker.observe)
	finished := downloadCtx.Err() != nil
	if installErr == nil {
		tracker.finish()
	}

	s.mu.Lock()
	if s.active == session {
		s.active = nil
	}
	if installErr == nil {
		s.completed = &completedUpdate{version: requested}
		s.pending = nil
	}
	s.mu.Unlock()
	cancel()

	if installErr != nil {
		return contract.UpdateDownloadResult{}, mapDownloadError(installErr, finished)
	}
	return contract.UpdateDownloadResult{}, nil
}

// Install 重启应用让已下载的新版本生效。MyGo 的 Install 已替换磁盘文件，
// 这里只需要 Relaunch（ADR 0040：交接成功后当前进程退出）。
func (s *Service) Install(ctx context.Context) error {
	s.mu.Lock()
	completed := s.completed != nil
	s.mu.Unlock()
	if !completed {
		return errNoDownloadedUpdate
	}
	s.relaunch()
	return nil
}

// Cancel 取消进行中的下载；没有进行中的下载时与 Rust 一致，返回 nil。
func (s *Service) Cancel() error {
	s.mu.Lock()
	session := s.active
	s.mu.Unlock()
	if session != nil {
		session.cancel()
	}
	return nil
}

// OpenDirectory 打开最新发布页。
//
// 语义变化：MyGo 没有「下载到本地目录、由用户运行安装器」这一步，因此不再
// 在文件管理器中定位安装包，而是打开发布页作为手动安装的回退入口。
func (s *Service) OpenDirectory() error {
	if err := validateExternalURL(releasesURL); err != nil {
		return errInvalidReleasesURL
	}
	if err := s.openExternal(releasesURL); err != nil {
		return errOpenReleasesFailed
	}
	return nil
}

// mygoUpdater 是 Updater 的生产实现。
type mygoUpdater struct{}

func (mygoUpdater) Enabled() bool { return mygo.Updater.Enabled() }

func (mygoUpdater) Check(ctx context.Context) (Release, error) {
	up, err := mygo.Updater.Check(ctx)
	if err != nil || up == nil {
		return nil, err
	}
	return mygoRelease{update: up}, nil
}

// mygoRelease 把 *mygo.Update 适配成 Release。
type mygoRelease struct {
	update *mygo.Update
}

func (r mygoRelease) Version() string { return r.update.Version }

func (r mygoRelease) Install(ctx context.Context, progress func(downloaded, total int64)) error {
	return r.update.Install(ctx, progress)
}

// defaultCurrentVersion 先采用 ldflags 注入的 Version，否则用 MyGo 打包版本。
func defaultCurrentVersion() string {
	if Version != "" && Version != "dev" {
		return Version
	}
	if version := mygo.App.Version(); version != "" {
		return version
	}
	return Version
}

// platformKey 对齐更新清单的 OS 取值：macOS 返回 "macos"（Go 的
// runtime.GOOS 是 "darwin"），其余平台原样。
func platformKey() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

// updateFileName 生成展示用的更新归档名。
//
// MyGo 不向前端暴露清单里的真实 URL，这里按 MyGo 产物命名规则给出当前平台
// 的归档名（仅用于 UI 展示；macOS 通用构建会显示具体架构名）。
func updateFileName(version string) string {
	return fmt.Sprintf("%s-%s-%s-%s.tar.gz", appSlug, version, runtime.GOOS, runtime.GOARCH)
}

// validateDownloadVersion 复刻 Rust 的下载前校验：只接受不带 v 前缀的稳定
// 三段版本，且必须高于当前版本。
func validateDownloadVersion(version, current string) (string, error) {
	if strings.HasPrefix(version, "v") || !isStableTag(version) {
		return "", errInvalidVersion
	}
	if compareVersions(version, current) <= 0 {
		return "", errVersionNotNewer
	}
	return version, nil
}

// normalizeVersion 去掉前导 v（无前缀原样返回）。
func normalizeVersion(version string) string {
	return strings.TrimPrefix(version, "v")
}

// isStableTag 判定 `^v?\d+\.\d+\.\d+$`（恰好三段非空纯数字），与 Rust 一致。
func isStableTag(tag string) bool {
	parts := strings.Split(normalizeVersion(tag), ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	return true
}

// compareVersions 语义化版本比较：按 `.` 分段转 u64 逐段比较，段数不齐按 0
// 补齐（1.2 == 1.2.0）；无法解析的段按 0（与 Rust `parse().unwrap_or(0)` 一致）。
func compareVersions(a, b string) int {
	left := versionSegments(a)
	right := versionSegments(b)
	length := max(len(left), len(right))
	for i := range length {
		var l, r uint64
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		switch {
		case l < r:
			return -1
		case l > r:
			return 1
		}
	}
	return 0
}

// versionSegments 把版本号拆成 u64 段，解析失败的段取 0。
func versionSegments(version string) []uint64 {
	parts := strings.Split(normalizeVersion(version), ".")
	segments := make([]uint64, len(parts))
	for i, part := range parts {
		segments[i], _ = strconv.ParseUint(part, 10, 64)
	}
	return segments
}

// mapCheckError 把 MyGo 更新器的错误映射为中文文案。
func mapCheckError(err error) error {
	switch {
	case errors.Is(err, mygo.ErrUpdatesDisabled):
		return errUnsupportedInstall
	case errors.Is(err, context.Canceled):
		return errCheckCancelled
	default:
		return errCheckFailed
	}
}

// mapDownloadError 把 Install 的错误映射为中文文案；cancelled 表示调用方的
// context 已取消（用户取消或页面关闭通道）。
func mapDownloadError(err error, cancelled bool) error {
	switch {
	case cancelled, errors.Is(err, context.Canceled):
		return errDownloadCancelled
	case strings.Contains(err.Error(), "not signed with the app's key"):
		return errSignatureMismatch
	default:
		return errDownloadFailed
	}
}

// validateExternalURL 只允许带主机名的 http/https 地址（打开发布页前的边界校验）。
func validateExternalURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("不支持的协议: %s", parsed.Scheme)
	}
	if parsed.Host == "" {
		return errors.New("缺少主机名")
	}
	return nil
}

// progressSample 是速率窗口里的一个采样点。
type progressSample struct {
	at    time.Time
	bytes int64
}

// progressTracker 负责节流推送、滑动窗口速率计算与通道关闭后停止发送。
type progressTracker struct {
	now      func() time.Time
	emit     func(contract.UpdateProgress) error
	fileName string
	lastEmit time.Time
	samples  []progressSample
	lastSeen int64
	total    int64
	stopped  bool
}

// newProgressTracker 创建跟踪器，首个采样点为 (now, 0)，与 Rust 一致。
func newProgressTracker(now func() time.Time, emit func(contract.UpdateProgress) error, fileName string) *progressTracker {
	at := now()
	return &progressTracker{
		now:      now,
		emit:     emit,
		fileName: fileName,
		lastEmit: at,
		samples:  []progressSample{{at: at}},
	}
}

// initial 在下载开始前推送一条 0 进度（Rust 的 emit("downloading", 0, 0.0)）。
func (t *progressTracker) initial() {
	t.send(0, 0, 0)
}

// observe 是 Install 的进度回调：按 200ms 节流，按 2s 滑动窗口计算平均速率。
//
// 增量更新失败回退整包时 MyGo 会从 0 重新上报，此时清空窗口，避免速率出现
// 负值。
func (t *progressTracker) observe(downloaded, total int64) {
	if t.stopped {
		return
	}
	if downloaded < 0 {
		downloaded = 0
	}
	if total < 0 {
		total = 0
	}
	t.total = total
	now := t.now()
	if downloaded < t.lastSeen {
		t.samples = []progressSample{{at: now, bytes: downloaded}}
	}
	t.lastSeen = downloaded
	if now.Sub(t.lastEmit) < progressInterval {
		return
	}
	t.samples = append(t.samples, progressSample{at: now, bytes: downloaded})
	for len(t.samples) > 2 && now.Sub(t.samples[1].at) > speedWindow {
		t.samples = t.samples[1:]
	}
	start := t.samples[0]
	elapsed := now.Sub(start.at).Seconds()
	if elapsed < 0.001 {
		elapsed = 0.001
	}
	speed := float64(downloaded-start.bytes) / elapsed
	t.lastEmit = now
	t.send(uint64(downloaded), uint64(total), speed)
}

// finish 在下载成功后推送终态（不受节流限制，速率为 0，与 Rust 一致）。
func (t *progressTracker) finish() {
	t.send(uint64(t.lastSeen), uint64(t.total), 0)
}

// send 推送一条进度；通道已关闭（或任何发送失败）后停止后续发送。
func (t *progressTracker) send(downloaded, total uint64, speed float64) {
	if t.stopped {
		return
	}
	err := t.emit(contract.UpdateProgress{
		Phase:          "downloading",
		FileName:       t.fileName,
		Downloaded:     downloaded,
		Total:          total,
		BytesPerSecond: speed,
	})
	if err != nil {
		t.stopped = true
	}
}
