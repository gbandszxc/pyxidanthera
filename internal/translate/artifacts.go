// 翻译产物 schema 与幂等读写。
//
// 本模块只依赖一个极小的 ArtifactIO 抽象，不关心宿主、路径根或文件系统；
// 生产环境由 Job 存储实现，离线测试用 MemoryIO。
//
// 所有产物都是带 `schema: 2` 与 `kind` 的 JSON 信封：
//   - schema 不匹配、kind 不匹配、字段缺失或 JSON 损坏都会返回可识别错误；
//   - 写入全部经 WriteAtomic，不会留下部分文件；
//   - 同一版本覆盖写入是幂等的；draft 拒绝版本回退。

package translate

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

// SchemaVersion 是当前产物 schema 版本。
const SchemaVersion uint32 = 2

// 产物错误码：错误文本前缀可被上层稳定识别，不得随文案改动。
const (
	errSchema    = "artifact_schema_mismatch"
	errKind      = "artifact_kind_mismatch"
	errInvalid   = "artifact_invalid"
	errInvalidID = "artifact_invalid_id"
	errVersion   = "draft_version_regression"
)

// 产物 kind：与文件名一起构成信封的身份，决定读取方能否解析。
const (
	kindSource       = "source"
	kindChunk        = "chunk"
	kindScan         = "scan"
	kindConstraints  = "constraints"
	kindDraft        = "draft"
	kindReview       = "review"
	kindMergeReport  = "merge-report"
	kindResult       = "result"
	kindGlobalReview = "global-review"
)

// ArtifactIO 是产物读写的唯一抽象：绝对路径规则由宿主负责，这里只处理 Job
// 相对路径。Read 在文件不存在时返回 found=false 且 err=nil；WriteAtomic 必须
// 保证要么完整替换、要么保持旧内容。
type ArtifactIO interface {
	// Read 读取文件；不存在返回 (nil, false, nil)。
	Read(path string) (data []byte, found bool, err error)
	// WriteAtomic 原子写入：要么完整替换，要么保持旧内容。
	WriteAtomic(path string, data []byte) error
	// Exists 报告文件是否存在。
	Exists(path string) bool
	// List 列出目录下直接子文件名（不含目录前缀），顺序不限。
	List(dir string) ([]string, error)
}

// TokenUsage 是 token 用量（v2 字段为 input / output / total）。
//
// 与 Rust `translation::artifacts::TokenUsage` 同型；注意与运行期
// `agent::TokenUsage` 的 Add 语义不同：本类型的 Add 以 input+output 重算 total。
type TokenUsage struct {
	// Input 是输入 token 数。
	Input uint64 `json:"input"`
	// Output 是输出 token 数。
	Output uint64 `json:"output"`
	// Total 是累计总数。
	Total uint64 `json:"total"`
}

// Add 累加另一份用量，并以 input+output 重算 total（饱和加法）。
func (u *TokenUsage) Add(other TokenUsage) {
	u.Input = saturatingAdd(u.Input, other.Input)
	u.Output = saturatingAdd(u.Output, other.Output)
	u.Total = saturatingAdd(u.Input, u.Output)
}

// TokenUsageFromLLM 把模型调用用量转换为产物用量。
//
// 真实用量缺失时 llm.Usage 已按 0 处理，这里不估算、不伪造。
func TokenUsageFromLLM(usage llm.Usage) TokenUsage {
	return TokenUsage{Input: usage.Input, Output: usage.Output, Total: usage.Total}
}

// saturatingAdd 返回 a+b，溢出时饱和到 u64 最大值。
func saturatingAdd(a, b uint64) uint64 {
	sum := a + b
	if sum > a {
		return sum
	}
	return ^uint64(0)
}

// Confidence 是扫描置信度。
type Confidence string

const (
	// ConfidenceHigh 是高置信度。
	ConfidenceHigh Confidence = "high"
	// ConfidenceMedium 是中置信度。
	ConfidenceMedium Confidence = "medium"
	// ConfidenceLow 是低置信度。
	ConfidenceLow Confidence = "low"
)

