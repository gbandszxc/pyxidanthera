// controls.go 实现单个抓取任务的运行控制句柄：暂停闸门与取消标志。
//
// 暂停请求即使先于等待者到达也会生效。取消时解除暂停，正在下载的当前项会下完再退出。
package crawl

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// TaskControls 是爬虫循环与 TaskManager 共享的运行控制句柄。
//
// 零值表示未暂停、未取消。
type TaskControls struct {
	mu        sync.Mutex
	wake      chan struct{} // nil 表示放行，暂停期间等待该通道关闭。
	cancelled atomic.Bool
	finished  bool // 收尾开始后，迟到的控制命令不得覆盖终态。
}

// NewTaskControls 返回未暂停、未取消的控制句柄。
func NewTaskControls() *TaskControls {
	return &TaskControls{}
}

// SetPaused 设置暂停状态。取消后不再接受迟到的暂停请求。
func (c *TaskControls) SetPaused(paused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setPausedLocked(paused)
}

func (c *TaskControls) setPausedLocked(paused bool) {
	if paused && !c.finished && !c.cancelled.Load() {
		if c.wake == nil {
			c.wake = make(chan struct{})
		}
	} else {
		c.resumeLocked()
	}
}

func (c *TaskControls) resumeLocked() {
	if c.wake != nil {
		close(c.wake)
		c.wake = nil
	}
}

func (c *TaskControls) pauseSignal() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wake
}

// IsPaused 报告当前是否暂停。
func (c *TaskControls) IsPaused() bool { return c.pauseSignal() != nil }

// Cancel 置取消标志并解除暂停（正在下载的当前项会下完再退出）。
func (c *TaskControls) Cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelLocked()
}

func (c *TaskControls) cancelLocked() {
	c.resumeLocked()
	c.cancelled.Store(true)
}

func (c *TaskControls) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finished = true
	c.resumeLocked()
}

// IsCancelled 报告是否已请求取消。
func (c *TaskControls) IsCancelled() bool {
	return c.cancelled.Load()
}

// WaitIfPaused 阻塞到解除暂停（或 ctx 结束），返回本次挂起时长；
// 未暂停时立即返回 0。挂起时长用于从超时判定中剔除暂停时间。
//
// 唤醒后必须复检暂停状态：唤醒与「再次暂停」之间存在窗口，若不复检，
// 等待者会在新暂停已生效后放行，主循环多抓一项（Rust wait_if_paused 的
// loop + changed() 语义即「醒来复检」）。
func (c *TaskControls) WaitIfPaused(ctx context.Context) time.Duration {
	wake := c.pauseSignal()
	if wake == nil {
		return 0
	}
	start := time.Now()
	for wake != nil {
		select {
		case <-wake:
			wake = c.pauseSignal()
		case <-ctx.Done():
			return time.Since(start)
		}
	}
	return time.Since(start)
}
