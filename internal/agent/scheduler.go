package agent

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

// RuntimeConfig 是调度参数（来自二级高级设置；越界值在构造时收敛到安全区间）。
type RuntimeConfig struct {
	// GlobalConcurrency 是全局模型请求并发的自适应上限，1~16；自适应关闭时即固定并发。
	GlobalConcurrency int
	// NovelConcurrency 是单小说子任务并发，1~16，实际受全局上限约束。
	NovelConcurrency int
	// ActiveNovels 是同时活跃小说数，1~8。
	ActiveNovels int
	// AdaptiveConcurrency 控制全局并发是否按 AIMD 自适应收敛。关闭时容量恒等于
	// GlobalConcurrency。
	AdaptiveConcurrency bool
}

// DefaultRuntimeConfig 对应 Rust `RuntimeConfig::default`。
func DefaultRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{
		GlobalConcurrency:   8,
		NovelConcurrency:    6,
		ActiveNovels:        2,
		AdaptiveConcurrency: true,
	}
}

// RuntimeConfigFromSettings 从设置快照构造；非法区间收敛而不是让调度器 panic。
func RuntimeConfigFromSettings(settings *config.Settings) RuntimeConfig {
	if settings == nil {
		return DefaultRuntimeConfig()
	}
	return RuntimeConfig{
		GlobalConcurrency:   clampInt(settings.TranslationAgentGlobalConcurrency, 1, 16),
		NovelConcurrency:    clampInt(settings.TranslationAgentNovelConcurrency, 1, 16),
		ActiveNovels:        clampInt(settings.TranslationAgentActiveNovels, 1, 8),
		AdaptiveConcurrency: settings.TranslationAgentAdaptiveConcurrency,
	}
}

// normalized 把手工构造的越界值收敛到合法区间。
func (c RuntimeConfig) normalized() RuntimeConfig {
	c.GlobalConcurrency = clampInt(int64(c.GlobalConcurrency), 1, 16)
	c.NovelConcurrency = clampInt(int64(c.NovelConcurrency), 1, 16)
	c.ActiveNovels = clampInt(int64(c.ActiveNovels), 1, 8)
	return c
}

// clampInt 把 value 收敛到 [min, max]；语义对齐 Rust `clamp`。
func clampInt(value int64, min, max int) int {
	if value < int64(min) {
		return min
	}
	if value > int64(max) {
		return max
	}
	return int(value)
}

// aimdSuccessThreshold 是连续成功达到该次数后容量倍增（slow-start 式爬升）。
const aimdSuccessThreshold = 2

// dynamicGate 是全局模型请求闸：令牌通道 + AIMD 容量控制。
//
// 扩容直接补令牌；缩容尽量立即取走可用令牌，差额记入 deficit，由在途许可归还
// 时吞掉（不再返还），最终收敛到目标容量。令牌通道容量为上限，等待者按 FIFO
// 获得令牌，取消（ctx 结束）不会泄漏许可。
type dynamicGate struct {
	tokens chan struct{}
	mu     sync.Mutex
	// 以下字段由 mu 保护。
	current            int
	consecutiveSuccess uint32
	deficit            int
	max                int
	adaptive           bool
}

// newDynamicGate 构造全局闸。自适应时半上限起步：连续成功即倍增，两个请求
// 周期内逼近上限；冷启动即满速容易直接触发限流。
func newDynamicGate(max int, adaptive bool) *dynamicGate {
	initial := max
	if adaptive {
		initial = max / 2
		if max%2 != 0 {
			initial++
		}
		if initial < 1 {
			initial = 1
		}
	}
	gate := &dynamicGate{
		tokens:   make(chan struct{}, max),
		current:  initial,
		max:      max,
		adaptive: adaptive,
	}
	for range initial {
		gate.tokens <- struct{}{}
	}
	return gate
}

// acquire 取一个全局令牌；ctx 结束返回 ctx.Err()，不会泄漏计数。
func (g *dynamicGate) acquire(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-g.tokens:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// available 返回当前可用令牌数（诊断 / 测试）。
func (g *dynamicGate) available() int { return len(g.tokens) }

// currentCapacity 返回当前生效容量（自适应目标值，诊断用）。
func (g *dynamicGate) currentCapacity() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.current
}

