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
	"slices"
	"strings"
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
// 缺失文件时用 DefaultPhaseVersions 落盘全 1，零值保留给无法读取的快照。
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

// 返工与翻译共用一组，发布与整体复核共用一组。
func phaseGroup(phase agent.Phase) int {
	switch phase {
	case agent.PhasePrepareSource:
		return 0
	case agent.PhasePrepareConstraints:
		return 1
	case agent.PhaseTranslate, agent.PhaseRepair:
		return 2
	case agent.PhaseReview:
		return 3
	default:
		return 4
	}
}

func (v *PhaseVersions) slots() [5]*uint64 {
	return [5]*uint64{&v.PrepareSource, &v.PrepareConstraints, &v.Translate, &v.Review, &v.GlobalReview}
}

func (v PhaseVersions) Get(phase agent.Phase) uint64 {
	return *v.slots()[phaseGroup(phase)]
}

// Reset 先检查所有下游版本，再一起推进，饱和停留会使旧戳继续有效。
func (v *PhaseVersions) Reset(phase agent.Phase) error {
	slots := v.slots()
	downstream := slots[phaseGroup(phase):]
	for _, slot := range downstream {
		if *slot == ^uint64(0) {
			return errors.New("阶段版本已达上限，无法重置")
		}
	}
	for _, slot := range downstream {
		(*slot)++
	}
	return nil
}

// nextArtifactVersion 给草稿和冻结约束分配严格递增的版本，0 只表示尚未写入。
func nextArtifactVersion(previous uint64) (uint64, error) {
	if previous == ^uint64(0) {
		return 0, errors.New("产物版本已达上限，不能覆盖")
	}
	return previous + 1, nil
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

var errPhaseVersions = errors.New("任务阶段版本无效，请检查任务存储")

// 只对缺失文件应用旧任务的初始版本。损坏或不可读不能用版本 1 复活旧产物。
func phaseVersionsAt(store jobBlobStore, initialize bool) (PhaseVersions, error) {
	if store == nil {
		return PhaseVersions{}, errStoreUnavailable
	}
	data, err := store.Read(phasesPath)
	if err != nil {
		return PhaseVersions{}, err
	}
	if data == nil {
		v := DefaultPhaseVersions()
		if initialize {
			if err := writeJSONAt(store, phasesPath, v); err != nil {
				return PhaseVersions{}, err
			}
		}
		return v, nil
	}
	var v PhaseVersions
	if json.Unmarshal(data, &v) != nil {
		return PhaseVersions{}, errPhaseVersions
	}
	for _, slot := range v.slots() {
		if *slot == 0 {
			return PhaseVersions{}, errPhaseVersions
		}
	}
	return v, nil
}

func resetPhaseVersionsAt(store jobBlobStore, phase agent.Phase) (PhaseVersions, error) {
	v, err := phaseVersionsAt(store, false)
	if err != nil {
		return PhaseVersions{}, err
	}
	if err := v.Reset(phase); err != nil {
		return PhaseVersions{}, err
	}
	if err := writeJSONAt(store, phasesPath, v); err != nil {
		return PhaseVersions{}, err
	}
	return v, nil
}

// phaseStamp 是版本戳文件的载荷。
type phaseStamp struct {
	// PhaseVersion 是写入时的阶段版本。
	PhaseVersion uint64 `json:"phase_version"`
	// At 是写入时刻（RFC 3339）。
	At string `json:"at"`
}

// stampAt 记录产物写入时的阶段版本；版本不匹配即视为失效（不删除文件）。
func stampAt(store jobBlobStore, kind, id string, phaseVersion uint64) error {
	if phaseVersion == 0 {
		return errPhaseVersions
	}
	return writeJSONAt(store, MetaPath(kind, id), phaseStamp{
		PhaseVersion: phaseVersion,
		At:           nowStamp(),
	})
}

// stampedAt 判断产物戳是否等于当前阶段版本；戳缺失 / 损坏一律视为失效。
func stampedAt(store jobBlobStore, kind, id string, phaseVersion uint64) bool {
	if phaseVersion == 0 {
		return false
	}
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

// 状态扫描在存储故障时使用全零快照。零不能匹配任何戳，也不能提交产物。
func phaseVersions(ctx *JobContext) PhaseVersions {
	ctx.phaseMu.Lock()
	defer ctx.phaseMu.Unlock()
	if ctx.store == nil {
		return PhaseVersions{}
	}
	v, _ := phaseVersionsAt(ctx.store, true)
	return v
}

func resetPhaseVersions(ctx *JobContext, phase agent.Phase) (PhaseVersions, error) {
	ctx.phaseMu.Lock()
	defer ctx.phaseMu.Unlock()
	if ctx.store == nil {
		return PhaseVersions{}, errStoreUnavailable
	}
	return resetPhaseVersionsAt(ctx.store, phase)
}

func stamp(ctx *JobContext, kind, id string, phaseVersion uint64) error {
	return stampAt(ctx.store, kind, id, phaseVersion)
}

// 版本必须在写入前有效。文件和元数据分别原子替换，任一失败均不能报告已提交。
func writeStamped[T any](ctx *JobContext, kind, id string, version uint64, write func(*T) error, value *T) error {
	if version == 0 {
		return errPhaseVersions
	}
	if err := write(value); err != nil {
		return err
	}
	return stamp(ctx, kind, id, version)
}

// stamped 判断产物戳是否等于当前阶段版本。
func stamped(ctx *JobContext, kind, id string, phaseVersion uint64) bool {
	return stampedAt(ctx.store, kind, id, phaseVersion)
}

// ----- 分块计划 -----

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
	ctx.cachedIDs = planEntryIDs(plan)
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

// planIDs 与计划写入共用一把锁。缓存只在首次读取或计划成功落盘时更新，
// 返回独立副本，避免调用方排序或过滤时改写计划。
func (ctx *JobContext) planIDs() ([]string, error) {
	ctx.planLock.Lock()
	defer ctx.planLock.Unlock()
	if ctx.cachedIDs == nil {
		plan, err := requirePlan(ctx)
		if err != nil {
			return nil, err
		}
		ctx.cachedIDs = planEntryIDs(plan)
	}
	return slices.Clone(ctx.cachedIDs), nil
}

// planChunks 返回计划中的有效块（按计划顺序）。
func planChunks(ctx *JobContext) ([]translate.Chunk, error) {
	plan, err := requirePlan(ctx)
	if err != nil {
		return nil, err
	}
	chunks := make([]translate.Chunk, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		chunk, found, err := ctx.artifacts.ReadChunk(entry.ID)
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
	constraints := activeConstraints(ctx)
	if constraints == nil {
		return nil
	}
	return lockedKanaTerms(*constraints)
}

func lockedKanaTerms(constraints translate.Constraints) []string {
	var terms []string
	for _, term := range constraints.Terms {
		if containsKana(term.LockedTranslation) {
			terms = append(terms, term.LockedTranslation)
		}
	}
	return terms
}

func containsKana(text string) bool {
	return strings.ContainsFunc(text, translate.IsKana)
}
