package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/textutil"
)

// JobEventName 是前端订阅的 Job 事件名（原 `translation://job`）。
const JobEventName = "translation:job"

// 普通进度的最小发送间隔。
const ProgressInterval = 5 * time.Second

// 生成预览的最小发送间隔。
const PreviewInterval = 150 * time.Millisecond

// 生成预览累计新增字节达到该值立即发送。
const PreviewBytes = 1024

// subFocusHold 是子任务焦点保持时长：期间只跟随同一个块。
//
// 并发子任务各自逐帧输出，若按「最后一条事件」直接接管，界面会以 150ms 级
// 频率在几块之间乱跳。焦点块结束时才让给其他仍在输出的块（ADR 0037）。
const subFocusHold = 5 * time.Second

// SystemNotification 是系统通知内容（宿主负责翻译成 OS 通知；离线实现直接丢弃）。
//
// 只承载用户可见的短文案：不得包含原文、译文、提示词或凭据。
type SystemNotification struct {
	Title string
	Body  string
}

// RecordingSink 是测试 / 离线验证用的事件出口：记录事件、通知与日志。
type RecordingSink struct {
	mu            sync.Mutex
	events        []contract.JobEvent
	notifications []SystemNotification
}

// NewRecordingSink 创建记录出口。
func NewRecordingSink() *RecordingSink { return &RecordingSink{} }

// Emit 实现 EventSink。
func (s *RecordingSink) Emit(event contract.JobEvent) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

// Log 实现 EventSink：按统一格式输出到标准 slog（测试可通过日志断言）。
func (s *RecordingSink) Log(level slog.Level, scope JobScope, role Role, phase Phase, chunk string, event string, fields []slog.Attr) {
	slog.Log(context.Background(), level, LogLine(scope, role, phase, chunk, event, fields))
}

// Notify 记录一条系统通知（按发送顺序）。
func (s *RecordingSink) Notify(notification SystemNotification) {
	s.mu.Lock()
	s.notifications = append(s.notifications, notification)
	s.mu.Unlock()
}

// Events 返回已发送事件（副本）。
func (s *RecordingSink) Events() []contract.JobEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.JobEvent(nil), s.events...)
}

// Notifications 返回已发送的系统通知（按发送顺序）。
func (s *RecordingSink) Notifications() []SystemNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SystemNotification(nil), s.notifications...)
}

// Last 返回最近一条事件。
func (s *RecordingSink) Last() (contract.JobEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) == 0 {
		return contract.JobEvent{}, false
	}
	return s.events[len(s.events)-1], true
}

// Len 返回事件条数。
func (s *RecordingSink) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

// IsEmpty 报告是否没有事件。
func (s *RecordingSink) IsEmpty() bool { return s.Len() == 0 }

// Clear 清空事件列表（通知保留）。
func (s *RecordingSink) Clear() {
	s.mu.Lock()
	s.events = nil
	s.mu.Unlock()
}

// SafeText 压平控制字符并限长；不得传入原文、译文、提示词或凭据。
func SafeText(value string, limit int) string {
	flattened := strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, value)
	head := textutil.Head(flattened, limit)
	if len(head) < len(flattened) {
		return head + "…"
	}
	return head
}

// LogLine 构造固定键值日志行：`novel= job= agent= phase= chunk= event= k=v`。
//
// fields 的值会经过 SafeText 清洗；调用方只传计数、耗时、原因码一类安全摘要，
// 不传正文与凭据。
func LogLine(scope JobScope, role Role, phase Phase, chunk string, event string, fields []slog.Attr) string {
	chunkText := "-"
	if chunk != "" {
		chunkText = SafeText(chunk, 32)
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "novel=%d job=%s agent=%s phase=%s chunk=%s event=%s",
		scope.NovelID,
		SafeText(scope.JobID, 64),
		SafeText(role.String(), 24),
		phase.String(),
		chunkText,
		SafeText(event, 48),
	)
	for _, field := range fields {
		builder.WriteByte(' ')
		builder.WriteString(SafeText(field.Key, 24))
		builder.WriteByte('=')
		builder.WriteString(SafeText(field.Value.String(), 160))
	}
	return builder.String()
}

// PreviewFromContract 把跨 IPC 预览转换为内核预览。
func PreviewFromContract(preview contract.Preview) Preview {
	return Preview{
		Summary:   preview.Summary,
		Reasoning: preview.Reasoning,
		Owner:     CurrentWorkFromContract(preview.Owner),
	}
}