// reportSuccess 记录一次成功的模型请求：连续成功达阈值时容量倍增（封顶上限）。
func (g *dynamicGate) reportSuccess() {
	if !g.adaptive {
		return
	}
	g.mu.Lock()
	g.consecutiveSuccess++
	if g.consecutiveSuccess < aimdSuccessThreshold || g.current >= g.max {
		g.mu.Unlock()
		return
	}
	g.consecutiveSuccess = 0
	old := g.current
	newCapacity := old * 2
	if newCapacity > g.max {
		newCapacity = g.max
	}
	g.apply(newCapacity)
	g.mu.Unlock()
	slog.Info(fmt.Sprintf("AIMD 全局调度容量 %d→%d（连续成功爬升）", old, newCapacity))
}

// reportFailure 记录一次模型请求失败：只有限流 / 超时 / 断流类负信号才减半
// 容量；鉴权、余额、内容拒绝等与速率无关的错误不收缩。
func (g *dynamicGate) reportFailure(class llm.FailureClass) {
	if !g.adaptive {
		return
	}
	switch class {
	case llm.FailureRetryable, llm.FailureUnknownOutcome, llm.FailureNotSent:
	default:
		return
	}
	g.mu.Lock()
	g.consecutiveSuccess = 0
	if g.current <= 1 {
		g.mu.Unlock()
		return
	}
	old := g.current
	newCapacity := g.current / 2
	if newCapacity < 1 {
		newCapacity = 1
	}
	g.apply(newCapacity)
	g.mu.Unlock()
	slog.Info(fmt.Sprintf("AIMD 全局调度容量 %d→%d（负信号：%s）", old, newCapacity, string(class)))
}

// apply 把目标容量应用到令牌通道；返回后 current == newCapacity。调用方须持有 mu。
func (g *dynamicGate) apply(newCapacity int) {
	if newCapacity > g.current {
		for range newCapacity - g.current {
			g.tokens <- struct{}{}
		}
	} else if newCapacity < g.current {
		want := g.current - newCapacity
		removed := 0
		for removed < want {
			select {
			case <-g.tokens:
				removed++
			default:
				// 没有可用令牌：差额记账，由归还时吞掉。
				g.deficit += want - removed
				removed = want
			}
		}

	}
	g.current = newCapacity
}

