// 分块计划、阶段版本与产物读写辅助（对应 Rust `translation/tools.rs` 的
// 计划 / 版本戳 / 同步产物读写部分）。
//
// 计划文件与阶段版本是**跨重启的调度真相**：`prepare_source` 写计划，
// `reset_phase` 递增阶段版本，产物用版本戳标记「写于哪个阶段版本」。版本不
// 匹配即视为失效（文件保留供诊断），因此字段名与落盘格式必须与 Rust 逐字
// 一致，用户已有 Job 目录可原样续跑。
package translation

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// 计划与检查点路径（Job 相对路径，不接受绝对路径或父目录）。
const (
	// planPath 是分块计划文件。
	planPath = "preparation/chunk-plan.json"
	// phasesPath 是阶段版本文件。
	phasesPath = "checkpoints/phase-versions.json"
	// resetNotesPath 是阶段重置记录（只保留最近 50 条）。
	resetNotesPath = "checkpoints/reset-notes.json"
)

// ChunkPlan 是分块计划：有效块顺序 + 细分谱系。合并 / 发布只认这里列出的块。
type ChunkPlan struct {
	// Version 是写入时的 `prepare_source` 阶段版本。
	Version uint64 `json:"version"`
	// Entries 是按合并顺序排列的计划项。
	Entries []PlanEntry `json:"entries"`
}

// PlanEntry 是计划项。
type PlanEntry struct {
	// ID 是块 ID。
	ID string `json:"id"`
	// Order 是块顺序（细分派生块沿用来源块顺序）。
	Order uint32 `json:"order"`
	// Parent 是细分来源块；顶层块为 nil（Rust `None` 序列化为 null）。
	Parent *string `json:"parent"`
	// Depth 是细分深度（顶层为 0）。
	Depth uint32 `json:"depth"`
}

// PhaseVersions 是阶段版本：重置时把目标阶段及下游 +1，上游保持不变。
//
// 缺失文件时用 DefaultPhaseVersions 落盘全 1（零值会让任何产物都「版本匹配」）。
type PhaseVersions struct {
	// PrepareSource 是原文解析与切块的版本。
	PrepareSource uint64 `json:"prepare_source"`
	// PrepareConstraints 是扫描与约束冻结的版本。
	PrepareConstraints uint64 `json:"prepare_constraints"`
	// Translate 是翻译（含返工）的版本。
	Translate uint64 `json:"translate"`
	// Review 是单块审查的版本。
	Review uint64 `json:"review"`
	// GlobalReview 是整体复核与发布的版本。
	GlobalReview uint64 `json:"global_review"`
}

// DefaultPhaseVersions 返回全 1 的初始阶段版本（与 Rust `Default` 一致）。
func DefaultPhaseVersions() PhaseVersions {
	return PhaseVersions{
		PrepareSource:      1,
		PrepareConstraints: 1,
		Translate:          1,
		Review:             1,
		GlobalReview:       1,
	}
}

// Get 返回阶段对应的版本号；返工属于翻译组，发布属于复核组。
func (v PhaseVersions) Get(phase agent.Phase) uint64 {
	switch phase {
	case agent.PhasePrepareSource:
		return v.PrepareSource
	case agent.PhasePrepareConstraints:
		return v.PrepareConstraints
	case agent.PhaseTranslate, agent.PhaseRepair:
		return v.Translate
	case agent.PhaseReview:
		return v.Review
	default: // PhaseGlobalReview / PhasePublish
		return v.GlobalReview
	}
}

// Reset 把目标阶段与全部下游 +1（上游不变），饱和相加不溢出。
func (v *PhaseVersions) Reset(phase agent.Phase) {
	start := 0
	switch phase {
	case agent.PhasePrepareSource:
		start = 0
	case agent.PhasePrepareConstraints:
		start = 1
	case agent.PhaseTranslate, agent.PhaseRepair:
		start = 2
	case agent.PhaseReview:
		start = 3
	default: // PhaseGlobalReview / PhasePublish
		start = 4
	}
	slots := []*uint64{
		&v.PrepareSource,
		&v.PrepareConstraints,
		&v.Translate,
		&v.Review,
		&v.GlobalReview,
	}
	for _, slot := range slots[start:] {
		*slot = addSaturating64(*slot, 1)
	}
}

// addSaturating64 复刻 Rust u64 的 saturating_add。
func addSaturating64(value, delta uint64) uint64 {
	if value > ^uint64(0)-delta {
		return ^uint64(0)
	}
	return value + delta
}