// ScanNote 是单块扫描记录。
type ScanNote struct {
	// ChunkID 是被扫描的块 ID。
	ChunkID string `json:"chunk_id"`
	// Terms 是扫描发现的术语。
	Terms []AgentTerm `json:"terms"`
	// Style 是块级风格描述。
	Style string `json:"style"`
	// Notes 是扫描备注。
	Notes string `json:"notes"`
	// Confidence 是扫描置信度。
	Confidence Confidence `json:"confidence"`
}

// Conflict 是术语冲突记录；不静默丢弃。
type Conflict struct {
	// SourceTerm 是原文术语。
	SourceTerm string `json:"source_term"`
	// ExistingTranslation 是既有锁定译名。
	ExistingTranslation string `json:"existing_translation"`
	// CandidateTranslation 是本次候选译名。
	CandidateTranslation string `json:"candidate_translation"`
	// ChunkID 是候选译名来源块。
	ChunkID string `json:"chunk_id"`
	// Notes 是冲突说明。
	Notes string `json:"notes"`
}

// Constraints 是冻结后的约束版本。
type Constraints struct {
	// Version 是约束版本（单调递增）。
	Version uint64 `json:"version"`
	// Terms 是锁定术语表。
	Terms []AgentTerm `json:"terms"`
	// Style 是全局风格。
	Style string `json:"style"`
	// Conflicts 是待用户确认的术语冲突。
	Conflicts []Conflict `json:"conflicts"`
	// Unresolved 是未解决的术语原文。
	Unresolved []string `json:"unresolved"`
	// Frozen 报告约束是否已冻结。
	Frozen bool `json:"frozen"`
}

// TranslatedSegment 是单片段译文。
type TranslatedSegment struct {
	// ID 是原文片段 ID（必须来自原文，模型不得自造）。
	ID string `json:"id"`
	// Text 是译文。
	Text string `json:"text"`
}

// Draft 是单块译文草稿。
type Draft struct {
	// ChunkID 是块 ID。
	ChunkID string `json:"chunk_id"`
	// Version 是草稿版本；写入时不得回退。
	Version uint64 `json:"version"`
	// Segments 是本块片段译文。
	Segments []TranslatedSegment `json:"segments"`
	// Usage 是本块累计 token 用量。
	Usage TokenUsage `json:"usage"`
	// Reviewed 报告该草稿是否已审查。
	Reviewed bool `json:"reviewed"`
	// NeedsRepair 报告该草稿是否需要返工。
	NeedsRepair bool `json:"needs_repair"`
}

// AgentTerm 是 v2 术语，字段与模型工具 schema 一致。
type AgentTerm = contract.AgentTerm

// Issue 是单条审查问题。
type Issue = contract.Issue

// TranslatedLine 是阅读器投影的一行译文。
type TranslatedLine = contract.TranslatedLine

// PublishStatus 是发布状态。
type PublishStatus = contract.PublishStatus

// ReviewVerdict 是审查结论。
type ReviewVerdict = contract.ReviewVerdict

// Severity 是问题严重度。
type Severity = contract.Severity

// 枚举常量与 IPC 契约保持同一取值，供本包与下游单元直接引用。
const (
	PublishStatusComplete       PublishStatus = contract.PublishStatusComplete
	PublishStatusPartial        PublishStatus = contract.PublishStatusPartial
	PublishStatusNeedsAttention PublishStatus = contract.PublishStatusNeedsAttention

	ReviewVerdictPass     ReviewVerdict = contract.ReviewVerdictPass
	ReviewVerdictNeedsFix ReviewVerdict = contract.ReviewVerdictNeedsFix

	SeverityCritical Severity = contract.SeverityCritical
	SeverityMajor    Severity = contract.SeverityMajor
	SeverityMinor    Severity = contract.SeverityMinor
)

// IsBlocking 报告问题是否为阻断发布的严重问题（Critical / Major）。
//
// Rust 侧是 `Issue::is_blocking` 方法；Issue 与 IPC 契约同型（类型别名），
// 不能在外部包上声明方法，因此以包级函数提供同一判定。
func IsBlocking(issue Issue) bool {
	return issue.Severity == SeverityCritical || issue.Severity == SeverityMajor
}