// PreviewToContract 把内核预览转换为跨 IPC 预览。
func PreviewToContract(preview Preview) contract.Preview {
	return preview.ToContract()
}

// CurrentWorkFromContract 把跨 IPC 工作位置转换为内核类型；nil 返回 nil。
func CurrentWorkFromContract(work *contract.CurrentWork) *CurrentWork {
	if work == nil {
		return nil
	}
	return &CurrentWork{Page: work.Page, ChunkID: work.ChunkID, Role: Role(work.Role)}
}

// CurrentWorkToContract 把内核工作位置转换为跨 IPC 类型；nil 返回 nil。
func CurrentWorkToContract(work *CurrentWork) *contract.CurrentWork {
	if work == nil {
		return nil
	}
	converted := work.ToContract()
	return &converted
}

// RuntimeEvent 构造一条运行层事件（seq 与耗时由 JobEmitter 覆盖）。
func RuntimeEvent(scope JobScope, state JobState, phase Phase, usage TokenUsage, preview Preview, message string, errorCode *string) contract.JobEvent {
	event := contract.JobEvent{
		JobID:     scope.JobID,
		NovelID:   scope.NovelID,
		State:     state.ToContract(),
		Phase:     phase.ToContract(),
		Counts:    contract.JobCounts{},
		Usage:     usage.ToContract(),
		Preview:   preview.ToContract(),
		Message:   SafeText(message, 120),
		ErrorCode: nil,
	}
	if errorCode != nil {
		code := SafeText(*errorCode, 48)
		event.ErrorCode = &code
	}
	return event
}

// WorkEvent 构造带当前工作的进度事件。
func WorkEvent(scope JobScope, state JobState, phase Phase, counts JobCounts, current *CurrentWork, usage TokenUsage, message string) contract.JobEvent {
	event := RuntimeEvent(scope, state, phase, usage, Preview{}, message, nil)
	event.Counts = counts.ToContract()
	event.Current = CurrentWorkToContract(current)
	return event
}

// previewKey 是子任务预览槽位：同一角色同一块共用一槽。
type previewKey struct {
	role    Role
	chunkID string
}

type subPreview struct {
	preview Preview
	at      time.Time
}

// emitState 是 JobEmitter 的锁内状态。
type emitState struct {
	seq uint64

	hasLastSent     bool
	lastSent        time.Time
	hasLastPhase    bool
	lastPhase       Phase
	hasLastState    bool
	lastState       JobState
	lastCounts      contract.JobCounts
	lastPreviewSize int
	pending         *contract.JobEvent

	// mainPreview 是主会话最近一段非空预览；mainActive 表示主会话当前是否在生成。
	mainPreview Preview
	mainActive  bool
	// subSlots 是并发子任务的最近预览，按角色 + 块分槽。
	subSlots map[previewKey]subPreview
	// subFocus 是当前展示的子任务块；在该块生成结束前不切换。
	subFocus *previewKey
	// jobPhase 只由进度 / 状态事件推进，运行层预览不参与。
	hasJobPhase bool
	jobPhase    Phase
	// display 是最近一次实际下发的预览（无活跃生成时兜底，避免进度事件逐帧清空）。
	display Preview
}

func newEmitState() *emitState {
	return &emitState{subSlots: make(map[previewKey]subPreview)}
}

func (s *emitState) nextSeq() uint64 {
	s.seq++
	return s.seq
}

// prepared 是事件整理结果：判断按预览节流还是按普通进度节流。
type prepared struct {
	// isPreview 表示事件本身是否为运行层预览（message == "preview"）。
	isPreview bool
	// marker 表示是否为「该角色本轮生成结束」的空占位标记。
	marker bool
}

// prepare 把事件里的预览归入对应槽位，并盖上下发时要展示的预览。
//
// 运行层事件（含主会话与子任务）都由翻译服务归一化为 message == "preview"；
// 进度 / 状态事件才会推进 jobPhase。
func (s *emitState) prepare(event *contract.JobEvent, now time.Time) prepared {
	isPreview := event.Message == "preview"
	incoming := PreviewFromContract(event.Preview)
	marker := isPreview && incoming.IsEmpty()
	if isPreview || !incoming.IsEmpty() {
		s.route(incoming, now)
	}
	if !isPreview {
		s.hasJobPhase = true
		s.jobPhase = Phase(event.Phase)
	}

	display := s.selectDisplay(now)
	if display.IsEmpty() && !s.display.IsEmpty() {
		// 所有角色都刚结束一轮：保留上一段文本，直到新的生成接管。
		display = s.display
	}
	event.Preview = display.ToContract()
	s.display = display

	if isPreview && s.hasJobPhase {
		event.Phase = s.jobPhase.ToContract()
	}
	if !JobState(event.State).IsTerminal() {
		// 当前工作位置跟随实际展示的预览；主会话不标块。
		var current *CurrentWork
		if event.Preview.Owner != nil && Role(event.Preview.Owner.Role) != RoleMain {
			current = CurrentWorkFromContract(event.Preview.Owner)
		}
		event.Current = CurrentWorkToContract(current)
	}
	return prepared{isPreview: isPreview, marker: marker}
}