// MetaPath 返回阶段产物的版本戳文件路径。
//
// 产物与戳一一对应：`scan` / `draft` / `review` 按块，`global_review` /
// `result` 是单文件；其余类别回落到 `checkpoints/<kind>-<id>.meta.json`。
func MetaPath(kind, id string) string {
	switch kind {
	case "scan":
		return "preparation/scan-" + id + ".meta.json"
	case "draft":
		return "chunks/" + id + ".draft.meta.json"
	case "review":
		return "reviews/" + id + ".meta.json"
	case "global_review":
		return "output/global-review.meta.json"
	case "result":
		return "output/result.meta.json"
	default:
		return "checkpoints/" + kind + "-" + id + ".meta.json"
	}
}

// jobBlobStore 是计划与戳读写需要的最小存储视图；`*agent.JobStore` 直接满足。
//
// 纯函数经它访问 Job 目录，因此计划与版本戳的行为可以用内存实现单测，不必
// 构造完整 JobContext。
type jobBlobStore interface {
	// Read 读取 Job 相对路径；不存在返回 (nil, nil)。
	Read(path string) ([]byte, error)
	// WriteAtomic 原子写入：要么完整替换、要么保持旧内容。
	WriteAtomic(path string, data []byte) error
}

// nowStamp 返回 RFC 3339 时间戳（UTC，纳秒精度，偏移写作 +00:00）。
//
// 与 Rust `chrono::Utc::now().to_rfc3339()` 的输出形状一致，用户已有的戳
// 文件不需要迁移。
func nowStamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.999999999-07:00")
}

// readJSONAt 读取并反序列化 Job 内 JSON 文件；不存在 / 损坏 / IO 失败都返回 false。
//
// 计划与戳属于「可重建的调度元数据」：读不出来按缺失处理，让调用方走重建
// 或默认值路径，而不是让整个任务失败。
func readJSONAt[T any](store jobBlobStore, path string) (T, bool) {
	var zero T
	if store == nil {
		return zero, false
	}
	data, err := store.Read(path)
	if err != nil || len(data) == 0 {
		return zero, false
	}
	if err := json.Unmarshal(data, &zero); err != nil {
		return zero, false
	}
	return zero, true
}

// writeJSONAt 以 2 空格缩进原子写入 Job 内 JSON 文件（与 serde to_vec_pretty 同形）。
func writeJSONAt(store jobBlobStore, path string, value any) error {
	if store == nil {
		return errStoreUnavailable
	}
	data, err := json.Marshal(value, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return errors.New("无法序列化任务数据")
	}
	return store.WriteAtomic(path, data)
}

// phaseVersionsAt 读取阶段版本；文件缺失时按默认（全 1）并落盘。
func phaseVersionsAt(store jobBlobStore) PhaseVersions {
	if versions, ok := readJSONAt[PhaseVersions](store, phasesPath); ok {
		return versions
	}
	versions := DefaultPhaseVersions()
	_ = writeJSONAt(store, phasesPath, versions)
	return versions
}

// resetPhaseVersionsAt 递增目标阶段及下游版本并落盘。
func resetPhaseVersionsAt(store jobBlobStore, phase agent.Phase) PhaseVersions {
	versions, ok := readJSONAt[PhaseVersions](store, phasesPath)
	if !ok {
		versions = DefaultPhaseVersions()
	}
	versions.Reset(phase)
	_ = writeJSONAt(store, phasesPath, versions)
	return versions
}

// phaseStamp 是版本戳文件的载荷。
type phaseStamp struct {
	// PhaseVersion 是写入时的阶段版本。
	PhaseVersion uint64 `json:"phase_version"`
	// At 是写入时刻（RFC 3339）。
	At string `json:"at"`
}

// stampAt 记录产物写入时的阶段版本；版本不匹配即视为失效（不删除文件）。
func stampAt(store jobBlobStore, kind, id string, phaseVersion uint64) {
	_ = writeJSONAt(store, MetaPath(kind, id), phaseStamp{
		PhaseVersion: phaseVersion,
		At:           nowStamp(),
	})
}

// stampedAt 判断产物戳是否等于当前阶段版本；戳缺失 / 损坏一律视为失效。
func stampedAt(store jobBlobStore, kind, id string, phaseVersion uint64) bool {
	stampValue, ok := readJSONAt[phaseStamp](store, MetaPath(kind, id))
	return ok && stampValue.PhaseVersion == phaseVersion
}

// readPlanAt 读取分块计划；缺失或损坏返回 ok=false。
func readPlanAt(store jobBlobStore) (ChunkPlan, bool) {
	return readJSONAt[ChunkPlan](store, planPath)
}

