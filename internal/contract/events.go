package contract

// JobEvent 是一次 Job 状态 / 进度事件（冻结结构，前端快照同构），
// 对应 Rust `agent::events::JobEvent`。
//
// current 与 error_code 在 Rust 侧没有 skip_serializing_if，空闲时输出 null；
// preview.owner / current.page / current.chunk_id 则缺省不出现。
type JobEvent struct {
	// Seq 是每 Job 单调递增的序号，从 1 开始。
	Seq     uint64    `json:"seq"`
	JobID   string    `json:"job_id"`
	NovelID int64     `json:"novel_id"`
	State   JobState  `json:"state"`
	Phase   Phase     `json:"phase"`
	Counts  JobCounts `json:"counts"`
	// Current 是当前工作位置；空闲时为 null。
	Current   *CurrentWork `json:"current"`
	Usage     TokenUsage   `json:"usage"`
	ElapsedMS uint64       `json:"elapsed_ms"`
	Preview   Preview      `json:"preview"`
	// Message 仅安全摘要，不含原文 / 译文 / 提示词。
	Message   string  `json:"message"`
	ErrorCode *string `json:"error_code"`
}

// JobState 是任务状态；阶段与状态分离，等待确认 / 暂停 / 需要处理都可在检查后恢复。
type JobState string

const (
	JobStateQueued               JobState = "queued"
	JobStateRunning              JobState = "running"
	JobStateAwaitingConfirmation JobState = "awaiting_confirmation"
	JobStatePausing              JobState = "pausing"
	JobStatePaused               JobState = "paused"
	JobStateNeedsAttention       JobState = "needs_attention"
	JobStateCancelling           JobState = "cancelling"
	JobStateCancelled            JobState = "cancelled"
	JobStateInterrupted          JobState = "interrupted"
	JobStateCompleted            JobState = "completed"
	JobStateDeleted              JobState = "deleted"
)

// Phase 是任务阶段。
type Phase string

const (
	PhasePrepareSource      Phase = "prepare_source"
	PhasePrepareConstraints Phase = "prepare_constraints"
	PhaseTranslate          Phase = "translate"
	PhaseReview             Phase = "review"
	PhaseRepair             Phase = "repair"
	PhaseGlobalReview       Phase = "global_review"
	PhasePublish            Phase = "publish"
)

// Role 是 Agent 角色；子 Agent 默认一层，只有 Main 可以派发。
type Role string

const (
	RoleMain       Role = "main"
	RoleTranslator Role = "translator"
	RoleReviewer   Role = "reviewer"
	RoleScanner    Role = "scanner"
)

// JobCounts 是任务计数快照。
type JobCounts struct {
	Pages       uint32 `json:"pages"`
	Chunks      uint32 `json:"chunks"`
	Translated  uint32 `json:"translated"`
	Reviewed    uint32 `json:"reviewed"`
	NeedsRepair uint32 `json:"needs_repair"`
	Terms       uint32 `json:"terms"`
	// Skipped 是用户显式跳过的块数（如内容政策被拒），不计入翻译 / 审查目标。
	Skipped uint32 `json:"skipped"`
}

// TokenUsage 是 token 用量累计。
type TokenUsage struct {
	Input  uint64 `json:"input"`
	Output uint64 `json:"output"`
	Total  uint64 `json:"total"`
}

// CurrentWork 是当前工作位置（进度事件用）；page / chunk_id 缺省不出现。
type CurrentWork struct {
	Page    *uint32 `json:"page,omitempty"`
	ChunkID *string `json:"chunk_id,omitempty"`
	Role    Role    `json:"role"`
}

// Preview 是生成内容预览（仅用于界面实时展示，不落盘、不写日志正文）。
type Preview struct {
	Summary   string `json:"summary"`
	Reasoning string `json:"reasoning"`
	// Owner 标明这段内容由哪个角色、哪一块流式产出；缺省不出现。
	Owner *CurrentWork `json:"owner,omitempty"`
}

// TaskProgress 是 `task:progress` 事件载荷，对应 Rust `core::crawler::emit_progress`。
type TaskProgress struct {
	TaskID string `json:"task_id"`
	// Status 恒为 "running"。
	Status       string      `json:"status"`
	Done         int64       `json:"done"`
	Total        int64       `json:"total"`
	Skipped      int64       `json:"skipped"`
	CurrentTitle *string     `json:"current_title,omitempty"`
	FailedItem   *FailedItem `json:"failed_item,omitempty"`
}

// FailedItem 是单项抓取失败信息；title 未知时 Rust 输出 null。
type FailedItem struct {
	ID    int64   `json:"id"`
	Title *string `json:"title"`
	Error string  `json:"error"`
}

// TaskDone 是 `task:done` 事件载荷（终态一次）。
type TaskDone struct {
	TaskID  string `json:"task_id"`
	Status  string `json:"status"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Skipped int64  `json:"skipped"`
	Failed  int64  `json:"failed"`
}

// ConfirmExit 是 `app:confirm-exit` 事件载荷，原事件无负载。
type ConfirmExit struct{}
