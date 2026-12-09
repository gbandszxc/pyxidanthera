// Package contract 定义跨 IPC 的纯数据类型。
//
// 所有字段显式标注 snake_case tag（encoding/json/v2 大小写敏感，无 tag 时只认
// Go 字段名）；字段名、可选性与类型逐字对照 Rust 侧的 serde 定义，是前后端与
// 各领域包共享的线上契约。本包不承载方法或业务逻辑。
package contract

import "encoding/json"

// NovelInput 是整篇翻译的输入小说，对应 Rust `translation_legacy::NovelInput`。
type NovelInput struct {
	NovelID     int64    `json:"novel_id"`
	Title       string   `json:"title"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
	Content     string   `json:"content"`
}

// StartResponse 是整篇翻译的启动结果，浮层据此区分「已创建 / 原文已是目标语言 / 加入既有任务」。
type StartResponse struct {
	Job                   TranslationJobSnapshot `json:"job"`
	AlreadyTargetLanguage bool                   `json:"already_target_language"`
}

// TranslationJobSnapshot 是 Job 快照：前端 store 的单一数据结构。
type TranslationJobSnapshot struct {
	JobID                 string         `json:"job_id"`
	NovelID               int64          `json:"novel_id"`
	State                 JobState       `json:"state"`
	Phase                 Phase          `json:"phase"`
	Counts                JobCounts      `json:"counts"`
	Current               *CurrentWork   `json:"current"`
	Usage                 TokenUsage     `json:"usage"`
	ElapsedMS             uint64         `json:"elapsed_ms"`
	Preview               Preview        `json:"preview"`
	Message               string         `json:"message"`
	ErrorCode             *string        `json:"error_code"`
	Seq                   uint64         `json:"seq"`
	ConstraintVersion     uint64         `json:"constraint_version"`
	Budget                BudgetSnapshot `json:"budget"`
	AlreadyTargetLanguage bool           `json:"already_target_language"`
	TargetLanguage        string         `json:"target_language"`
	ChunkIDs              []string       `json:"chunk_ids"`
	RefusedChunks         []string       `json:"refused_chunks"`
	SkippedChunks         []string       `json:"skipped_chunks"`
}

// JobList 是任务列表（内存索引 + 磁盘扫描，含重启后的 interrupted）。
type JobList struct {
	Seq  uint64                   `json:"seq"`
	Jobs []TranslationJobSnapshot `json:"jobs"`
}

// BudgetSnapshot 是预算快照，浮层展示 used / limit / remaining / manual_extra。
type BudgetSnapshot struct {
	Used        uint32 `json:"used"`
	Limit       uint32 `json:"limit"`
	Remaining   uint32 `json:"remaining"`
	ManualExtra uint32 `json:"manual_extra"`
}

// ConstraintTermEdit 是用户确认时对单个术语的修改。
//
// term_type / aliases / notes 在 Rust 侧带 serde default，缺省即空值，故标 omitempty
// 让前端可以省略（生成的 TS 中为可选字段）。
type ConstraintTermEdit struct {
	SourceTerm        string   `json:"source_term"`
	LockedTranslation string   `json:"locked_translation"`
	TermType          string   `json:"term_type,omitempty"`
	Aliases           []string `json:"aliases,omitempty"`
	Notes             string   `json:"notes,omitempty"`
}

// ChunkPreview 是浮层预览：原文 / 译文对照（只读）。
type ChunkPreview struct {
	ChunkID      string               `json:"chunk_id"`
	Order        uint32               `json:"order"`
	Segments     []PreviewSegment     `json:"segments"`
	Translated   []PreviewTranslation `json:"translated"`
	ContextPrev  string               `json:"context_prev"`
	ContextNext  string               `json:"context_next"`
	DraftVersion uint64               `json:"draft_version"`
	Reviewed     bool                 `json:"reviewed"`
	NeedsRepair  bool                 `json:"needs_repair"`
	Review       *PreviewReview       `json:"review"`
}

// PreviewSegment 是预览里的原文片段。
type PreviewSegment struct {
	ID   string `json:"id"`
	Page uint32 `json:"page"`
	Line uint32 `json:"line"`
	Text string `json:"text"`
	Kind string `json:"kind"`
}

// PreviewTranslation 是预览里的译文片段。
type PreviewTranslation struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// PreviewReview 是预览里的审查结论。
type PreviewReview struct {
	Verdict ReviewVerdict `json:"verdict"`
	Notes   string        `json:"notes"`
	Issues  []Issue       `json:"issues"`
}

// Issue 是单条审查问题，对应 Rust `translation::artifacts::Issue`。
type Issue struct {
	SegmentID string   `json:"segment_id"`
	Kind      string   `json:"kind"`
	Severity  Severity `json:"severity"`
	Detail    string   `json:"detail"`
}

// ConstraintsView 是约束浮层的只读视图（不产生副作用，也不阻塞运行中的 Job）。
type ConstraintsView struct {
	Version              uint64              `json:"version"`
	Terms                []AgentTerm         `json:"terms"`
	Style                string              `json:"style"`
	Conflicts            []ConflictGroupView `json:"conflicts"`
	Unresolved           []string            `json:"unresolved"`
	Frozen               bool                `json:"frozen"`
	AwaitingConfirmation bool                `json:"awaiting_confirmation"`
}

// AgentTerm 是 v2 术语，字段与模型工具 schema 一致。
type AgentTerm struct {
	SourceTerm        string   `json:"source_term"`
	LockedTranslation string   `json:"locked_translation"`
	TermType          string   `json:"term_type"`
	Aliases           []string `json:"aliases"`
	Notes             string   `json:"notes"`
}

// ConflictGroupView 是同一术语 / 类型的冲突候选值分组。
type ConflictGroupView struct {
	SourceTerm string              `json:"source_term"`
	TermType   string              `json:"term_type"`
	Values     []ConflictValueView `json:"values"`
}

// ConflictValueView 是冲突候选值；既有锁定译名没有来源块，chunk_id 记为空串。
type ConflictValueView struct {
	Value   string `json:"value"`
	ChunkID string `json:"chunk_id"`
}

// IssueView 是审查问题浮层的只读视图（detail 已限长并压平控制字符，不含原文 / 译文）。
type IssueView struct {
	ChunkID   string   `json:"chunk_id"`
	SegmentID string   `json:"segment_id"`
	Kind      string   `json:"kind"`
	Severity  Severity `json:"severity"`
	Detail    string   `json:"detail"`
}

// IssuesView 是全部单块审查问题的汇总。
type IssuesView struct {
	Issues           []IssueView `json:"issues"`
	AffectedChunks   []string    `json:"affected_chunks"`
	UnresolvedChunks []string    `json:"unresolved_chunks"`
	Reviewed         uint32      `json:"reviewed"`
	Total            uint32      `json:"total"`
}

// TranslationBook 是 v1 只读译文缓存，对应 Rust `translation_legacy::TranslationBook`。
//
// pages 的键在 Rust 侧是 usize，线上与 TranslationResult 一样按页号输出为对象键。
type TranslationBook struct {
	Bible StoryBible                  `json:"bible"`
	Pages map[uint32][]TranslatedLine `json:"pages"`
}

// StoryBible 是设定集（风格 + 锁定术语）。
type StoryBible struct {
	Style string `json:"style"`
	Terms []Term `json:"terms"`
}

// Term 是 v1 设定集中的术语。
type Term struct {
	Source      string   `json:"source"`
	Translation string   `json:"translation"`
	Kind        string   `json:"kind"`
	Aliases     []string `json:"aliases"`
	Notes       string   `json:"notes"`
}

// TranslatedLine 是阅读器投影的一行译文；Rust 两个模块的字段形状一致。
type TranslatedLine struct {
	Line uint32 `json:"line"`
	Text string `json:"text"`
}

// TranslationResult 是正式阅读器结果，对应 Rust `translation::artifacts::TranslationResult`。
type TranslationResult struct {
	NovelID        int64                       `json:"novel_id"`
	JobID          string                      `json:"job_id"`
	TargetLanguage string                      `json:"target_language"`
	Pages          map[uint32][]TranslatedLine `json:"pages"`
	Status         PublishStatus               `json:"status"`
	Unresolved     uint32                      `json:"unresolved"`
}

// TranslationProbe 是设置草稿的探测请求；Key 只用于本次请求，不写入配置或凭据库。
type TranslationProbe struct {
	APIURL string `json:"api_url"`
	// APIKey 省略表示不带自定义 Key（沿用已保存凭据）。
	APIKey *string `json:"api_key,omitempty"`
	// Model 为空串按服务端默认模型处理（Rust serde default 的等价形状）。
	Model string `json:"model,omitempty"`
	// Format 为空串按默认 chat_completions（Rust serde default 的等价形状）。
	Format string `json:"format,omitempty"`
	// TimeoutSeconds 是单请求超时；省略（nil）用设置页默认值，显式值按 Rust
	// `translation_timeout_seconds` 的夹取规则收敛到合法区间（显式 0 → 下限）。
	TimeoutSeconds *int64 `json:"timeout_seconds,omitempty"`
	// Extra 是额外请求参数，缺省为 `{}`。
	Extra json.RawMessage `json:"extra,omitempty"`
}

// PublishStatus 是发布状态。
type PublishStatus string

const (
	PublishStatusComplete       PublishStatus = "complete"
	PublishStatusPartial        PublishStatus = "partial"
	PublishStatusNeedsAttention PublishStatus = "needs_attention"
)

// ReviewVerdict 是单块审查结论。
type ReviewVerdict string

const (
	ReviewVerdictPass     ReviewVerdict = "pass"
	ReviewVerdictNeedsFix ReviewVerdict = "needs_fix"
)

// Severity 是问题严重度。
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityMajor    Severity = "major"
	SeverityMinor    Severity = "minor"
)