// writePlanAt 落盘计划（不触碰 Job 缓存）。
func writePlanAt(store jobBlobStore, plan ChunkPlan) error {
	if plan.Entries == nil {
		plan.Entries = []PlanEntry{}
	}
	return writeJSONAt(store, planPath, plan)
}

// phaseVersions 读取阶段版本（JobContext 版本）。
func phaseVersions(ctx *JobContext) PhaseVersions {
	return phaseVersionsAt(ctx.store)
}

// resetPhaseVersions 递增目标阶段及下游版本并落盘。
func resetPhaseVersions(ctx *JobContext, phase agent.Phase) PhaseVersions {
	return resetPhaseVersionsAt(ctx.store, phase)
}

// stamp 记录产物写入时的阶段版本。
func stamp(ctx *JobContext, kind, id string, phaseVersion uint64) {
	stampAt(ctx.store, kind, id, phaseVersion)
}

// stamped 判断产物戳是否等于当前阶段版本。
func stamped(ctx *JobContext, kind, id string, phaseVersion uint64) bool {
	return stampedAt(ctx.store, kind, id, phaseVersion)
}

// ----- 分块计划 -----

// planCache 是分块计划块 ID 的内存缓存（按计划顺序）。
//
// 只读路径（计数 / 待办分类 / job_status）不再逐块读盘反序列化原文；写路径
// （prepare_source / split_chunk，均持 planLock）落盘成功即同步更新缓存。
type planCache struct {
	// mu 保护 ids。
	mu sync.Mutex
	// ids 为 nil 表示尚未从磁盘加载。
	ids *[]string
}

// Load 返回缓存副本；ok=false 表示尚未加载。
func (c *planCache) Load() ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		return nil, false
	}
	return append([]string(nil), (*c.ids)...), true
}

// Store 覆盖缓存。
func (c *planCache) Store(ids []string) {
	if c == nil {
		return
	}
	copied := append([]string(nil), ids...)
	c.mu.Lock()
	c.ids = &copied
	c.mu.Unlock()
}

// readPlan 读取分块计划；缺失或损坏返回 ok=false。
func readPlan(ctx *JobContext) (ChunkPlan, bool) {
	return readPlanAt(ctx.store)
}

// requirePlan 读取计划，缺失时返回统一文案的错误（`尚未准备原文`）。
func requirePlan(ctx *JobContext) (ChunkPlan, error) {
	plan, ok := readPlan(ctx)
	if !ok {
		return ChunkPlan{}, errors.New(errPlanMissing)
	}
	return plan, nil
}

// errPlanMissing 是「还没 prepare_source」的统一文案（Rust 逐字）。
const errPlanMissing = "尚未准备原文（缺少分块计划）"

// writePlan 落盘计划并同步块 ID 缓存。
//
// 调用点（prepare_source / split_chunk）必须持有 `ctx.planLock`：缓存与磁盘
// 只在同一临界区内更新，读路径不会观察到半新半旧的状态。
func writePlan(ctx *JobContext, plan ChunkPlan) error {
	if err := writePlanAt(ctx.store, plan); err != nil {
		return err
	}
	ctx.planCache.Store(planEntryIDs(plan))
	return nil
}

