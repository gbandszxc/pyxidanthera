// Job 上下文：一个 Job 的只读身份 + 运行期共享状态。
//
// 字段名与 Rust `JobContext` 一一对应（包内可见，服务、工具与视图共享同一份
// 状态）；并发安全由字段自带的原子量 / 互斥锁保证，读改写 manifest 统一经
// manifestMu 串行化，避免丢失更新。

package translation

import (
	"errors"
	"sync"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// JobContext 是一个 Job 的只读上下文 + 运行期共享状态。
type JobContext struct {
	// scope 是 Job 身份（含缓存世代）。
	scope agent.JobScope
	// store 是 Job 存储句柄（产物、manifest、检查点）。
	store *agent.JobStore
	// paths 是应用目录（导出与诊断用）。
	paths paths.Paths
	// settings 是启动时冻结的设置快照。
	settings config.Settings
	// targetLanguage 是目标语言代码。
	targetLanguage string
	// targetLanguageName 是目标语言显示名。
	targetLanguageName string
	// sourceLanguage 是原文语言代码。
	sourceLanguage string
	// budget 是任务级模型调用预算。
	budget *agent.BudgetTracker
	// budgetConfig 是上下文预算与压缩参数。
	budgetConfig agent.BudgetConfig
	// scheduler 是模型请求调度器。
	scheduler *agent.Scheduler
	// model 是模型配置（含不导出的 API Key）。
	model ModelConfig
	// emitter 是事件合并器（节流 + seq）。
	emitter *agent.JobEmitter
	// control 是派发控制位（暂停 / 取消 / 等待确认）。
	control *Control
	// confirmBeforeStart 表示启动前是否等待用户确认术语与风格。
	confirmBeforeStart bool

	// manifestMu 串行化 manifest 读改写。
	manifestMu sync.Mutex
	// journal 是 `sessions/journal.jsonl` 的内存缓冲。
	journal *journalBuffer
	// planLock 串行化分块计划的读计划 → 派生 ID → 写计划组合操作。
	planLock sync.Mutex
	// planCache 是分块计划块 ID 缓存（按计划顺序）。
	planCache *planCache
	// usageMu 保护 usage。
	usageMu sync.Mutex
	// usage 是本 Job 跨多次运行的累计用量。
	usage agent.TokenUsage
	// unknownMu 保护 unknownBlocked。
	unknownMu sync.Mutex
	// unknownBlocked 是结果未知且按设置不自动重放的块：再次派发直接跳过。
	unknownBlocked map[string]struct{}
	// refusedMu 保护 refusedBlocked。
	refusedMu sync.Mutex
	// refusedBlocked 是被内容政策拒绝的块（块 ID → 原因码）。
	refusedBlocked map[string]string
	// io 是产物访问器（持有同一个 Job 存储）。
	io *StoreIo
}

// newJobContext 组装 Job 上下文；所有共享可变状态在此初始化（零值不可用）。
func newJobContext(options jobContextOptions) *JobContext {
	control := options.Control
	if control == nil {
		control = NewControl()
	}
	ctx := &JobContext{
		scope:              options.Scope,
		store:              options.Store,
		paths:              options.Paths,
		settings:           options.Settings,
		targetLanguage:     options.TargetLanguage,
		targetLanguageName: options.TargetLanguageName,
		sourceLanguage:     options.SourceLanguage,
		budget:             options.Budget,
		budgetConfig:       options.BudgetConfig,
		scheduler:          options.Scheduler,
		model:              options.Model,
		emitter:            options.Emitter,
		control:            control,
		confirmBeforeStart: options.ConfirmBeforeStart,
		planCache:          &planCache{},
		unknownBlocked:     make(map[string]struct{}),
		refusedBlocked:     make(map[string]string),
	}
	if options.Store != nil {
		ctx.io = NewStoreIo(options.Store)
	}
	if options.JournalFromDisk {
		ctx.journal = loadJournalBuffer(options.Store)
	} else {
		ctx.journal = newJournalBuffer()
	}
	return ctx
}

// jobContextOptions 是 JobContext 的组装参数；所有不可空依赖必须由调用方提供。
type jobContextOptions struct {
	// Scope 是 Job 身份。
	Scope agent.JobScope
	// Store 是 Job 存储句柄。
	Store *agent.JobStore
	// Paths 是应用目录。
	Paths paths.Paths
	// Settings 是冻结的设置快照。
	Settings config.Settings
	// TargetLanguage 是目标语言代码。
	TargetLanguage string
	// TargetLanguageName 是目标语言显示名。
	TargetLanguageName string
	// SourceLanguage 是原文语言代码。
	SourceLanguage string
	// Budget 是调用预算。
	Budget *agent.BudgetTracker
	// BudgetConfig 是上下文预算参数。
	BudgetConfig agent.BudgetConfig
	// Scheduler 是模型请求调度器。
	Scheduler *agent.Scheduler
	// Model 是模型配置。
	Model ModelConfig
	// Emitter 是事件合并器。
	Emitter *agent.JobEmitter
	// Control 是控制位；nil 时新建。
	Control *Control
	// ConfirmBeforeStart 表示启动前等待确认。
	ConfirmBeforeStart bool
	// JournalFromDisk 表示从磁盘装载既有 journal（恢复路径）。
	JournalFromDisk bool
}

// scopeRef 返回 Job 身份。
func (c *JobContext) scopeRef() agent.JobScope { return c.scope }

// artifacts 返回绑定到本 Job 存储的产物访问器。
//
// `translate.JobArtifacts` 只借用 IO，不做缓存；每次调用构造成本可忽略。
func (c *JobContext) artifacts() *translate.JobArtifacts {
	store, err := requireStore(c)
	if err != nil {
		return translate.NewJobArtifacts(translate.NewMemoryIO())
	}
	return translate.NewJobArtifacts(NewStoreIo(store))
}

// chunkConfig 由设置构造切块参数；与 Rust 一致只做下限保护（上限由设置校验
// 负责，读取路径不再二次收敛，避免把手工编辑的越界值静默改小）。
func (c *JobContext) chunkConfig() translate.ChunkConfig {
	target := c.settings.TranslationAgentChunkTargetChars
	if target < 1 {
		target = 1
	}
	maxChars := c.settings.TranslationAgentChunkMaxChars
	if maxChars < 1 {
		maxChars = 1
	}
	contextChars := c.settings.TranslationAgentContextChars
	if contextChars < 0 {
		contextChars = 0
	}
	return translate.ChunkConfig{
		TargetChars:  int(target),
		MaxChars:     int(maxChars),
		ContextChars: int(contextChars),
	}
}

// runLimits 是子 Agent 单轮限制（与 Rust `RunLimits` 的 clamp 一致）。
func (c *JobContext) runLimits() agent.RunLimits {
	return agent.RunLimits{
		MaxTurns:           uint32(clampInt64(c.settings.TranslationAgentMaxTurns, 4, 128)),
		MaxNoProgress:      uint32(clampInt64(c.settings.TranslationAgentStallLimit, 3, 32)),
		MaxToolCorrections: uint32(clampInt64(c.settings.TranslationAgentToolCorrections, 0, 3)),
	}
}

// coordinatorRunLimits 是主 Agent（协调者）的单轮限制：轮次下限抬到
// CoordinatorMinTurns，无进展与工具纠正上限不变，避免主 Agent 空转被放大。
func (c *JobContext) coordinatorRunLimits() agent.RunLimits {
	limits := c.runLimits()
	if limits.MaxTurns < CoordinatorMinTurns {
		limits.MaxTurns = CoordinatorMinTurns
	}
	return limits
}

// clampInt64 把 value 收敛到 [min, max]。
func clampInt64(value, min, max int64) int64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// isUnknownBlocked 报告该块上次结果未知且不自动重放。
func (c *JobContext) isUnknownBlocked(chunkID string) bool {
	c.unknownMu.Lock()
	defer c.unknownMu.Unlock()
	_, blocked := c.unknownBlocked[chunkID]
	return blocked
}

func (c *JobContext) hasUnknownBlocks() bool {
	c.unknownMu.Lock()
	defer c.unknownMu.Unlock()
	return len(c.unknownBlocked) > 0
}

// blockUnknown 标记块结果未知；后续派发不再自动请求，直到用户手动恢复任务。
func (c *JobContext) blockUnknown(chunkID string) {
	c.unknownMu.Lock()
	defer c.unknownMu.Unlock()
	c.unknownBlocked[chunkID] = struct{}{}
}

// clearUnknownBlocks 清空未知结果标记（用户显式恢复任务时调用）。
func (c *JobContext) clearUnknownBlocks() {
	c.unknownMu.Lock()
	defer c.unknownMu.Unlock()
	clear(c.unknownBlocked)
}

// isRefused 报告该块是否已被内容政策拒绝。
func (c *JobContext) isRefused(chunkID string) bool {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	_, refused := c.refusedBlocked[chunkID]
	return refused
}

// blockRefused 标记块被内容政策拒绝（块 ID → 原因码），并同步落盘
// `manifest.refused_chunks`。落盘失败只影响重启后的还原，内存标记仍然生效。
func (c *JobContext) blockRefused(chunkID, reason string) {
	c.refusedMu.Lock()
	c.refusedBlocked[chunkID] = reason
	c.refusedMu.Unlock()
	_ = c.updateManifest(func(manifest *agent.Manifest) {
		if manifest.RefusedChunks == nil {
			manifest.RefusedChunks = map[string]string{}
		}
		manifest.RefusedChunks[chunkID] = reason
	})
}

// refusedMap 返回被拒块快照（块 ID → 原因码）。
func (c *JobContext) refusedMap() map[string]string {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	clone := make(map[string]string, len(c.refusedBlocked))
	for chunkID, reason := range c.refusedBlocked {
		clone[chunkID] = reason
	}
	return clone
}

// restoreRefused 从磁盘清单还原被拒块镜像（恢复路径调用）。
func (c *JobContext) restoreRefused(refused map[string]string) {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	restored := make(map[string]string, len(refused))
	for chunkID, reason := range refused {
		restored[chunkID] = reason
	}
	c.refusedBlocked = restored
}

// unblockRefused 解除拒绝标记（用户显式跳过该块，移入 skipped_chunks 由调用方
// 落盘）。
func (c *JobContext) unblockRefused(chunkID string) {
	c.refusedMu.Lock()
	delete(c.refusedBlocked, chunkID)
	c.refusedMu.Unlock()
	_ = c.updateManifest(func(manifest *agent.Manifest) {
		delete(manifest.RefusedChunks, chunkID)
	})
}

// runSink 返回运行层（主会话与子任务）的事件出口：统一归一化为预览，不推进
// Job 状态机。
func (c *JobContext) runSink() agent.EventSink {
	return jobProgressSink{emitter: c.emitter}
}

// addUsage 累加跨运行用量。
func (c *JobContext) addUsage(delta agent.TokenUsage) {
	c.usageMu.Lock()
	defer c.usageMu.Unlock()
	c.usage.Add(delta)
}

// readManifest 读取 manifest（与写路径共用 manifestMu，保证读到的是一致快照）。
func (c *JobContext) readManifest() (*agent.Manifest, error) {
	c.manifestMu.Lock()
	defer c.manifestMu.Unlock()
	return c.store.ReadManifest()
}

// updateManifest 读改写 manifest（原子写）。
func (c *JobContext) updateManifest(update func(*agent.Manifest)) error {
	c.manifestMu.Lock()
	defer c.manifestMu.Unlock()
	return c.store.UpdateManifest(update)
}

// touchCheckpoint 更新 manifest 阶段并写检查点。
func (c *JobContext) touchCheckpoint(phase agent.Phase) error {
	c.manifestMu.Lock()
	defer c.manifestMu.Unlock()
	return c.store.TouchCheckpoint(phase)
}

// appendSession 追加一条会话记录到 `sessions/journal.jsonl`。
//
// 只写结构化事实（角色、块 ID、状态、耗时、长度、用量），不写原文、译文、
// 提示词或凭据。记录先进内存缓冲并标脏；距上次落盘 ≥ JournalFlushInterval 时
// 才整文件落盘一次，终态 transition 强制 flush。
func (c *JobContext) appendSession(record any) {
	line, err := marshalCompact(record)
	if err != nil {
		return
	}
	if c.journal.append(line) {
		c.flushJournal(false)
	}
}

// flushJournal 把内存 journal 缓冲整体落盘。
//
// force=false 时仅在距上次落盘 ≥ JournalFlushInterval 且有新记录时写；
// force=true（终态 transition、显式收尾、测试断言前）无视间隔。写失败保留
// 脏标记，由下一次 flush 重试。
func (c *JobContext) flushJournal(force bool) {
	if c.journal == nil || c.store == nil {
		return
	}
	c.journal.flush(c.store, force)
}

// journalLines 返回内存缓冲的行快照（诊断与测试断言用）。
func (c *JobContext) journalLines() []string {
	if c.journal == nil {
		return nil
	}
	return c.journal.linesSnapshot()
}

// refreshCounts 重算计数并发出进度事件（不改变 Job 状态）。
func (c *JobContext) refreshCounts() agent.JobCounts {
	_, counts := scanPendingAndCounts(c)
	phase := agent.PhasePrepareSource
	var usage agent.TokenUsage
	if manifest, err := c.readManifest(); err == nil && manifest != nil {
		phase = manifest.Phase
		usage = manifest.Usage
	}
	_ = c.updateManifest(func(manifest *agent.Manifest) { manifest.Counts = counts })
	if c.emitter != nil {
		c.emitter.Emit(agent.WorkEvent(c.scope, agent.JobStateRunning, phase, counts, nil, usage, "progress"))
	}
	return counts
}

// planIDs 返回计划块 ID（缓存优先，未命中读盘回填）。
func (c *JobContext) planIDs() ([]string, error) {
	return planIDsCached(c)
}

// errJobContextUnavailable 是上下文缺少必要依赖时的统一错误。
var errJobContextUnavailable = errors.New("任务上下文不可用")

// requireStore 返回 Job 存储；缺失时返回可识别错误（构造错误，不应在运行时
// 出现）。
func requireStore(ctx *JobContext) (*agent.JobStore, error) {
	if ctx == nil || ctx.store == nil {
		return nil, errJobContextUnavailable
	}
	return ctx.store, nil
}