// route 把预览归入主会话或子任务槽位。
func (s *emitState) route(incoming Preview, now time.Time) {
	var role Role
	if incoming.Owner != nil {
		role = incoming.Owner.Role
	}
	if incoming.Owner == nil || role == RoleMain {
		if incoming.IsEmpty() {
			s.mainPreview = Preview{}
			s.mainActive = false
		} else {
			s.mainPreview = incoming
			s.mainActive = true
		}
		return
	}
	key := previewKey{role: role}
	if incoming.Owner.ChunkID != nil {
		key.chunkID = *incoming.Owner.ChunkID
	}
	if incoming.IsEmpty() {
		delete(s.subSlots, key)
		if s.subFocus != nil && *s.subFocus == key {
			s.subFocus = nil
		}
		return
	}
	s.subSlots[key] = subPreview{preview: incoming, at: now}
	if s.subFocus == nil {
		s.subFocus = &key
	}
}

// selectDisplay 选择本次要展示的预览：主会话优先，否则焦点子任务，最后兜底。
func (s *emitState) selectDisplay(now time.Time) Preview {
	if s.mainActive && !s.mainPreview.IsEmpty() {
		return s.mainPreview
	}
	// 焦点块仍在生成中则保持不动；超过保持窗口视为残留，重新选择。
	if s.subFocus != nil {
		if slot, ok := s.subSlots[*s.subFocus]; ok && now.Sub(slot.at) <= subFocusHold {
			return slot.preview
		}
		s.subFocus = nil
	}
	var selected *previewKey
	var latest subPreview
	for key, slot := range s.subSlots {
		if selected == nil || slot.at.After(latest.at) {
			candidate := key
			selected = &candidate
			latest = slot
		}
	}
	if selected != nil {
		s.subFocus = selected
		return latest.preview
	}
	if !s.mainPreview.IsEmpty() {
		return s.mainPreview
	}
	return Preview{}
}

// seal 分配 seq、补齐 Job 元数据并记录节流基准；返回可直接下发的事件。
func (s *emitState) seal(event *contract.JobEvent, now time.Time) uint64 {
	seq := s.nextSeq()
	event.Seq = seq
	if countsIsZero(event.Counts) {
		event.Counts = s.lastCounts
	}
	s.lastCounts = event.Counts
	s.lastState = JobState(event.State)
	s.hasLastState = true
	s.lastPhase = Phase(event.Phase)
	s.hasLastPhase = true
	s.lastSent = now
	s.hasLastSent = true
	s.lastPreviewSize = previewLenBytes(event.Preview)
	s.pending = nil
	return seq
}

// countsIsZero 判断计数是否全为 0（运行层只关心预览时沿用上一份已知计数）。
func countsIsZero(counts contract.JobCounts) bool { return counts == contract.JobCounts{} }

// previewLenBytes 返回跨 IPC 预览的字节数。
func previewLenBytes(preview contract.Preview) int {
	return len(preview.Summary) + len(preview.Reasoning)
}

// JobEmitter 是每 Job 一个的事件合并器：负责 seq、节流与 Flush。
//
// 把它作为 EventSink 传给运行层；业务进度事件与运行层预览共用同一 seq 序列。
// 计数全为 0 的事件（运行层只关心预览）沿用上一份已知计数，避免把界面计数
// 打回 0。
type JobEmitter struct {
	sink     EventSink
	scope    JobScope
	started  time.Time
	progress time.Duration
	preview  time.Duration
	bytes    int
	mu       sync.Mutex
	state    *emitState
}