// planEntryIDs 取计划项 ID 列表（保持顺序）。
func planEntryIDs(plan ChunkPlan) []string {
	ids := make([]string, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

// planIDsCached 返回计划块 ID（缓存优先，未命中读盘回填）。
//
// 只读路径（计数 / 待办分类 / job_status）用它替代 planChunks，避免为拿 ID
// 与块数逐块读盘反序列化原文。回填持 planLock 双检：并发读在回填前若写路径
// 已更新缓存，直接采用新值，防止旧计划回填覆盖。
func planIDsCached(ctx *JobContext) ([]string, error) {
	if ids, ok := ctx.planCache.Load(); ok {
		return ids, nil
	}
	plan, err := requirePlan(ctx)
	if err != nil {
		return nil, err
	}
	ids := planEntryIDs(plan)
	ctx.planLock.Lock()
	defer ctx.planLock.Unlock()
	if fresh, ok := ctx.planCache.Load(); ok {
		return fresh, nil
	}
	ctx.planCache.Store(ids)
	return ids, nil
}

// planIDs 返回计划块 ID 副本。
func planIDs(ctx *JobContext) ([]string, error) {
	return planIDsCached(ctx)
}

// planChunks 返回计划中的有效块（按计划顺序）。
func planChunks(ctx *JobContext) ([]translate.Chunk, error) {
	plan, err := requirePlan(ctx)
	if err != nil {
		return nil, err
	}
	chunks := make([]translate.Chunk, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		chunk, found, err := ctx.artifacts().ReadChunk(entry.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("分块缺失：%s", entry.ID)
		}
		chunks = append(chunks, chunk)
	}
	return chunks, nil
}

// kanaExemptTerms 返回旧任务里锁定为假名的术语（兼容路径）。
//
// 新约束在扫描 / 冻结阶段已禁止假名锁定（见约束策略审计），这里只为已经
// 冻结的旧任务保留可用路径：它们不算「未处理残留」。
func kanaExemptTerms(ctx *JobContext) []string {
	constraints, found, err := ctx.artifacts().ReadConstraints()
	if err != nil || !found {
		return nil
	}
	terms := make([]string, 0, len(constraints.Terms))
	for _, term := range constraints.Terms {
		if containsKana(term.LockedTranslation) {
			terms = append(terms, term.LockedTranslation)
		}
	}
	return terms
}

// containsKana 判断文本是否含假名（平假名 / 片假名 / 半角片假名）。
func containsKana(text string) bool {
	for _, ch := range text {
		switch {
		case ch >= 0x3040 && ch <= 0x309F, // 平假名
			ch >= 0x30A0 && ch <= 0x30FF, // 片假名（含长音符）
			ch >= 0x31F0 && ch <= 0x31FF, // 片假名扩展
			ch >= 0xFF66 && ch <= 0xFF9D: // 半角片假名
			return true
		}
	}
	return false
}

// ----- 产物读写（同步；不跨阻塞调用持有 JobArtifacts） -----

// readSource 读取原文文档。
func readSource(ctx *JobContext) (translate.SourceDoc, bool, error) {
	return ctx.artifacts().ReadSource()
}

// readChunk 读取单个分块。
func readChunk(ctx *JobContext, chunkID string) (translate.Chunk, bool, error) {
	return ctx.artifacts().ReadChunk(chunkID)
}

// listChunks 返回已落盘的块 ID（按数字升序）。
func listChunks(ctx *JobContext) ([]string, error) {
	return ctx.artifacts().ListChunks()
}

// writeChunk 写入分块。
func writeChunk(ctx *JobContext, chunk *translate.Chunk) error {
	return ctx.artifacts().WriteChunk(chunk)
}

// readScan 读取单块扫描记录。
func readScan(ctx *JobContext, chunkID string) (translate.ScanNote, bool, error) {
	return ctx.artifacts().ReadScan(chunkID)
}

// writeScan 写入单块扫描记录。
func writeScan(ctx *JobContext, note *translate.ScanNote) error {
	return ctx.artifacts().WriteScan(note)
}

// readConstraints 读取冻结约束。
func readConstraints(ctx *JobContext) (translate.Constraints, bool, error) {
	return ctx.artifacts().ReadConstraints()
}

// writeConstraints 写入冻结约束。
func writeConstraints(ctx *JobContext, constraints *translate.Constraints) error {
	return ctx.artifacts().WriteConstraints(constraints)
}

// readDraft 读取单块草稿。
func readDraft(ctx *JobContext, chunkID string) (translate.Draft, bool, error) {
	return ctx.artifacts().ReadDraft(chunkID)
}

// writeDraft 写入单块草稿（拒绝版本回退）。
func writeDraft(ctx *JobContext, draft *translate.Draft) error {
	return ctx.artifacts().WriteDraft(draft)
}

// readReview 读取单块审查记录。
func readReview(ctx *JobContext, chunkID string) (translate.Review, bool, error) {
	return ctx.artifacts().ReadReview(chunkID)
}

// writeReview 写入单块审查记录。
func writeReview(ctx *JobContext, review *translate.Review) error {
	return ctx.artifacts().WriteReview(review)
}

// readGlobalReview 读取整体复核记录。
func readGlobalReview(ctx *JobContext) (translate.GlobalReview, bool, error) {
	return ctx.artifacts().ReadGlobalReview()
}

// writeGlobalReview 写入整体复核记录。
func writeGlobalReview(ctx *JobContext, review *translate.GlobalReview) error {
	return ctx.artifacts().WriteGlobalReview(review)
}

// writeMergeReport 写入合并校验报告。
func writeMergeReport(ctx *JobContext, report *translate.MergeReport) error {
	return ctx.artifacts().WriteMergeReport(report)
}

// writeResult 写入正式翻译结果。
func writeResult(ctx *JobContext, result *translate.TranslationResult) error {
	return ctx.artifacts().WriteResult(result)
}
