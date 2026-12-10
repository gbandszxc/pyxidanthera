package agent

import (
	"context"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

func staticConfig(global, novel, active int) RuntimeConfig {
	return RuntimeConfig{
		GlobalConcurrency:   global,
		NovelConcurrency:    novel,
		ActiveNovels:        active,
		AdaptiveConcurrency: false,
	}
}

func adaptiveConfig(max int) RuntimeConfig {
	return RuntimeConfig{
		GlobalConcurrency:   max,
		NovelConcurrency:    4,
		ActiveNovels:        4,
		AdaptiveConcurrency: true,
	}
}

// waitPermit 在窗口内取得许可；失败返回错误（用于断言「必须等待」）。
func waitPermit(t *testing.T, scheduler *Scheduler, timeout time.Duration, novelID int64) (*ModelPermit, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return scheduler.ModelPermit(ctx, novelID)
}

// TestGlobalLimitEnforced 迁移自 Rust `global_limit_is_enforced`。
func TestGlobalLimitEnforced(t *testing.T) {
	scheduler := NewScheduler(staticConfig(2, 4, 4))
	first, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("首个许可: %v", err)
	}
	second, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("第二个许可: %v", err)
	}
	if _, err := waitPermit(t, scheduler, 50*time.Millisecond, 1); err == nil {
		t.Fatal("全局并发 2 时第三次必须等待")
	}
	first.Release()
	third, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("释放后应获得许可: %v", err)
	}
	if !third.HasPermits() {
		t.Fatal("许可应同时持有全局与单小说令牌")
	}
	third.Release()
	second.Release()
}

// TestSingleNovelLimitEvenWithGlobalCapacity 迁移自 Rust
// `single_novel_limit_is_enforced_even_with_global_capacity`。
func TestSingleNovelLimitEvenWithGlobalCapacity(t *testing.T) {
	scheduler := NewScheduler(staticConfig(8, 2, 4))
	a, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("A 首个: %v", err)
	}
	b, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("A 第二个: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := scheduler.ModelPermit(ctx, 1); err == nil {
		t.Fatal("单小说上限 2 时第三次必须等待")
	}
	// 另一本小说仍可立即获得许可（公平性：不出现一本占满）。
	other, err := waitPermit(t, scheduler, time.Second, 2)
	if err != nil {
		t.Fatalf("另一本小说不应被阻塞: %v", err)
	}
	if !other.HasPermits() {
		t.Fatal("另一本小说应获得许可")
	}
	a.Release()
	b.Release()
	other.Release()
}

// TestMultiNovelFairness 迁移自 Rust `multi_novel_fairness_never_lets_one_novel_take_everything`。
func TestMultiNovelFairness(t *testing.T) {
	scheduler := NewScheduler(staticConfig(4, 2, 4))
	var held []*ModelPermit
	for _, novelID := range []int64{1, 1} {
		permit, err := waitPermit(t, scheduler, time.Second, novelID)
		if err != nil {
			t.Fatalf("A 许可: %v", err)
		}
		held = append(held, permit)
	}
	for _, novelID := range []int64{2, 2} {
		permit, err := waitPermit(t, scheduler, time.Second, novelID)
		if err != nil {
			t.Fatalf("B 许可: %v", err)
		}
		held = append(held, permit)
	}
	if got := scheduler.AvailableGlobal(); got != 0 {
		t.Fatalf("全部许可应被占满，实际可用 %d", got)
	}
	for _, permit := range held {
		permit.Release()
	}
}

// TestDroppingPermitsReturnsCapacity 迁移自 Rust `dropping_permits_returns_capacity`。
func TestDroppingPermitsReturnsCapacity(t *testing.T) {
	scheduler := NewScheduler(staticConfig(2, 2, 2))
	permit, err := scheduler.ModelPermit(context.Background(), 1)
	if err != nil {
		t.Fatalf("取得许可: %v", err)
	}
	if got := scheduler.AvailableGlobal(); got != 1 {
		t.Fatalf("全局可用应为 1，实际 %d", got)
	}
	permit.Release()
	if got := scheduler.AvailableGlobal(); got != 2 {
		t.Fatalf("归还后全局可用应为 2，实际 %d", got)
	}
	if got, ok := scheduler.AvailableNovel(1); !ok || got != 2 {
		t.Fatalf("归还后单小说可用应为 2，实际 %d (ok=%v)", got, ok)
	}
}