// NewJobEmitter 构造事件合并器。
func NewJobEmitter(sink EventSink, scope JobScope) *JobEmitter {
	return &JobEmitter{
		sink:     sink,
		scope:    scope,
		started:  time.Now(),
		progress: ProgressInterval,
		preview:  PreviewInterval,
		bytes:    PreviewBytes,
		state:    newEmitState(),
	}
}

// withWindows 缩短节流窗口；仅测试使用。
func (e *JobEmitter) withWindows(progress, preview time.Duration, bytes int) *JobEmitter {
	e.progress = progress
	e.preview = preview
	e.bytes = bytes
	return e
}

// Seq 返回已分配的最大序号。
func (e *JobEmitter) Seq() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.seq
}

// Notify 发送系统通知：不参与事件节流，也不占用 seq。
func (e *JobEmitter) Notify(notification SystemNotification) {
	if notifier, ok := e.sink.(interface{ Notify(SystemNotification) }); ok {
		notifier.Notify(notification)
	}
}

// LastPreview 返回最近一次下发的预览（快照 / 刷新回填用）。
func (e *JobEmitter) LastPreview() Preview {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.display
}

// LastCurrent 返回最近一次下发预览的归属；主会话预览返回 nil。
func (e *JobEmitter) LastCurrent() *CurrentWork {
	preview := e.LastPreview()
	if preview.Owner == nil || preview.Owner.Role == RoleMain {
		return nil
	}
	return preview.Owner
}

// EmitNow 立即发送一条事件（跳过节流），返回分配的 seq。
func (e *JobEmitter) EmitNow(event contract.JobEvent) uint64 {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state.prepare(&event, now)
	return e.sealAndEmit(e.state, event, now)
}

// Flush 发送积压的合并事件（阶段结束、终态、关闭界面之前调用）。
func (e *JobEmitter) Flush() {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.pending == nil {
		return
	}
	event := *e.state.pending
	e.state.pending = nil
	e.sealAndEmit(e.state, event, now)
}

// sealAndEmit 在持有 state 锁的前提下分配 seq、补齐 Job 元数据并下发。
//
// 下发必须在锁内：EventSink 实现非阻塞且不回调本发射器（宿主投递、记录
// 追加、空实现），不会与 state 形成锁环。
func (e *JobEmitter) sealAndEmit(state *emitState, event contract.JobEvent, now time.Time) uint64 {
	seq := state.seal(&event, now)
	event.JobID = e.scope.JobID
	event.NovelID = e.scope.NovelID
	event.ElapsedMS = uint64(now.Sub(e.started).Milliseconds())
	e.sink.Emit(event)
	return seq
}

// accept 判定并处理一条事件：立即发送、合并等待或丢弃。
func (e *JobEmitter) accept(event contract.JobEvent) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.state
	prepared := state.prepare(&event, now)

	immediate := !state.hasLastState || state.lastState != JobState(event.State) ||
		!state.hasLastPhase || state.lastPhase != Phase(event.Phase) ||
		JobState(event.State).IsTerminal() || event.ErrorCode != nil || prepared.marker
	if immediate {
		e.sealAndEmit(state, event, now)
		return
	}

	elapsed := e.progress
	if state.hasLastSent {
		elapsed = now.Sub(state.lastSent)
	}

	if prepared.isPreview {
		bytes := previewLenBytes(event.Preview)
		growth := 0
		if bytes > state.lastPreviewSize {
			growth = bytes - state.lastPreviewSize
		}
		if elapsed >= e.preview || growth >= e.bytes {
			e.sealAndEmit(state, event, now)
		} else {
			// 预览优先：积压的最新预览覆盖普通进度。
			pending := event
			state.pending = &pending
		}
		return
	}

	// 普通进度：≥5s 且计数有变化才发送；窗口内的变化留作下一轮的合并候选。
	if event.Counts != state.lastCounts {
		if elapsed >= e.progress {
			e.sealAndEmit(state, event, now)
		} else {
			pending := event
			state.pending = &pending
		}
	}
}

// Emit 实现 EventSink：按 seq / 节流规则合并后下发。
func (e *JobEmitter) Emit(event contract.JobEvent) { e.accept(event) }

// Log 实现 EventSink：写 agent 目标的固定键值日志。
func (e *JobEmitter) Log(level slog.Level, scope JobScope, role Role, phase Phase, chunk string, event string, fields []slog.Attr) {
	slog.Log(context.Background(), level, LogLine(scope, role, phase, chunk, event, fields))
}

// 编译期接口断言：JobEmitter 必须始终实现 EventSink。
var _ EventSink = (*JobEmitter)(nil)