// Review 是单块审查记录。
type Review struct {
	// ChunkID 是被审查的块 ID。
	ChunkID string `json:"chunk_id"`
	// DraftVersion 是被审查的草稿版本。
	DraftVersion uint64 `json:"draft_version"`
	// Verdict 是审查结论。
	Verdict ReviewVerdict `json:"verdict"`
	// Issues 是审查发现的问题。
	Issues []Issue `json:"issues"`
	// Notes 是审查备注。
	Notes string `json:"notes"`
}

// MergeReport 是合并校验报告。
type MergeReport struct {
	// CoverageOK 报告片段覆盖是否完整。
	CoverageOK bool `json:"coverage_ok"`
	// OrderOK 报告片段顺序是否与原文一致。
	OrderOK bool `json:"order_ok"`
	// DuplicateIDs 是重复出现的片段 ID。
	DuplicateIDs []string `json:"duplicate_ids"`
	// MissingIDs 是缺失的片段 ID。
	MissingIDs []string `json:"missing_ids"`
	// MarkupIssues 是标记回填问题。
	MarkupIssues []Issue `json:"markup_issues"`
}

// GlobalReview 是整体复核记录。
type GlobalReview struct {
	// Passed 报告整体复核是否通过。
	Passed bool `json:"passed"`
	// SampleChunkIDs 是抽样复核的块 ID。
	SampleChunkIDs []string `json:"sample_chunk_ids"`
	// Notes 是复核备注。
	Notes string `json:"notes"`
}

// TranslationResult 是正式阅读器结果。
type TranslationResult = contract.TranslationResult

// ----------------------------------------------------------------------
// 固定路径
// ----------------------------------------------------------------------

// 固定产物路径（Job 相对路径）。
const (
	SourcePath       = "source/source.json"
	ConstraintsPath  = "preparation/constraints.json"
	MergeReportPath  = "reviews/merge-report.json"
	ResultPath       = "output/result.json"
	GlobalReviewPath = "output/global-review.json"
)

// ChunkSourcePath 返回块原文产物路径。
func ChunkSourcePath(chunkID string) string {
	return "chunks/" + chunkID + ".src.json"
}

// ScanPath 返回块扫描产物路径。
func ScanPath(chunkID string) string {
	return "preparation/scan-" + chunkID + ".json"
}

// DraftPath 返回块草稿产物路径。
func DraftPath(chunkID string) string {
	return "chunks/" + chunkID + ".draft.json"
}

// ReviewPath 返回块审查产物路径。
func ReviewPath(chunkID string) string {
	return "reviews/" + chunkID + ".json"
}

// ValidateChunkID 只接受 `c` + 至少四位十进制数字，杜绝路径穿越与误用。
func ValidateChunkID(chunkID string) error {
	digits, ok := strings.CutPrefix(chunkID, "c")
	if !ok || len(digits) < 4 || !isASCIIDigits(digits) {
		return fmt.Errorf("%s: %s", errInvalidID, chunkID)
	}
	return nil
}

// ----------------------------------------------------------------------
// 内存实现（测试 / 离线运行）
// ----------------------------------------------------------------------

// MemoryIO 是内存文件系统：写入即整体替换，读取返回副本；零值也可直接使用。
type MemoryIO struct {
	mu    sync.RWMutex
	files map[string][]byte
}

// NewMemoryIO 创建空的内存文件系统。
func NewMemoryIO() *MemoryIO {
	return &MemoryIO{files: make(map[string][]byte)}
}

// Paths 返回全部文件路径（字典序，便于测试断言）。
func (m *MemoryIO) Paths() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	paths := make([]string, 0, len(m.files))
	for path := range m.files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// Snapshot 返回全部文件内容的深拷贝快照。
func (m *MemoryIO) Snapshot() map[string][]byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	clone := make(map[string][]byte, len(m.files))
	for path, data := range m.files {
		copied := make([]byte, len(data))
		copy(copied, data)
		clone[path] = copied
	}
	return clone
}

// Clear 清空全部文件。
func (m *MemoryIO) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.files)
}

