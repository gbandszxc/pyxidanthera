// 派发控制位：暂停 / 取消 / 等待确认，以及按块的返工与定点修订计数。
//
// 三个信号彼此独立且语义不同（与 Rust `Control` 一致）：
//   - pause：停止派发（派发工具在每块前检查）；
//   - stop：让主运行的 supervisor 尽快停在最近的检查点；
//   - cancel：传播到运行层与子任务，立即中止请求流，且不可逆。
//
// 零值可用（等价于 `Control::default`）：令牌与映射按需懒初始化。

package translation

import (
	"sync"
	"sync/atomic"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
)

// Control 是派发控制位。并发安全；零值可直接使用。
type Control struct {
	pause                atomic.Bool
	awaitingConfirmation atomic.Bool
	confirmed            atomic.Bool

	cancelMu sync.Mutex
	cancel   agent.CancelToken

	stopMu sync.Mutex
	stop   agent.CancelToken

	rework roundCounters
	revise roundCounters

	notesMu    sync.Mutex
	resetNotes []string
}

// roundCounters 是按块的轮次计数（带锁）。
type roundCounters struct {
	mu     sync.Mutex
	rounds map[string]uint32
}

// bump 在锁内把指定块 +1；limited=true 时先检查额度（用尽返回 ok=false 且不
// 记账）。返回累计值与是否记账。
func (r *roundCounters) bump(chunkID string, limit uint32, limited bool) (uint32, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rounds == nil {
		r.rounds = make(map[string]uint32)
	}
	used := r.rounds[chunkID]
	if limited && used >= limit {
		return used, false
	}
	used++
	r.rounds[chunkID] = used
	return used, true
}

// get 读取指定块的计数；未出现的块按 0 计。
func (r *roundCounters) get(chunkID string) uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rounds[chunkID]
}

// snapshot 返回计数副本。
func (r *roundCounters) snapshot() map[string]uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	clone := make(map[string]uint32, len(r.rounds))
	for chunkID, used := range r.rounds {
		clone[chunkID] = used
	}
	return clone
}

// max 返回最大计数。
func (r *roundCounters) max() uint32 {
	var maxRounds uint32
	for _, used := range r.snapshot() {
		if used > maxRounds {
			maxRounds = used
		}
	}
	return maxRounds
}

// clear 清空全部计数。
func (r *roundCounters) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.rounds)
}

// NewControl 创建控制位（零值本身可用，保留显式构造点）。
func NewControl() *Control { return &Control{} }

// Pause 请求暂停派发，并让主运行停在最近检查点。
func (c *Control) Pause() {
	c.pause.Store(true)
	c.RequestStop()
}

// Resume 解除暂停并换发新的停止令牌。
func (c *Control) Resume() {
	c.pause.Store(false)
	c.resetStop()
}

// PauseRequested 报告是否请求了暂停。
func (c *Control) PauseRequested() bool { return c.pause.Load() }

// Cancel 取消任务：传播到运行层与子任务，并请求主运行停止。
func (c *Control) Cancel() {
	c.CancelToken().Cancel()
	c.RequestStop()
}

// Cancelled 报告是否已取消。取消不可逆：Resume 不会清除它。
func (c *Control) Cancelled() bool { return c.CancelToken().IsCancelled() }

// RequestStop 让主运行停在最近一个检查点（不丢已提交产物）。
func (c *Control) RequestStop() {
	c.stopMu.Lock()
	token := c.stop
	if token.Done() == nil {
		token = agent.NewCancelToken()
		c.stop = token
	}
	c.stopMu.Unlock()
	token.Cancel()
}

// ResetStop 换发新的停止令牌（恢复后旧令牌保持已取消）。
func (c *Control) ResetStop() { c.resetStop() }

// resetStop 换发停止令牌。
func (c *Control) resetStop() {
	c.stopMu.Lock()
	c.stop = agent.NewCancelToken()
	c.stopMu.Unlock()
}

// StopSignal 返回当前停止令牌：主运行在检查点边界检查它，暂停 / 取消时它被
// 取消，恢复后换成新令牌。
func (c *Control) StopSignal() agent.CancelToken {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	if c.stop.Done() == nil {
		c.stop = agent.NewCancelToken()
	}
	return c.stop
}

