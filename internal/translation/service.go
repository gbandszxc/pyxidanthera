// Package translation 承载整篇小说翻译 Job 服务的共享类型层、上下文、控制位、
// 存储适配、诊断 journal 与只读视图（对应 Rust `translation/service.rs` 的前半
// 与查询辅助）。生命周期、工具集、监督循环与导出分别在 service_*.go / tool_*.go /
// export.go 中实现，本包内共享这里的类型与字段。
//
// 设计要点与 Rust 一致：
//   - Job 状态由服务写入 manifest；运行层事件只作为预览上报，不推进状态机。
//   - 所有产物写入经 `translate.ArtifactIO`（Job 存储保证临时文件 + rename）。
//   - 暂停 = 停在最近检查点；取消立即传播并不可逆，两者互不覆盖。
package translation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
)

// NoopSink 是不产生任何输出的事件出口（无宿主或单元测试构造时使用）。
type NoopSink struct{}

// Emit 实现 agent.EventSink：丢弃事件。
func (NoopSink) Emit(contract.JobEvent) {}

// Log 实现 agent.EventSink：丢弃诊断。
func (NoopSink) Log(slog.Level, agent.JobScope, agent.Role, agent.Phase, string, string, []slog.Attr) {
}

// 编译期断言：NoopSink 必须始终实现事件出口。
var _ agent.EventSink = NoopSink{}

// ----- 凭据与模型装配 -----

// CredentialProvider 是翻译 API Key 的来源：生产走系统凭据存储，离线测试注入
// 固定 Key。零值等价于固定空 Key（不读取凭据库），便于测试构造。
type CredentialProvider struct {
	fixed *string
	key   *creds.TranslationKey
}

// NewKeyringCredentials 返回读取系统凭据库的凭据来源。
func NewKeyringCredentials() CredentialProvider {
	return CredentialProvider{key: creds.NewTranslationKey()}
}

// NewFixedCredentials 返回固定 Key 的凭据来源（离线测试用，不触碰凭据库）。
func NewFixedCredentials(key string) CredentialProvider {
	return CredentialProvider{fixed: &key}
}

// Read 读取 Key；found=false 表示从未配置。错误文案固定，不回显原文。
func (p CredentialProvider) Read() (key string, found bool, err error) {
	if p.fixed != nil {
		return *p.fixed, true, nil
	}
	if p.key == nil {
		return "", false, nil
	}
	return p.key.Read()
}

// ModelConfig 是本 Job 使用的模型配置。API Key 不导出且不参与任何字符串化，
// 避免日志或错误文案泄露凭据。
type ModelConfig struct {
	// Format 是协议字符串（chat_completions / responses / anthropic）。
	Format string
	// BaseURL 是接口基址。
	BaseURL string
	// Model 是模型 ID。
	Model string
	// Extra 是高级 JSON 扩展字段（已归一化的对象形状）。
	Extra map[string]any
	// TimeoutSeconds 是单请求总超时（秒）。
	TimeoutSeconds uint64
	// IdleTimeoutSeconds 是流间空闲看门狗（秒，ADR 0050）。
	IdleTimeoutSeconds uint64
	// SessionSeed 是会话头种子；同一 seed 跨重启恒定。
	SessionSeed string

	apiKey string
}

// String 返回脱敏摘要：任何输出都不得包含 API Key。
func (m ModelConfig) String() string {
	return fmt.Sprintf(
		"ModelConfig{format:%s base_url:%s model:%s timeout:%ds idle:%ds session_seed:%s}",
		m.Format, m.BaseURL, m.Model, m.TimeoutSeconds, m.IdleTimeoutSeconds, m.SessionSeed,
	)
}

// GoString 实现 %#v 的脱敏（fmt 用 GoStringer 而不是打印字段）。
func (m ModelConfig) GoString() string { return m.String() }

// SetAPIKey 设置 API Key（不导出字段，避免意外序列化或日志输出）。
func (m *ModelConfig) SetAPIKey(key string) { m.apiKey = key }