// Read 实现 ArtifactIO；返回副本，避免调用方改动内存文件内容。
func (m *MemoryIO) Read(path string) ([]byte, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.files[path]
	if !ok {
		return nil, false, nil
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	return copied, true, nil
}

// WriteAtomic 实现 ArtifactIO；内存实现天然原子。
func (m *MemoryIO) WriteAtomic(path string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = make(map[string][]byte)
	}
	stored := make([]byte, len(data))
	copy(stored, data)
	m.files[path] = stored
	return nil
}

// Exists 实现 ArtifactIO。
func (m *MemoryIO) Exists(path string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.files[path]
	return ok
}

// List 实现 ArtifactIO：只返回目录下的直接子文件名，按字典序。
func (m *MemoryIO) List(dir string) ([]string, error) {
	prefix := dir + "/"
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0)
	for path := range m.files {
		rest, ok := strings.CutPrefix(path, prefix)
		if !ok || strings.Contains(rest, "/") {
			continue
		}
		names = append(names, rest)
	}
	sort.Strings(names)
	return names, nil
}

// ----------------------------------------------------------------------
// Job 产物读写
// ----------------------------------------------------------------------

// JobArtifacts 是绑定到某个 Job 根目录的产物访问器。
type JobArtifacts struct {
	io ArtifactIO
}

// NewJobArtifacts 用给定的 IO 创建产物访问器。
func NewJobArtifacts(io ArtifactIO) *JobArtifacts {
	return &JobArtifacts{io: io}
}

// IO 返回底层 IO，便于调用方在需要时读取其他文件。
func (a *JobArtifacts) IO() ArtifactIO {
	return a.io
}

// WriteSource 写入原文映射。
func (a *JobArtifacts) WriteSource(doc *SourceDoc) error {
	return writeArtifactJSON(a.io, SourcePath, kindSource, doc)
}

// ReadSource 读取原文映射；不存在返回 found=false。
func (a *JobArtifacts) ReadSource() (SourceDoc, bool, error) {
	return readArtifactJSON[SourceDoc](a.io, SourcePath, kindSource)
}

// WriteChunk 写入块原文；块 ID 非法时在落盘前拒绝。
func (a *JobArtifacts) WriteChunk(chunk *Chunk) error {
	if err := ValidateChunkID(chunk.ID); err != nil {
		return err
	}
	return writeArtifactJSON(a.io, ChunkSourcePath(chunk.ID), kindChunk, chunk)
}

// ReadChunk 读取块原文；块 ID 非法时在读取前拒绝。
func (a *JobArtifacts) ReadChunk(chunkID string) (Chunk, bool, error) {
	return readChunkArtifact(a.io, chunkID, ChunkSourcePath(chunkID), kindChunk, func(v *Chunk) string { return v.ID })
}

// ListChunks 返回已落盘的块 ID，按数字升序排列。
//
// 只接受 `chunks/<id>.src.json` 且 ID 合法的文件；目录读取失败会返回错误，
// 而不是静默当作空 Job。
func (a *JobArtifacts) ListChunks() ([]string, error) {
	names, err := a.io.List("chunks")
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(names))
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".src.json")
		if !ok || ValidateChunkID(id) != nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		left, right := artifactChunkOrder(ids[i]), artifactChunkOrder(ids[j])
		if left != right {
			return left < right
		}
		return ids[i] < ids[j]
	})
	return ids, nil
}

// artifactChunkOrder 提取块 ID 的数值；非法 ID 排在最后（Rust 以 u32::MAX 兜底）。
func artifactChunkOrder(chunkID string) uint32 {
	digits, ok := strings.CutPrefix(chunkID, "c")
	if !ok {
		return math.MaxUint32
	}
	value, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return math.MaxUint32
	}
	return uint32(value)
}

// WriteScan 写入块扫描记录。
func (a *JobArtifacts) WriteScan(note *ScanNote) error {
	if err := ValidateChunkID(note.ChunkID); err != nil {
		return err
	}
	return writeArtifactJSON(a.io, ScanPath(note.ChunkID), kindScan, note)
}