// CancelToken 返回任务取消令牌（子任务用 `.Child()` 派生）。零值返回永不取消
// 的占位令牌，调用方无需判空。
func (c *Control) CancelToken() agent.CancelToken {
	c.cancelMu.Lock()
	defer c.cancelMu.Unlock()
	if c.cancel.Done() == nil {
		c.cancel = agent.NewCancelToken()
	}
	return c.cancel
}

// SetAwaitingConfirmation 设置等待确认标记；置位时同时请求停止，让主运行停在
// 最近检查点等待用户确认。
func (c *Control) SetAwaitingConfirmation(value bool) {
	c.awaitingConfirmation.Store(value)
	if value {
		c.RequestStop()
	}
}

// AwaitingConfirmation 报告是否在等待用户确认。
func (c *Control) AwaitingConfirmation() bool { return c.awaitingConfirmation.Load() }

// MarkConfirmed 标记用户已确认。
func (c *Control) MarkConfirmed() { c.confirmed.Store(true) }

// Confirmed 报告用户是否已确认。
func (c *Control) Confirmed() bool { return c.confirmed.Load() }

// BumpRework 把单块返工轮次 +1 并返回累计值（允许超过上限，便于诊断）。
func (c *Control) BumpRework(chunkID string) uint32 {
	used, _ := c.rework.bump(chunkID, 0, false)
	return used
}

// ReworkRounds 返回单块已用返工轮次。
func (c *Control) ReworkRounds(chunkID string) uint32 { return c.rework.get(chunkID) }

// TryReserveRework 在额度未用尽时记一轮并返回 true；已用尽返回 false（不记账）。
//
// 派发工具逐块调用本方法：A 块额度用尽只拒绝 A，不影响同批其他块。
func (c *Control) TryReserveRework(chunkID string, limit uint32) bool {
	_, reserved := c.rework.bump(chunkID, limit, true)
	return reserved
}

// MaxReworkRounds 返回所有块已用轮次的最大值（兼容旧前端的整体字段）。
func (c *Control) MaxReworkRounds() uint32 { return c.rework.max() }

// ReworkMap 返回按块返工计数快照。
func (c *Control) ReworkMap() map[string]uint32 { return c.rework.snapshot() }

// ClearRework 清空全部块的返工计数（仅用户手动恢复任务时调用）。
func (c *Control) ClearRework() { c.rework.clear() }

// BumpRevise 把单块定点修订轮次 +1 并返回累计值（允许超过上限，便于诊断）。
func (c *Control) BumpRevise(chunkID string) uint32 {
	used, _ := c.revise.bump(chunkID, 0, false)
	return used
}

// ReviseRounds 返回单块已用定点修订轮次。
func (c *Control) ReviseRounds(chunkID string) uint32 { return c.revise.get(chunkID) }

// TryReserveRevise 在额度未用尽时记一轮并返回 true；已用尽返回 false（不记账）。
func (c *Control) TryReserveRevise(chunkID string, limit uint32) bool {
	_, reserved := c.revise.bump(chunkID, limit, true)
	return reserved
}

// ClearRevise 清空全部块的定点修订计数（仅用户手动恢复任务时调用）。
func (c *Control) ClearRevise() { c.revise.clear() }

// NoteReset 记录一次阶段重置（阶段 + 原因），供诊断与续跑提示。
func (c *Control) NoteReset(phase agent.Phase, reason string) {
	line, err := marshalCompact(map[string]string{"phase": string(phase), "reason": reason})
	if err != nil {
		return
	}
	c.notesMu.Lock()
	c.resetNotes = append(c.resetNotes, line)
	c.notesMu.Unlock()
}

// ResetNotes 返回阶段重置记录快照（最近在后）。
func (c *Control) ResetNotes() []string {
	c.notesMu.Lock()
	defer c.notesMu.Unlock()
	clone := make([]string, len(c.resetNotes))
	copy(clone, c.resetNotes)
	return clone
}