// NewClient 构造一次运行使用的模型客户端（共享连接池由 llm 包负责）。
//
// 校验顺序与 Rust `ModelConfig::model` 一致：格式 → 基址 → 超时 → 模型 ID →
// 端点 → 高级 JSON；错误文案逐字相同。
func (m ModelConfig) NewClient() (*llm.Client, error) {
	format, err := llm.ResolveFormat(m.Format)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(m.BaseURL) == "" {
		return nil, errors.New("翻译 API URL 无效")
	}
	if m.TimeoutSeconds == 0 {
		return nil, errors.New("翻译超时时间必须大于 0")
	}
	if len(m.Model) > 256 || hasControlRune(m.Model) {
		return nil, errors.New("翻译模型 ID 无效")
	}
	endpoint, err := llm.CompletionEndpoint(m.BaseURL, format)
	if err != nil {
		return nil, err
	}
	if err := llm.ValidateExtra(m.extraObject(), format); err != nil {
		return nil, err
	}
	idle := m.IdleTimeoutSeconds
	if idle < 1 {
		idle = 1
	}
	return llm.New(llm.Options{
		Format:      format,
		Endpoint:    endpoint,
		Model:       m.Model,
		APIKey:      m.apiKey,
		Timeout:     time.Duration(m.TimeoutSeconds) * time.Second,
		IdleTimeout: time.Duration(idle) * time.Second,
		Session:     llm.SessionID(m.SessionSeed),
	})
}

// RequestParams 返回输出上限与按协议归一化的扩展字段（思考参数见 ADR 0032）。
//
// Chat 协议的上限走 `max_completion_tokens`，为避免两个上限字段同时下发，这里
// 取出等值上限并移除该字段；Responses / Anthropic 使用 typed 上限。
func (m ModelConfig) RequestParams(inputChars int) (*uint64, map[string]any, error) {
	format, err := llm.ResolveFormat(m.Format)
	if err != nil {
		return nil, nil, err
	}
	defaults := llm.RequestDefaults(m.extraObject(), format, inputChars)
	params := defaults.AdditionalParams
	var cap *uint64
	if format == llm.FormatChatCompletions {
		if raw, present := params["max_completion_tokens"]; present {
			delete(params, "max_completion_tokens")
			if value, ok := asUint64(raw); ok {
				cap = &value
			}
		}
	}
	if cap == nil {
		cap = defaults.MaxTokens
	}
	return cap, params, nil
}

// extraObject 返回高级 JSON 对象；nil 视为空对象（与 Rust `json!({})` 一致）。
func (m ModelConfig) extraObject() map[string]any {
	if m.Extra == nil {
		return map[string]any{}
	}
	return m.Extra
}

// asUint64 把 JSON 数值转为 u64；非整数形状返回 ok=false。
func asUint64(value any) (uint64, bool) {
	switch typed := value.(type) {
	case float64:
		if typed < 0 || typed != float64(uint64(typed)) {
			return 0, false
		}
		return uint64(typed), true
	case int:
		if typed < 0 {
			return 0, false
		}
		return uint64(typed), true
	case int64:
		if typed < 0 {
			return 0, false
		}
		return uint64(typed), true
	case uint64:
		return typed, true
	case uint32:
		return uint64(typed), true
	default:
		return 0, false
	}
}