// ReadScan 读取块扫描记录。
func (a *JobArtifacts) ReadScan(chunkID string) (ScanNote, bool, error) {
	return readChunkArtifact(a.io, chunkID, ScanPath(chunkID), kindScan, func(v *ScanNote) string { return v.ChunkID })
}

// WriteConstraints 写入约束版本。
func (a *JobArtifacts) WriteConstraints(constraints *Constraints) error {
	return writeArtifactJSON(a.io, ConstraintsPath, kindConstraints, constraints)
}

// ReadConstraints 读取约束版本。
func (a *JobArtifacts) ReadConstraints() (Constraints, bool, error) {
	return readArtifactJSON[Constraints](a.io, ConstraintsPath, kindConstraints)
}

// WriteDraft 写入草稿：同版本幂等覆盖，拒绝版本回退。
//
// 回退检查只读 data.version，不反序列化整份旧草稿；文件级损坏（JSON / schema /
// kind）仍会阻塞写入，仅旧草稿 data 中 version 以外的字段损坏时放行覆盖，由新
// 写入自愈。
func (a *JobArtifacts) WriteDraft(draft *Draft) error {
	if err := ValidateChunkID(draft.ChunkID); err != nil {
		return err
	}
	path := DraftPath(draft.ChunkID)
	existing, found, err := readArtifactJSON[artifactDraftVersionHead](a.io, path, kindDraft)
	if err != nil {
		return err
	}
	if found && draft.Version < existing.Version {
		return fmt.Errorf("%s: %s: %d < %d", errVersion, draft.ChunkID, draft.Version, existing.Version)
	}
	return writeArtifactJSON(a.io, path, kindDraft, draft)
}

// ReadDraft 读取草稿。
func (a *JobArtifacts) ReadDraft(chunkID string) (Draft, bool, error) {
	return readChunkArtifact(a.io, chunkID, DraftPath(chunkID), kindDraft, func(v *Draft) string { return v.ChunkID })
}

// WriteReview 写入单块审查记录。
func (a *JobArtifacts) WriteReview(review *Review) error {
	if err := ValidateChunkID(review.ChunkID); err != nil {
		return err
	}
	return writeArtifactJSON(a.io, ReviewPath(review.ChunkID), kindReview, review)
}

// ReadReview 读取单块审查记录。
func (a *JobArtifacts) ReadReview(chunkID string) (Review, bool, error) {
	return readChunkArtifact(a.io, chunkID, ReviewPath(chunkID), kindReview, func(v *Review) string { return v.ChunkID })
}

// WriteMergeReport 写入合并校验报告。
func (a *JobArtifacts) WriteMergeReport(report *MergeReport) error {
	return writeArtifactJSON(a.io, MergeReportPath, kindMergeReport, report)
}

// ReadMergeReport 读取合并校验报告。
func (a *JobArtifacts) ReadMergeReport() (MergeReport, bool, error) {
	return readArtifactJSON[MergeReport](a.io, MergeReportPath, kindMergeReport)
}

// WriteResult 写入正式阅读器结果。
func (a *JobArtifacts) WriteResult(result *TranslationResult) error {
	return writeArtifactJSON(a.io, ResultPath, kindResult, result)
}

// ReadResult 读取正式阅读器结果。
func (a *JobArtifacts) ReadResult() (TranslationResult, bool, error) {
	return readArtifactJSON[TranslationResult](a.io, ResultPath, kindResult)
}

// WriteGlobalReview 写入整体复核记录。
func (a *JobArtifacts) WriteGlobalReview(review *GlobalReview) error {
	return writeArtifactJSON(a.io, GlobalReviewPath, kindGlobalReview, review)
}

// ReadGlobalReview 读取整体复核记录。
func (a *JobArtifacts) ReadGlobalReview() (GlobalReview, bool, error) {
	return readArtifactJSON[GlobalReview](a.io, GlobalReviewPath, kindGlobalReview)
}

// ----------------------------------------------------------------------
// JSON 信封
// ----------------------------------------------------------------------

// artifactEnvelope 是全部产物的 JSON 信封；读写共用同一形状。
type artifactEnvelope[T any] struct {
	Schema uint32 `json:"schema"`
	Kind   string `json:"kind"`
	Data   T      `json:"data"`
}