// reclaimOnRelease 报告本次归还是否应被缩容欠账吞掉。
func (g *dynamicGate) reclaimOnRelease() bool {
	if !g.adaptive {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.deficit > 0 {
		g.deficit--
		return true
	}
	return false
}

// release 归还一个全局令牌：缩容欠账未清时被吞掉（不再返还）。
func (g *dynamicGate) release() {
	if !g.reclaimOnRelease() {
		g.tokens <- struct{}{}
	}
}

// novelSlot 是一本小说的调度槽位。
type novelSlot struct {
	// model 是单小说模型请求上限。
	model chan struct{}
	// active 是当前进入该小说的句柄数（含等待活跃小说许可的调用）。
	active int64
	// activeHeld 表示 activeTokens 中有一个令牌由该 slot 持有。
	activeHeld bool
	// refs 是在途许可对槽位的引用计数，防止许可在途时被误回收。
	refs int64
	mu   sync.Mutex
	// activeMu 串行化「首个句柄取得活跃令牌」的判定；容量 1 的令牌通道即
	// context 可取消的异步互斥锁（同 tokio Mutex）。
	activeMu chan struct{}
}

type schedulerInner struct {
	global        *dynamicGate
	activeTokens  chan struct{}
	novelCapacity int
	slots         map[int64]*novelSlot
	slotsMu       sync.Mutex
}

// Scheduler 是公平调度器。值拷贝共享同一组令牌与槽位。
type Scheduler struct {
	inner  *schedulerInner
	config RuntimeConfig
}

// NewScheduler 按配置构造调度器；越界值在构造时收敛。
func NewScheduler(cfg RuntimeConfig) *Scheduler {
	cfg = cfg.normalized()
	activeTokens := make(chan struct{}, cfg.ActiveNovels)
	for range cfg.ActiveNovels {
		activeTokens <- struct{}{}
	}
	return &Scheduler{
		inner: &schedulerInner{
			global:        newDynamicGate(cfg.GlobalConcurrency, cfg.AdaptiveConcurrency),
			activeTokens:  activeTokens,
			novelCapacity: cfg.NovelConcurrency,
			slots:         make(map[int64]*novelSlot),
		},
		config: cfg,
	}
}

// Config 返回生效的调度参数。
func (s *Scheduler) Config() RuntimeConfig { return s.config }

// slot 取得（或创建）一部小说的槽位并增加引用计数。
func (s *Scheduler) slot(novelID int64) *novelSlot {
	s.inner.slotsMu.Lock()
	defer s.inner.slotsMu.Unlock()
	// 没有句柄、也没有许可在途的条目可以回收。
	for id, slot := range s.inner.slots {
		slot.mu.Lock()
		if slot.active == 0 && slot.refs == 0 {
			delete(s.inner.slots, id)
		}
		slot.mu.Unlock()
	}
	slot, ok := s.inner.slots[novelID]
	if !ok {
		slot = &novelSlot{
			model:    make(chan struct{}, s.inner.novelCapacity),
			activeMu: make(chan struct{}, 1),
		}
		slot.activeMu <- struct{}{}
		for range s.inner.novelCapacity {
			slot.model <- struct{}{}
		}
		s.inner.slots[novelID] = slot
	}
	slot.mu.Lock()
	slot.refs++
	slot.mu.Unlock()
	return slot
}

// unref 释放槽位引用；空条目由下一次 slot() / ActiveNovelCount() 统一回收。
func (s *Scheduler) unref(slot *novelSlot) {
	slot.mu.Lock()
	slot.refs--
	slot.mu.Unlock()
}

// EnterNovel 进入一本活跃小说；同一小说的多个句柄共享一个活跃槽位。
//
// 第一个句柄取得活跃许可后存放在 slot 中，后续句柄直接共享；最后一个句柄
// 离开时才释放。等待期间被取消不会泄漏计数或许可。
func (s *Scheduler) EnterNovel(ctx context.Context, novelID int64) (*NovelPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	slot := s.slot(novelID)
	slot.mu.Lock()
	slot.active++
	slot.mu.Unlock()

	// 等待同小说首个句柄取得活跃令牌（异步互斥锁，取消即离开）。
	select {
	case <-slot.activeMu:
	case <-ctx.Done():
		s.cancelActiveClaim(slot)
		return nil, ctx.Err()
	}
	slot.mu.Lock()
	held := slot.activeHeld
	slot.mu.Unlock()
	if !held {
		select {
		case <-s.inner.activeTokens:
			slot.mu.Lock()
			slot.activeHeld = true
			slot.mu.Unlock()
		case <-ctx.Done():
			slot.activeMu <- struct{}{}
			s.cancelActiveClaim(slot)
			return nil, ctx.Err()
		}
	}
	slot.activeMu <- struct{}{}
	return &NovelPermit{scheduler: s, slot: slot}, nil
}

// cancelActiveClaim 补偿一个尚未真正进入小说的句柄计数。
func (s *Scheduler) cancelActiveClaim(slot *novelSlot) {
	slot.mu.Lock()
	slot.active--
	slot.mu.Unlock()
	s.unref(slot)
}

// releaseActiveClaim 是句柄离开时的计数补偿与活跃令牌归还。
func (s *Scheduler) releaseActiveClaim(slot *novelSlot) {
	slot.mu.Lock()
	slot.active--
	last := slot.active == 0
	slot.mu.Unlock()

	if last {
		<-slot.activeMu
		slot.mu.Lock()
		held := slot.activeHeld
		slot.activeHeld = false
		slot.mu.Unlock()
		if held {
			s.inner.activeTokens <- struct{}{}
		}
		slot.activeMu <- struct{}{}
	}
	s.unref(slot)
}

// AcquireModelPermit 实现 ModelScheduler：取一次模型请求许可。
//
// 返回的 Permit 由调用方 Release；ctx 取消时返回 ctx.Err() 且不泄漏任何计数。
func (s *Scheduler) AcquireModelPermit(ctx context.Context, novelID int64) (Permit, error) {
	permit, err := s.ModelPermit(ctx, novelID)
	if err != nil {
		return nil, err
	}
	return permit, nil
}

// ModelPermit 取一次模型请求许可：先单小说、再全局，均按到达顺序排队。
func (s *Scheduler) ModelPermit(ctx context.Context, novelID int64) (*ModelPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	slot := s.slot(novelID)
	permit := &ModelPermit{scheduler: s, slot: slot}
	select {
	case <-slot.model:
		permit.novel = true
	case <-ctx.Done():
		s.unref(slot)
		return nil, ctx.Err()
	}
	if err := s.inner.global.acquire(ctx); err != nil {
		<-slot.model // 归还单小说令牌
		s.unref(slot)
		return nil, err
	}
	permit.global = true
	return permit, nil
}

// ReportSuccess 记录一次模型请求成功：自适应容量按连续成功爬升（静态模式为空操作）。
func (s *Scheduler) ReportSuccess() { s.inner.global.reportSuccess() }

// ReportFailure 记录一次模型请求失败：限流 / 超时 / 断流类负信号收缩全局容量
// （静态模式为空操作）。
func (s *Scheduler) ReportFailure(class llm.FailureClass) {
	s.inner.global.reportFailure(class)
}

// CurrentGlobalCapacity 返回当前全局生效容量（自适应目标值，诊断用）。
func (s *Scheduler) CurrentGlobalCapacity() int { return s.inner.global.currentCapacity() }

// AvailableGlobal 返回当前全局可用许可（诊断 / 测试）。
func (s *Scheduler) AvailableGlobal() int { return s.inner.global.available() }

// AvailableNovel 返回当前单小说可用许可；未登记的槽位返回 false。
func (s *Scheduler) AvailableNovel(novelID int64) (int, bool) {
	s.inner.slotsMu.Lock()
	slot, ok := s.inner.slots[novelID]
	s.inner.slotsMu.Unlock()
	if !ok {
		return 0, false
	}
	return len(slot.model), true
}

// ActiveNovelCount 返回当前登记的活跃小说数（空条目会被顺带清理）。
func (s *Scheduler) ActiveNovelCount() int {
	s.inner.slotsMu.Lock()
	defer s.inner.slotsMu.Unlock()
	for id, slot := range s.inner.slots {
		slot.mu.Lock()
		empty := slot.active == 0 && slot.refs == 0
		slot.mu.Unlock()
		if empty {
			delete(s.inner.slots, id)
		}
	}
	return len(s.inner.slots)
}

// NovelPermit 是活跃小说句柄；Release 归还活跃槽位（幂等）。
type NovelPermit struct {
	scheduler *Scheduler
	slot      *novelSlot
	once      sync.Once
}

// Release 归还活跃小说句柄。
func (p *NovelPermit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.scheduler.releaseActiveClaim(p.slot)
	})
}

// ModelPermit 是单次模型请求许可；Release 归还（幂等）。
type ModelPermit struct {
	scheduler *Scheduler
	slot      *novelSlot
	novel     bool
	global    bool
	once      sync.Once
}

// HasPermits 报告是否同时持有单小说与全局许可。
func (p *ModelPermit) HasPermits() bool { return p.novel && p.global }

// Release 归还模型请求许可；先还全局，再还单小说，最后释放槽位引用。
func (p *ModelPermit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		if p.global {
			p.scheduler.inner.global.release()
			p.global = false
		}
		if p.novel {
			p.slot.model <- struct{}{}
			p.novel = false
		}
		p.scheduler.unref(p.slot)
	})
}

// 编译期接口断言：Scheduler 必须始终实现 ModelScheduler。
var _ ModelScheduler = (*Scheduler)(nil)