// hasControlRune 报告字符串是否含控制字符。
func hasControlRune(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ----- 服务主体 -----

// SettingsProvider 是设置快照来源；`*settings.Service` 直接满足。
type SettingsProvider interface {
	// Snapshot 返回当前设置快照；nil 表示尚未装配。
	Snapshot() *config.Settings
}

// ServiceInner 是服务共享状态：克隆出的 TranslationService 共享同一索引与世代。
type ServiceInner struct {
	// Diagnostic 是会话级详细诊断开关（默认关闭，重启复位）。
	Diagnostic atomic.Bool
	// Paths 是应用目录。
	Paths paths.Paths
	// Settings 是设置快照来源（启动时冻结到 JobContext）。
	Settings SettingsProvider
	// Generation 是缓存世代；清理成功后递增，迟到写入被拒绝。
	Generation *agent.CacheGeneration
	// Scheduler 是模型请求调度器（全局共享）。
	Scheduler *agent.Scheduler
	// Sink 是事件出口（宿主注入，禁止 Broadcast）。
	Sink agent.EventSink
	// Credentials 是翻译 API Key 来源。
	Credentials CredentialProvider

	// JobsMu 仅保护索引及各控制锁的引用计数，不在锁内等凭据或磁盘。
	commands map[string]*jobCommand
	JobsMu   sync.Mutex
	// Jobs 是活跃 Job 索引（进程内句柄）。
	Jobs map[agent.JobID]*JobHandle

	// NovelLocksMu 保护 NovelLocks。
	NovelLocksMu sync.Mutex
	// NovelLocks 是同一小说的串行锁：一次只允许一个 Job 运行。
	NovelLocks map[int64]*keyedMutex
}

// jobCommand 串行化同一 Job 的恢复、额度与清单操作。用户数包含等锁者，归零即回收。
type jobCommand struct {
	mu    sync.Mutex
	users int
}

func (s *TranslationService) lockJob(id string) func() {
	in := s.inner
	in.JobsMu.Lock()
	cmd := in.commands[id]
	if cmd == nil {
		cmd = &jobCommand{}
		in.commands[id] = cmd
	}
	cmd.users++
	in.JobsMu.Unlock()

	cmd.mu.Lock()
	return func() {
		cmd.mu.Unlock()
		in.JobsMu.Lock()
		cmd.users--
		if cmd.users == 0 {
			delete(in.commands, id)
		}
		in.JobsMu.Unlock()
	}
}

// TranslationService 是翻译 Job 服务。零值不可用；由生命周期单元构造。
type TranslationService struct {
	inner *ServiceInner
}

// JobHandle 是一个 Job 的运行期句柄：上下文、启动时刻、快照状态与运行标记。
type JobHandle struct {
	// Ctx 是 Job 上下文（只读共享）。
	Ctx *JobContext
	// Started 是句柄创建时刻（elapsed 基准）。
	Started time.Time

	// RuntimeMu 保护 Runtime。
	RuntimeMu sync.Mutex
	// Runtime 是内存快照状态（与 manifest 同口径，先内存后落盘）。
	Runtime JobRuntime

	// Running 标记 supervisor 是否在运行（防重入）。
	Running atomic.Bool
}

// JobRuntime 是 Job 的内存快照状态；由服务状态机推进，事件与快照都读它。
type JobRuntime struct {
	// State 是任务状态。
	State agent.JobState
	// Phase 是任务阶段。
	Phase agent.Phase
	// Counts 是计数快照。
	Counts agent.JobCounts
	// Current 是当前工作位置；空闲为 nil。
	Current *agent.CurrentWork
	// Usage 是累计用量。
	Usage agent.TokenUsage
	// Message 是安全摘要（不含正文与凭据）。
	Message string
	// ErrorCode 是稳定错误码；无错误为 nil。
	ErrorCode *string
	// ConstraintVersion 是约束版本。
	ConstraintVersion uint64
}

// RuntimeSnapshot 返回运行状态的副本（含 Current 深拷贝），供快照与事件使用。
func (h *JobHandle) RuntimeSnapshot() JobRuntime {
	if h == nil {
		return JobRuntime{}
	}
	h.RuntimeMu.Lock()
	defer h.RuntimeMu.Unlock()
	return cloneJobRuntime(h.Runtime)
}

// MutateRuntime 在锁内修改运行状态；修改函数不得调用会重入 RuntimeMu 的方法。
func (h *JobHandle) MutateRuntime(update func(*JobRuntime)) {
	if h == nil || update == nil {
		return
	}
	h.RuntimeMu.Lock()
	defer h.RuntimeMu.Unlock()
	update(&h.Runtime)
}

// cloneJobRuntime 复制运行状态；Current 是可选指针，必须深拷贝，避免快照持有
// 内部可变状态。
func cloneJobRuntime(runtime JobRuntime) JobRuntime {
	clone := runtime
	if runtime.Current != nil {
		current := *runtime.Current
		clone.Current = &current
	}
	if runtime.ErrorCode != nil {
		code := *runtime.ErrorCode
		clone.ErrorCode = &code
	}
	return clone
}

// TranslationExportNaming 是译文导出命名输入（`export_translation`）：meta 与
// 是否走文件名模板。
//
// 命令层从本地库离线解析：`novels` 表完整行（Templated=true，按 settings 模板
// 命名）或 `browse_history` 标题（仅标题，现行命名）；nil = 无本地信息，空标题
// 兜底（净化后文件名只剩 id）。
type TranslationExportNaming struct {
	// Meta 是导出文件名决策所需的元数据。
	Meta filename.ExportMeta
	// Templated 表示 meta 来自 `novels` 表完整行：模板命名可用。
	Templated bool
}

// ----- 构造与仓库访问 -----

// newServiceInner 创建共享内部状态；调度器参数从设置快照读取（非法值收敛）。
func newServiceInner(
	appPaths paths.Paths,
	settings SettingsProvider,
	generation *agent.CacheGeneration,
	sink agent.EventSink,
	credentials CredentialProvider,
) *ServiceInner {
	var snapshot *config.Settings
	if settings != nil {
		snapshot = settings.Snapshot()
	}
	if sink == nil {
		sink = NoopSink{}
	}
	return &ServiceInner{
		Paths:       appPaths,
		Settings:    settings,
		Generation:  generation,
		Scheduler:   agent.NewScheduler(agent.RuntimeConfigFromSettings(snapshot)),
		Sink:        sink,
		Credentials: credentials,
		Jobs:        make(map[agent.JobID]*JobHandle),
		commands:    make(map[string]*jobCommand),
		NovelLocks:  make(map[int64]*keyedMutex),
	}
}

// pathsRef 返回应用目录。
func (s *TranslationService) pathsRef() paths.Paths {
	if s == nil || s.inner == nil {
		return paths.Paths{}
	}
	return s.inner.Paths
}

// settingsSnapshot 返回当前设置副本；未装配时使用默认设置（与 Rust 的
// `unwrap_or_default` 一致）。
func (s *TranslationService) settingsSnapshot() config.Settings {
	if s == nil || s.inner == nil || s.inner.Settings == nil {
		return *config.Default()
	}
	snapshot := s.inner.Settings.Snapshot()
	if snapshot == nil {
		return *config.Default()
	}
	return *snapshot
}

// generationRef 返回缓存世代；未装配返回 nil。
func (s *TranslationService) generationRef() *agent.CacheGeneration {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Generation
}

// sinkRef 返回事件出口；未装配返回 NoopSink。
func (s *TranslationService) sinkRef() agent.EventSink {
	if s == nil || s.inner == nil || s.inner.Sink == nil {
		return NoopSink{}
	}
	return s.inner.Sink
}

// schedulerRef 返回调度器；未装配返回 nil。
func (s *TranslationService) schedulerRef() *agent.Scheduler {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Scheduler
}

// credentialsRef 返回凭据来源。
func (s *TranslationService) credentialsRef() CredentialProvider {
	if s == nil || s.inner == nil {
		return CredentialProvider{}
	}
	return s.inner.Credentials
}

// handle 查找活跃 Job 句柄。
func (s *TranslationService) handle(jobID string) (*JobHandle, bool) {
	if s == nil || s.inner == nil {
		return nil, false
	}
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	handle, ok := s.inner.Jobs[agent.JobID(jobID)]
	return handle, ok
}

// insertHandle 注册 Job 句柄（重复注册覆盖旧值，与 Rust HashMap::insert 一致）。
func (s *TranslationService) insertHandle(handle *JobHandle) {
	if s == nil || s.inner == nil || handle == nil || handle.Ctx == nil {
		return
	}
	jobID := handle.Ctx.scope.JobID
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	s.inner.Jobs[jobID] = handle
}

// removeHandle 移除 Job 句柄；返回被移除的句柄。
func (s *TranslationService) removeHandle(jobID string) (*JobHandle, bool) {
	if s == nil || s.inner == nil {
		return nil, false
	}
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	handle, ok := s.inner.Jobs[agent.JobID(jobID)]
	if ok {
		delete(s.inner.Jobs, agent.JobID(jobID))
	}
	return handle, ok
}

// handles 返回句柄索引的浅拷贝（临界区内只收集指针，磁盘读取在锁外）。
func (s *TranslationService) handles() map[agent.JobID]*JobHandle {
	if s == nil || s.inner == nil {
		return map[agent.JobID]*JobHandle{}
	}
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	clone := make(map[agent.JobID]*JobHandle, len(s.inner.Jobs))
	for jobID, handle := range s.inner.Jobs {
		clone[jobID] = handle
	}
	return clone
}

// novelLock 返回同一小说的串行锁（按需创建，永不回收，与 Rust 一致）。
func (s *TranslationService) novelLock(novelID int64) *keyedMutex {
	if s == nil || s.inner == nil {
		return newKeyedMutex()
	}
	s.inner.NovelLocksMu.Lock()
	defer s.inner.NovelLocksMu.Unlock()
	lock, ok := s.inner.NovelLocks[novelID]
	if !ok {
		lock = newKeyedMutex()
		s.inner.NovelLocks[novelID] = lock
	}
	return lock
}

// keyedMutex 是可按 context 取消获取的互斥锁：排队等待必须响应取消（Rust 用
// `tokio::sync::Mutex` 的同名语义），否则排队中的 Job 不受 cancel 影响。
type keyedMutex struct {
	token chan struct{}
}

// newKeyedMutex 创建未持有的锁。
func newKeyedMutex() *keyedMutex {
	mutex := &keyedMutex{token: make(chan struct{}, 1)}
	mutex.token <- struct{}{}
	return mutex
}

// acquire 获取锁；ctx 取消返回 false。成功返回后必须 release。
func (m *keyedMutex) acquire(ctx context.Context) bool {
	select {
	case <-m.token:
		return true
	case <-ctx.Done():
		return false
	}
}

// release 释放锁；重复释放无副作用。
func (m *keyedMutex) release() {
	select {
	case m.token <- struct{}{}:
	default:
	}
}

// ----- 构造所需常量 -----

// CoordinatorMinTurns 是主 Agent 单轮轮次下限。
//
// `translation_agent_max_turns` 约束的是单个子 Agent 一轮能走多少步；协调者要
// 串联扫描、冻结、翻译、审查、返工、整体复核与发布，默认 24 轮不够用。
const CoordinatorMinTurns uint32 = 48

// MaxTurnContinuations 是主 Agent 命中单轮轮次上限后的自动续跑次数（与无进展
// 续跑分开计数）。子 Agent 的轮次上限不续跑：单块在设置轮次内交不出产物就按块
// 失败，避免单块无限循环。
const MaxTurnContinuations uint32 = 2

// CanContinueAfterMaxTurns 报告是否还能再拉起一轮主 Agent（continuations 为已
// 续跑次数）。
func CanContinueAfterMaxTurns(continuations uint32) bool {
	return continuations < MaxTurnContinuations
}

// ----- 运行层事件归一化 -----

// jobProgressSink 把运行层（主会话与子任务）事件统一归一化为预览：不推进 Job
// 状态机，也不让运行层阶段覆盖 Job 阶段（ADR 0037）。
type jobProgressSink struct {
	emitter *agent.JobEmitter
}

// Emit 实现 agent.EventSink。
func (s jobProgressSink) Emit(event contract.JobEvent) {
	if event.State != agent.JobStateRunning.ToContract() {
		event.State = agent.JobStateRunning.ToContract()
		event.Preview = clearedPreview(event.Preview)
		event.Message = "preview"
		event.ErrorCode = nil
	} else if event.Message != "preview" {
		// run_start 等运行层杂项同样只作为空占位事件。
		event.Preview = clearedPreview(event.Preview)
		event.Message = "preview"
		event.ErrorCode = nil
	}
	if s.emitter != nil {
		s.emitter.Emit(event)
	}
}

// Log 实现 agent.EventSink：诊断日志交给事件合并器统一落盘。
func (s jobProgressSink) Log(level slog.Level, scope agent.JobScope, role agent.Role, phase agent.Phase, chunk string, event string, fields []slog.Attr) {
	if s.emitter != nil {
		s.emitter.Log(level, scope, role, phase, chunk, event, fields)
	}
}

// clearedPreview 清空预览正文但保留归属（「该角色本轮生成结束」占位）。
func clearedPreview(preview contract.Preview) contract.Preview {
	return contract.Preview{Owner: preview.Owner}
}

// ----- 查询视图类型（与跨 IPC 契约同型，直接复用） -----

// BudgetSnapshot 是预算快照（浮层展示用）。
type BudgetSnapshot = contract.BudgetSnapshot

// TranslationJobSnapshot 是 Job 快照：前端 store 的单一数据结构。
type TranslationJobSnapshot = contract.TranslationJobSnapshot

// JobList 是任务列表。
type JobList = contract.JobList

// ConstraintTermEdit 是用户确认时对单个术语的修改。
type ConstraintTermEdit = contract.ConstraintTermEdit

// ChunkPreview 是浮层预览：原文 / 译文对照（只读）。
type ChunkPreview = contract.ChunkPreview

// PreviewSegment 是预览里的原文片段。
type PreviewSegment = contract.PreviewSegment

// PreviewTranslation 是预览里的译文片段。
type PreviewTranslation = contract.PreviewTranslation

// PreviewReview 是预览里的审查结论。
type PreviewReview = contract.PreviewReview

// ConstraintsView 是约束浮层的只读视图（不产生副作用，也不阻塞运行中的 Job）。
type ConstraintsView = contract.ConstraintsView

// ConflictValueView 是同一术语 / 类型的冲突候选值。
type ConflictValueView = contract.ConflictValueView

// ConflictGroupView 是术语冲突分组。
type ConflictGroupView = contract.ConflictGroupView

// IssueView 是审查问题浮层的只读视图。
type IssueView = contract.IssueView

// IssuesView 是全部单块审查问题的汇总。
type IssuesView = contract.IssuesView

// ConstraintEdit 是确认请求体（术语修改 + 风格）。
type ConstraintEdit struct {
	// Terms 是术语修改列表。
	Terms []ConstraintTermEdit `json:"terms"`
	// Style 是用户确认后的全局风格。
	Style string `json:"style"`
}