// artifactDraftVersionHead 是版本回退检查的轻量读取头：只取 data.version。
type artifactDraftVersionHead struct {
	Version uint64 `json:"version"`
}

// writeArtifactJSON 序列化信封并经 IO 原子写入；序列化失败归入 artifact_invalid。
func writeArtifactJSON[T any](io ArtifactIO, path, kind string, data T) error {
	raw, err := jsonv2.Marshal(artifactEnvelope[T]{Schema: SchemaVersion, Kind: kind, Data: data})
	if err != nil {
		return fmt.Errorf("%s: %s", errInvalid, path)
	}
	return io.WriteAtomic(path, raw)
}

// 文件名、请求 ID、信封中的块身份必须一致。恢复时拒绝被错放或互换的合法文件。
func readChunkArtifact[T any](io ArtifactIO, id, path, kind string, identity func(*T) string) (T, bool, error) {
	var zero T
	if err := ValidateChunkID(id); err != nil {
		return zero, false, err
	}
	data, found, err := readArtifactJSON[T](io, path, kind)
	if found && identity(&data) != id {
		return zero, false, fmt.Errorf("%s: %s", errInvalid, path)
	}
	return data, found, err
}

// readArtifactJSON 读取信封并一步反序列化到目标类型。
//
// 先按 Rust serde 语义校验信封（schema / kind / 必填字段 / 枚举取值），再反序列化
// 取 data；任何校验失败都返回可识别错误，绝不把损坏文件当成空产物。
func readArtifactJSON[T any](io ArtifactIO, path, expectedKind string) (T, bool, error) {
	var zero T
	raw, found, err := io.Read(path)
	if err != nil {
		return zero, false, err
	}
	if !found {
		return zero, false, nil
	}
	if err := verifyArtifactEnvelope[T](raw, path, expectedKind); err != nil {
		return zero, false, err
	}
	var env artifactEnvelope[T]
	if err := jsonv2.Unmarshal(raw, &env); err != nil {
		return zero, false, fmt.Errorf("%s: %s", errInvalid, path)
	}
	return env.Data, true, nil
}

// verifyArtifactEnvelope 按 Rust serde 的必填语义校验信封。
//
// 错误优先级与 Rust `classify_read_error` 一致：JSON 损坏 / schema 缺失或非法
// → artifact_invalid；schema 版本不符 → artifact_schema_mismatch；kind 缺失或
// 非法 → artifact_invalid；kind 不符 → artifact_kind_mismatch；其余 data 问题
// → artifact_invalid。字段校验覆盖嵌套结构（缺失字段、未知枚举值、非 Option
// 字段为 null），因此旧文件被手工截断时不会被静默读成零值。
func verifyArtifactEnvelope[T any](raw []byte, path, expectedKind string) error {
	invalid := fmt.Errorf("%s: %s", errInvalid, path)
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return invalid
	}
	if _, err := decoder.ReadToken(); err != nil {
		return invalid
	}

	var (
		schema     uint64
		haveSchema bool
		schemaBad  bool
		kind       string
		haveKind   bool
		kindBad    bool
		haveData   bool
		dataErr    error
	)
	for decoder.PeekKind() != jsontext.KindEndObject {
		nameToken, err := decoder.ReadToken()
		if err != nil {
			return invalid
		}
		if nameToken.Kind() != jsontext.KindString {
			return invalid
		}
		switch nameToken.String() {
		case "schema":
			haveSchema = true
			if decoder.PeekKind() != jsontext.KindNumber {
				// schema 必须是 JSON 整数；其他类型与 Rust `as_u64` 的 None 同归
				// artifact_invalid。SkipValue 消费完整值，保持解析器对齐。
				if err := decoder.SkipValue(); err != nil {
					return invalid
				}
				schemaBad = true
				continue
			}
			token, err := decoder.ReadToken()
			if err != nil {
				return invalid
			}
			value, err := token.Uint()
			if err != nil {
				schemaBad = true
				continue
			}
			schema = value
		case "kind":
			haveKind = true
			if decoder.PeekKind() != jsontext.KindString {
				if err := decoder.SkipValue(); err != nil {
					return invalid
				}
				kindBad = true
				continue
			}
			token, err := decoder.ReadToken()
			if err != nil {
				return invalid
			}
			kind = token.String()
		case "data":
			haveData = true
			if dataErr != nil {
				// 已经无法可靠校验过一次 data；跳过重复成员，让优先级判定生效。
				if err := decoder.SkipValue(); err != nil {
					return invalid
				}
				continue
			}
			if err := verifyArtifactValue(decoder, reflect.TypeFor[T]()); err != nil {
				dataErr = err
			}
		default:
			if err := decoder.SkipValue(); err != nil {
				return invalid
			}
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return invalid
	}
	// 与 serde_json::from_slice 一致：信封之后不得有尾随内容。
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return invalid
	}

	// 错误优先级：schema 缺失/非法 → invalid；版本不符 → schema；kind 缺失/非法
	// → invalid；kind 不符 → kind；data 缺失/损坏 → invalid。
	if !haveSchema || schemaBad {
		return invalid
	}
	if schema != uint64(SchemaVersion) {
		return fmt.Errorf("%s: %s: found %d, expected %d", errSchema, path, schema, SchemaVersion)
	}
	if !haveKind || kindBad {
		return invalid
	}
	if kind != expectedKind {
		return fmt.Errorf("%s: %s", errKind, path)
	}
	if !haveData || dataErr != nil {
		return invalid
	}
	return nil
}