// TestActiveNovelLimitAndReuse 迁移自 Rust `active_novel_limit_and_reuse_for_same_novel`。
func TestActiveNovelLimitAndReuse(t *testing.T) {
	scheduler := NewScheduler(staticConfig(4, 4, 1))
	first, err := scheduler.EnterNovel(context.Background(), 1)
	if err != nil {
		t.Fatalf("进入小说 1: %v", err)
	}
	second, err := scheduler.EnterNovel(context.Background(), 1)
	if err != nil {
		t.Fatalf("同一小说可重入: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := scheduler.EnterNovel(ctx, 2); err == nil {
		t.Fatal("活跃小说上限 1 时第二本必须排队")
	}
	first.Release()
	second.Release()
	other, err := scheduler.EnterNovel(context.Background(), 2)
	if err != nil {
		t.Fatalf("释放后可进入第二本: %v", err)
	}
	other.Release()
	if got := scheduler.ActiveNovelCount(); got != 0 {
		t.Fatalf("空条目应被清理，实际 %d", got)
	}
}

// TestCancellingWaiterDoesNotLeakPermits 迁移自 Rust `cancelling_a_waiter_does_not_leak_permits`。
func TestCancellingWaiterDoesNotLeakPermits(t *testing.T) {
	scheduler := NewScheduler(staticConfig(1, 1, 1))
	held, err := scheduler.ModelPermit(context.Background(), 1)
	if err != nil {
		t.Fatalf("持有许可: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = scheduler.ModelPermit(ctx, 1)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done
	held.Release()
	again, err := waitPermit(t, scheduler, time.Second, 1)
	if err != nil {
		t.Fatalf("取消等待者后许可必须归还: %v", err)
	}
	if !again.HasPermits() {
		t.Fatal("再次取得的许可应完整")
	}
	again.Release()
}

// TestAIMDStartsAtHalfAndClimbsToMax 迁移自 Rust `aimd_starts_at_half_and_climbs_to_max`。
func TestAIMDStartsAtHalfAndClimbsToMax(t *testing.T) {
	scheduler := NewScheduler(adaptiveConfig(4))
	if got := scheduler.CurrentGlobalCapacity(); got != 2 {
		t.Fatalf("半上限起步，实际 %d", got)
	}
	scheduler.ReportSuccess()
	if got := scheduler.CurrentGlobalCapacity(); got != 2 {
		t.Fatalf("单次成功不爬升，实际 %d", got)
	}
	scheduler.ReportSuccess()
	if got := scheduler.CurrentGlobalCapacity(); got != 4 {
		t.Fatalf("连续两次成功容量应倍增到上限，实际 %d", got)
	}
	scheduler.ReportSuccess()
	if got := scheduler.CurrentGlobalCapacity(); got != 4 {
		t.Fatalf("已到上限继续成功不应变化，实际 %d", got)
	}
}

// TestAIMDGrowthExpandsAvailablePermits 迁移自 Rust `aimd_growth_expands_immediately_available_permits`。
func TestAIMDGrowthExpandsAvailablePermits(t *testing.T) {
	scheduler := NewScheduler(adaptiveConfig(4))
	first, err := scheduler.ModelPermit(context.Background(), 1)
	if err != nil {
		t.Fatalf("首个: %v", err)
	}
	second, err := scheduler.ModelPermit(context.Background(), 1)
	if err != nil {
		t.Fatalf("第二个: %v", err)
	}
	if got := scheduler.AvailableGlobal(); got != 0 {
		t.Fatalf("初始容量 2 应被占满，实际 %d", got)
	}
	scheduler.ReportSuccess()
	scheduler.ReportSuccess()
	if got := scheduler.CurrentGlobalCapacity(); got != 4 {
		t.Fatalf("容量应爬升到 4，实际 %d", got)
	}
	third, err := waitPermit(t, scheduler, 100*time.Millisecond, 1)
	if err != nil {
		t.Fatalf("容量爬升后第三个请求应立即可得: %v", err)
	}
	third.Release()
	first.Release()
	second.Release()
}

// TestAIMDFailureHalvesCapacityReclaimingInflight 迁移自
// `aimd_failure_halves_capacity_reclaiming_inflight_permits`。
func TestAIMDFailureHalvesCapacityReclaimingInflight(t *testing.T) {
	scheduler := NewScheduler(adaptiveConfig(8))
	if got := scheduler.CurrentGlobalCapacity(); got != 4 {
		t.Fatalf("初始容量应为 4，实际 %d", got)
	}
	var permits []*ModelPermit
	for range 4 {
		permit, err := scheduler.ModelPermit(context.Background(), 1)
		if err != nil {
			t.Fatalf("取得许可: %v", err)
		}
		permits = append(permits, permit)
	}
	if got := scheduler.AvailableGlobal(); got != 0 {
		t.Fatalf("全部许可应被占满，实际 %d", got)
	}
	scheduler.ReportFailure(llm.FailureRetryable)
	if got := scheduler.CurrentGlobalCapacity(); got != 2 {
		t.Fatalf("负信号后容量应为 2，实际 %d", got)
	}
	// 先归还 2 个：被缩容欠账吞掉，可用许可仍为 0（在途 2 = 目标容量 2）。
	permits[0].Release()
	permits[1].Release()
	if got := scheduler.AvailableGlobal(); got != 0 {
		t.Fatalf("归还应被缩容欠账吞掉，实际可用 %d", got)
	}
	// 剩余 2 个归还后欠账已清，正常返还：可用 = 目标容量 2。
	permits[2].Release()
	permits[3].Release()
	if got := scheduler.AvailableGlobal(); got != 2 {
		t.Fatalf("欠账清后可用应为 2，实际 %d", got)
	}
}

// TestAIMDIgnoresNonRateFailures 迁移自 Rust `aimd_ignores_non_rate_failures`。
func TestAIMDIgnoresNonRateFailures(t *testing.T) {
	scheduler := NewScheduler(adaptiveConfig(4))
	for _, class := range []llm.FailureClass{
		llm.FailurePermanent,
		llm.FailureContentRefused,
		llm.FailureInputTooLarge,
	} {
		scheduler.ReportFailure(class)
	}
	if got := scheduler.CurrentGlobalCapacity(); got != 2 {
		t.Fatalf("与速率无关的错误不收缩容量，实际 %d", got)
	}
}

// TestAdaptiveDisabledIsStatic 迁移自 Rust `adaptive_disabled_is_static`。
func TestAdaptiveDisabledIsStatic(t *testing.T) {
	scheduler := NewScheduler(staticConfig(4, 4, 4))
	scheduler.ReportSuccess()
	scheduler.ReportSuccess()
	scheduler.ReportFailure(llm.FailureRetryable)
	if got := scheduler.CurrentGlobalCapacity(); got != 4 {
		t.Fatalf("关闭自适应时容量恒等于上限，实际 %d", got)
	}
}

// TestRuntimeConfigFromSettingsClamps 保护设置越界收敛（Rust `from_settings`）。
func TestRuntimeConfigFromSettingsClamps(t *testing.T) {
	settings := config.Default()
	got := RuntimeConfigFromSettings(settings)
	if want := DefaultRuntimeConfig(); got != want {
		t.Fatalf("默认配置不符：got %+v want %+v", got, want)
	}
	settings.TranslationAgentGlobalConcurrency = 99
	settings.TranslationAgentNovelConcurrency = -3
	settings.TranslationAgentActiveNovels = 0
	got = RuntimeConfigFromSettings(settings)
	want := RuntimeConfig{GlobalConcurrency: 16, NovelConcurrency: 1, ActiveNovels: 1, AdaptiveConcurrency: true}
	if got != want {
		t.Fatalf("越界值应收敛：got %+v want %+v", got, want)
	}
}
