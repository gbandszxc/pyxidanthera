package update

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
)

// fakeUpdater 是 Updater 的测试替身。
type fakeUpdater struct {
	enabled    bool
	release    Release
	err        error
	checkCalls int
}

func (f *fakeUpdater) Enabled() bool { return f.enabled }

func (f *fakeUpdater) Check(ctx context.Context) (Release, error) {
	f.checkCalls++
	return f.release, f.err
}

// fakeRelease 是 Release 的测试替身。
type fakeRelease struct {
	version string
	install func(ctx context.Context, progress func(downloaded, total int64)) error
	calls   int
}

func (r *fakeRelease) Version() string { return r.version }

func (r *fakeRelease) Install(ctx context.Context, progress func(downloaded, total int64)) error {
	r.calls++
	if r.install == nil {
		return nil
	}
	return r.install(ctx, progress)
}

// newCheckedService 构造注入了 fake 更新器的服务，并先执行一次 Check 以记住待安装版本。
func newCheckedService(t *testing.T, current string, release Release, extra ...Option) *Service {
	t.Helper()
	opts := []Option{
		WithUpdater(&fakeUpdater{enabled: true, release: release}),
		WithCurrentVersion(func() string { return current }),
	}
	opts = append(opts, extra...)
	service := New(opts...)
	if _, err := service.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	return service
}

func TestCheckShapes(t *testing.T) {
	current := func() string { return "1.3.11" }

	t.Run("已是最新", func(t *testing.T) {
		service := New(WithUpdater(&fakeUpdater{enabled: true}), WithCurrentVersion(current))
		info, err := service.Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		want := contract.UpdateCheckInfo{
			CurrentVersion: "1.3.11",
			LatestVersion:  "1.3.11",
			ReleaseURL:     releasesURL,
			Platform:       platformKey(),
		}
		if info != want {
			t.Fatalf("info = %+v, want %+v", info, want)
		}
	})

	t.Run("有更新", func(t *testing.T) {
		service := New(
			WithUpdater(&fakeUpdater{enabled: true, release: &fakeRelease{version: "1.4.0"}}),
			WithCurrentVersion(current),
		)
		info, err := service.Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		want := contract.UpdateCheckInfo{
			HasUpdate:      true,
			CurrentVersion: "1.3.11",
			LatestVersion:  "1.4.0",
			ReleaseURL:     releasesURL + "/tag/v1.4.0",
			Platform:       platformKey(),
		}
		if info != want {
			t.Fatalf("info = %+v, want %+v", info, want)
		}
		if service.pending == nil {
			t.Fatal("有更新时未记住待安装版本")
		}
	})

	t.Run("tag 带 v 前缀时展示去掉 v", func(t *testing.T) {
		service := New(
			WithUpdater(&fakeUpdater{enabled: true, release: &fakeRelease{version: "v1.4.0"}}),
			WithCurrentVersion(current),
		)
		info, err := service.Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if info.LatestVersion != "1.4.0" || info.ReleaseURL != releasesURL+"/tag/v1.4.0" {
			t.Fatalf("info = %+v", info)
		}
	})

	t.Run("无更新时清除上次待安装版本", func(t *testing.T) {
		service := newCheckedService(t, "1.3.11", &fakeRelease{version: "1.4.0"})
		service.updater = &fakeUpdater{enabled: true}
		info, err := service.Check(context.Background())
		if err != nil || info.HasUpdate {
			t.Fatalf("Check = %+v, %v", info, err)
		}
		if service.pending != nil {
			t.Fatal("无更新时仍保留待安装版本")
		}
	})
}

func TestCheckErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		updater    *fakeUpdater
		want       error
		wantChecks int
	}{
		{
			name:       "构建未启用更新",
			updater:    &fakeUpdater{enabled: false},
			want:       errUnsupportedInstall,
			wantChecks: 0,
		},
		{
			name:       "检查时报告更新未启用",
			updater:    &fakeUpdater{enabled: true, err: mygo.ErrUpdatesDisabled},
			want:       errUnsupportedInstall,
			wantChecks: 1,
		},
		{
			name:       "检查被取消",
			updater:    &fakeUpdater{enabled: true, err: context.Canceled},
			want:       errCheckCancelled,
			wantChecks: 1,
		},
		{
			name:       "网络错误",
			updater:    &fakeUpdater{enabled: true, err: errors.New("dial tcp: connection refused")},
			want:       errCheckFailed,
			wantChecks: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := New(WithUpdater(tc.updater), WithCurrentVersion(func() string { return "1.3.11" }))
			if _, err := service.Check(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("Check 错误 = %v, want %v", err, tc.want)
			}
			if tc.updater.checkCalls != tc.wantChecks {
				t.Fatalf("Check 调用次数 = %d, want %d", tc.updater.checkCalls, tc.wantChecks)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.3", 0},
		{"1.2.4", "1.2.3", 1},
		{"1.3.0", "1.2.9", 1},
		{"2.0.0", "1.9.9", 1},
		{"0.9.9", "1.0.0", -1},
		{"1.2", "1.2.0", 0},
		{"1.2.0", "1.2", 0},
		{"1.2", "1.2.1", -1},
		{"1.2.3.1", "1.2.3", 1},
		{"1.0.0.0", "1.0.0", 0},
		{"v1.2.3", "1.2.3", 0},
		{"v1.2.3", "v1.2.4", -1},
		{"1.2.x", "1.2.0", 0},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestIsStableTag(t *testing.T) {
	cases := []struct {
		tag  string
		want bool
	}{
		{"v1.2.3", true},
		{"1.2.3", true},
		{"v0.0.1", true},
		{"v1.2.3-beta.1", false},
		{"1.2.3-rc.1", false},
		{"abc", false},
		{"1.2", false},
		{"1.2.3.4", false},
		{"v", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isStableTag(tc.tag); got != tc.want {
			t.Errorf("isStableTag(%q) = %v, want %v", tc.tag, got, tc.want)
		}
	}
}

func TestDownloadVersionValidation(t *testing.T) {
	release := &fakeRelease{version: "1.4.0"}
	service := newCheckedService(t, "1.3.11", release)

	for _, tc := range []struct {
		version string
		want    error
	}{
		{"v1.4.0", errInvalidVersion},
		{"1.4.0-beta.1", errInvalidVersion},
		{"1.4", errInvalidVersion},
		{"1.4.0.1", errInvalidVersion},
		{"", errInvalidVersion},
		{"1.3.11", errVersionNotNewer},
		{"1.3.9", errVersionNotNewer},
	} {
		if _, err := service.Download(context.Background(), tc.version, nil); !errors.Is(err, tc.want) {
			t.Fatalf("Download(%q) 错误 = %v, want %v", tc.version, err, tc.want)
		}
	}
	if release.calls != 0 {
		t.Fatalf("版本校验失败时仍调用了 Install %d 次", release.calls)
	}

	if _, err := service.Download(context.Background(), "1.4.0", nil); err != nil {
		t.Fatalf("合法版本下载失败: %v", err)
	}
}

func TestDownloadWithoutCheck(t *testing.T) {
	service := New(
		WithUpdater(&fakeUpdater{enabled: true, release: &fakeRelease{version: "1.4.0"}}),
		WithCurrentVersion(func() string { return "1.3.11" }),
	)
	if _, err := service.Download(context.Background(), "1.4.0", nil); !errors.Is(err, errNoPendingUpdate) {
		t.Fatalf("未 Check 就 Download 的错误 = %v", err)
	}
}

func TestDownloadRejectsStaleVersion(t *testing.T) {
	service := newCheckedService(t, "1.3.11", &fakeRelease{version: "1.4.0"})
	if _, err := service.Download(context.Background(), "1.5.0", nil); !errors.Is(err, errVersionChanged) {
		t.Fatalf("版本不一致时的错误 = %v", err)
	}
}

func TestDownloadCompletedIsIdempotent(t *testing.T) {
	release := &fakeRelease{
		version: "1.4.0",
		install: func(ctx context.Context, progress func(int64, int64)) error {
			progress(100, 100)
			return nil
		},
	}
	service := newCheckedService(t, "1.3.11", release)

	result, err := service.Download(context.Background(), "1.4.0", nil)
	if err != nil {
		t.Fatalf("首次下载失败: %v", err)
	}
	if result != (contract.UpdateDownloadResult{}) {
		t.Fatalf("result = %+v, want 空路径与空包类型", result)
	}

	again, err := service.Download(context.Background(), "1.4.0", nil)
	if err != nil {
		t.Fatalf("重复下载失败: %v", err)
	}
	if again != result {
		t.Fatalf("重复下载结果 = %+v, want %+v", again, result)
	}
	if release.calls != 1 {
		t.Fatalf("重复下载调用了 Install %d 次, want 1", release.calls)
	}

	if err := service.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
}

func TestDownloadIsExclusiveAndCancellable(t *testing.T) {
	var installs atomic.Int32
	started := make(chan struct{})
	release := &fakeRelease{
		version: "1.4.0",
		install: func(ctx context.Context, progress func(int64, int64)) error {
			if installs.Add(1) == 1 {
				progress(1, 10)
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			progress(10, 10)
			return nil
		},
	}
	service := newCheckedService(t, "1.3.11", release)

	firstErr := make(chan error, 1)
	go func() {
		_, err := service.Download(context.Background(), "1.4.0", nil)
		firstErr <- err
	}()
	<-started

	if _, err := service.Download(context.Background(), "1.4.0", nil); !errors.Is(err, errDownloadInProgress) {
		t.Fatalf("并发下载的错误 = %v, want %v", err, errDownloadInProgress)
	}
	if err := service.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := <-firstErr; !errors.Is(err, errDownloadCancelled) {
		t.Fatalf("取消后 Download 错误 = %v, want %v", err, errDownloadCancelled)
	}

	// 取消后互斥已释放，可以重新下载并成功。
	if _, err := service.Download(context.Background(), "1.4.0", nil); err != nil {
		t.Fatalf("重试下载失败: %v", err)
	}
	if installs.Load() != 2 {
		t.Fatalf("Install 调用次数 = %d, want 2", installs.Load())
	}
}

func TestDownloadParentContextCancels(t *testing.T) {
	started := make(chan struct{})
	release := &fakeRelease{
		version: "1.4.0",
		install: func(ctx context.Context, progress func(int64, int64)) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	service := newCheckedService(t, "1.3.11", release)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := service.Download(ctx, "1.4.0", nil)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, errDownloadCancelled) {
		t.Fatalf("父 context 取消后的错误 = %v", err)
	}

	if err := service.Cancel(); err != nil {
		t.Fatalf("空闲时 Cancel: %v", err)
	}
}

func TestDownloadErrorMapping(t *testing.T) {
	cases := []struct {
		name    string
		install error
		want    error
	}{
		{"签名校验失败", errors.New("mygo: installing the update: downloading: the update is not signed with the app's key"), errSignatureMismatch},
		{"其他失败", errors.New("mygo: installing the update: downloading: GET https://example.invalid: connection refused"), errDownloadFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			install := tc.install
			release := &fakeRelease{
				version: "1.4.0",
				install: func(ctx context.Context, progress func(int64, int64)) error {
					return install
				},
			}
			service := newCheckedService(t, "1.3.11", release)
			if _, err := service.Download(context.Background(), "1.4.0", nil); !errors.Is(err, tc.want) {
				t.Fatalf("Download 错误 = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInstallRequiresCompletedDownloadAndRelaunches(t *testing.T) {
	var relaunches atomic.Int32
	release := &fakeRelease{version: "1.4.0"}
	service := newCheckedService(t, "1.3.11", release, WithRelaunch(func() { relaunches.Add(1) }))

	if err := service.Install(context.Background()); !errors.Is(err, errNoDownloadedUpdate) {
		t.Fatalf("未下载时 Install 错误 = %v", err)
	}
	if relaunches.Load() != 0 {
		t.Fatal("未下载时触发了 Relaunch")
	}

	if _, err := service.Download(context.Background(), "1.4.0", nil); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if err := service.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if relaunches.Load() != 1 {
		t.Fatalf("Relaunch 调用次数 = %d, want 1", relaunches.Load())
	}
}

func TestOpenDirectoryOpensReleasesPage(t *testing.T) {
	var opened string
	service := New(WithOpenExternal(func(url string) error {
		opened = url
		return nil
	}))
	if err := service.OpenDirectory(); err != nil {
		t.Fatalf("OpenDirectory: %v", err)
	}
	if opened != releasesURL {
		t.Fatalf("打开地址 = %q, want %q", opened, releasesURL)
	}

	service = New(WithOpenExternal(func(string) error { return errors.New("no browser") }))
	if err := service.OpenDirectory(); !errors.Is(err, errOpenReleasesFailed) {
		t.Fatalf("打开失败时的错误 = %v", err)
	}
}

func TestProgressTrackerThrottlesAndComputesSpeed(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	var got []contract.UpdateProgress
	tracker := newProgressTracker(
		func() time.Time { return now },
		func(p contract.UpdateProgress) error {
			got = append(got, p)
			return nil
		},
		"pyxidanthera-1.4.0-linux-amd64.tar.gz",
	)
	tracker.initial()

	for _, step := range []struct {
		at         time.Duration
		downloaded int64
		total      int64
	}{
		{50 * time.Millisecond, 10, 100},
		{200 * time.Millisecond, 20, 100},
		{500 * time.Millisecond, 50, 100},
		{1 * time.Second, 100, 100},
		{2 * time.Second, 300, 1000},
		{2500 * time.Millisecond, 600, 1000},
		{3 * time.Second, 1000, 1000},
	} {
		now = base.Add(step.at)
		tracker.observe(step.downloaded, step.total)
	}
	tracker.finish()

	want := []contract.UpdateProgress{
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 0, Total: 0, BytesPerSecond: 0},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 20, Total: 100, BytesPerSecond: 100},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 50, Total: 100, BytesPerSecond: 100},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 100, Total: 100, BytesPerSecond: 100},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 300, Total: 1000, BytesPerSecond: 150},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 600, Total: 1000, BytesPerSecond: 580 / 2.3},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 1000, Total: 1000, BytesPerSecond: 380},
		{Phase: "downloading", FileName: "pyxidanthera-1.4.0-linux-amd64.tar.gz", Downloaded: 1000, Total: 1000, BytesPerSecond: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("进度条数 = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Phase != want[i].Phase || got[i].FileName != want[i].FileName ||
			got[i].Downloaded != want[i].Downloaded || got[i].Total != want[i].Total ||
			math.Abs(got[i].BytesPerSecond-want[i].BytesPerSecond) > 1e-9 {
			t.Fatalf("进度[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestProgressTrackerResetsAfterDeltaFallback(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	var got []contract.UpdateProgress
	tracker := newProgressTracker(
		func() time.Time { return now },
		func(p contract.UpdateProgress) error {
			got = append(got, p)
			return nil
		},
		"update.tar.gz",
	)
	tracker.initial()

	now = base.Add(200 * time.Millisecond)
	tracker.observe(100, 100)
	now = base.Add(400 * time.Millisecond)
	tracker.observe(0, 50) // 增量失败，回退完整归档并从 0 重报
	now = base.Add(600 * time.Millisecond)
	tracker.observe(20, 50)
	now = base.Add(800 * time.Millisecond)
	tracker.observe(50, 50)
	tracker.finish()

	want := []struct {
		downloaded uint64
		total      uint64
		speed      float64
	}{
		{0, 0, 0},
		{100, 100, 500},
		{0, 50, 0},
		{20, 50, 100},
		{50, 50, 125},
		{50, 50, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("进度条数 = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Downloaded != want[i].downloaded || got[i].Total != want[i].total ||
			math.Abs(got[i].BytesPerSecond-want[i].speed) > 1e-9 {
			t.Fatalf("进度[%d] = %+v, want %+v", i, got[i], want[i])
		}
		if got[i].BytesPerSecond < 0 {
			t.Fatalf("进度[%d] 速率为负: %f", i, got[i].BytesPerSecond)
		}
	}
}

func TestProgressTrackerStopsWhenChannelClosed(t *testing.T) {
	var sent int
	closed := errors.New("channel closed")
	tracker := newProgressTracker(time.Now, func(contract.UpdateProgress) error {
		sent++
		if sent == 2 {
			return closed
		}
		return nil
	}, "update.tar.gz")
	tracker.initial()
	tracker.observe(10, 100)
	tracker.finish()

	if sent != 2 {
		t.Fatalf("通道关闭后仍发送了 %d 条进度", sent)
	}
}