// verifyArtifactValue 流式校验一个 JSON 值是否符合 Go 结构体的 serde 必填语义。
//
// 只支持产物实际用到的类型（结构体 / 切片 / 数组 / map / 字符串 / 数字 / 布尔 /
// 指针），不解码值本身，因此内存开销与 JSON 大小无关。
//
// 不变量：无论成功还是失败，verifyArtifactValue 都恰好消费完整的 JSON 值，调用方可以
// 继续解析后续成员；信封读取因此能先在 data 损坏时仍按 schema / kind 优先级
// 分类错误，而不是被半截解析带偏。
func verifyArtifactValue(decoder *jsontext.Decoder, target reflect.Type) error {
	if target.Kind() == reflect.Pointer {
		if decoder.PeekKind() == jsontext.KindNull {
			return decoder.SkipValue()
		}
		return verifyArtifactValue(decoder, target.Elem())
	}
	if decoder.PeekKind() == jsontext.KindNull {
		if err := decoder.SkipValue(); err != nil {
			return err
		}
		return errArtifactShape
	}

	switch target.Kind() {
	case reflect.Struct:
		if decoder.PeekKind() != jsontext.KindBeginObject {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			return errArtifactShape
		}
		return verifyArtifactStruct(decoder, target)
	case reflect.Slice, reflect.Array:
		if decoder.PeekKind() != jsontext.KindBeginArray {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			return errArtifactShape
		}
		return verifyArtifactArray(decoder, target.Elem())
	case reflect.Map:
		if decoder.PeekKind() != jsontext.KindBeginObject {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			return errArtifactShape
		}
		return verifyArtifactMap(decoder, target.Elem())
	case reflect.String:
		if values, ok := artifactEnumValues[target]; ok {
			token, err := decoder.ReadToken()
			if err != nil {
				return err
			}
			if token.Kind() != jsontext.KindString {
				return errArtifactShape
			}
			if !values[token.String()] {
				return errArtifactShape
			}
			return nil
		}
	}
	return decoder.SkipValue()
}

// errArtifactShape 是校验失败内部哨兵；对外统一映射为 artifact_invalid。
var errArtifactShape = errors.New("artifact shape mismatch")

// verifyArtifactStruct 校验对象：全部结构体字段必须出现（未知成员忽略，与 serde 默认一致），
// 字段值递归校验。即使中途发现语义错误也会消费完整个对象再返回第一个错误。
func verifyArtifactStruct(decoder *jsontext.Decoder, target reflect.Type) error {
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return errArtifactShape
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	info := artifactStructInfoFor(target)
	seen := 0
	var firstErr error
	for decoder.PeekKind() != jsontext.KindEndObject {
		nameToken, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		if nameToken.Kind() != jsontext.KindString {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			if firstErr == nil {
				firstErr = errArtifactShape
			}
			continue
		}
		index, ok := info.index[nameToken.String()]
		if !ok || firstErr != nil {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			continue
		}
		seen++
		if err := verifyArtifactValue(decoder, info.types[index]); err != nil {
			firstErr = err
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	if firstErr != nil {
		return firstErr
	}
	if seen != len(info.types) {
		return errArtifactShape
	}
	return nil
}

// verifyArtifactArray 校验 JSON 数组的每个元素；中途出错仍消费完数组再返回第一个错误。
func verifyArtifactArray(decoder *jsontext.Decoder, element reflect.Type) error {
	if decoder.PeekKind() != jsontext.KindBeginArray {
		return errArtifactShape
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	var firstErr error
	for decoder.PeekKind() != jsontext.KindEndArray {
		if firstErr != nil {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			continue
		}
		if err := verifyArtifactValue(decoder, element); err != nil {
			firstErr = err
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	return firstErr
}

// verifyArtifactMap 校验 JSON 对象的每个成员值；键类型（如 u32）由反序列化阶段校验。
func verifyArtifactMap(decoder *jsontext.Decoder, element reflect.Type) error {
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return errArtifactShape
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	var firstErr error
	for decoder.PeekKind() != jsontext.KindEndObject {
		keyToken, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		if keyToken.Kind() != jsontext.KindString {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			if firstErr == nil {
				firstErr = errArtifactShape
			}
			continue
		}
		if firstErr != nil {
			if err := decoder.SkipValue(); err != nil {
				return err
			}
			continue
		}
		if err := verifyArtifactValue(decoder, element); err != nil {
			firstErr = err
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	return firstErr
}

// artifactStructInfo 是缓存的结构体 JSON 字段元数据（产物结构体不使用 embedding）。
type artifactStructInfo struct {
	index map[string]int
	types []reflect.Type
}

// artifactStructInfoCache 缓存结构体字段元数据，避免每次读产物都做反射扫描。
var artifactStructInfoCache sync.Map

// artifactStructInfoFor 返回结构体的字段元数据；全部导出字段都是必填（Rust serde 未使用
// `#[serde(default)]` 或 `skip_serializing_if`）。
func artifactStructInfoFor(target reflect.Type) *artifactStructInfo {
	if cached, ok := artifactStructInfoCache.Load(target); ok {
		return cached.(*artifactStructInfo)
	}
	info := &artifactStructInfo{
		index: make(map[string]int, target.NumField()),
		types: make([]reflect.Type, 0, target.NumField()),
	}
	for index := range target.NumField() {
		field := target.Field(index)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		info.index[name] = len(info.types)
		info.types = append(info.types, field.Type)
	}
	actual, _ := artifactStructInfoCache.LoadOrStore(target, info)
	return actual.(*artifactStructInfo)
}

// artifactEnumValues 是 serde 枚举的合法字符串值；读取时拒绝未知取值（与 Rust 一致）。
var artifactEnumValues = map[reflect.Type]map[string]bool{
	reflect.TypeFor[SegmentKind](): {
		string(SegmentKindText):    true,
		string(SegmentKindChapter): true,
		string(SegmentKindRuby):    true,
		string(SegmentKindMarkup):  true,
	},
	reflect.TypeFor[Confidence](): {
		string(ConfidenceHigh):   true,
		string(ConfidenceMedium): true,
		string(ConfidenceLow):    true,
	},
	reflect.TypeFor[PublishStatus](): {
		string(PublishStatusComplete):       true,
		string(PublishStatusPartial):        true,
		string(PublishStatusNeedsAttention): true,
	},
	reflect.TypeFor[ReviewVerdict](): {
		string(ReviewVerdictPass):     true,
		string(ReviewVerdictNeedsFix): true,
	},
	reflect.TypeFor[Severity](): {
		string(SeverityCritical): true,
		string(SeverityMajor):    true,
		string(SeverityMinor):    true,
	},
}
