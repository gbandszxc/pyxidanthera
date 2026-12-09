// controls.go 实现单个抓取任务的运行控制句柄：暂停闸门与取消标志。
//
// 语义对齐 Rust `core/task_manager.rs` 的 `TaskControls`：
//   - 暂停闸门用「关闭即放行」的 channel 表达（watch<bool> 的等价物）；写入
//     暂停状态时无条件生效，不会因爬虫尚未开始等待而丢失暂停请求；
//   - 取消同时解除暂停，正在下载的当前项会下完再退出循环。
package crawl

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// TaskControls 是爬虫循环与 TaskManager 共享的运行控制句柄。
//
// 零值不可用；用 NewTaskControls 构造。
type TaskControls struct {
	mu        sync.Mutex
	paused    bool
	wake      chan struct{} // 恢复时关闭；每次重新暂停换新 channel
	cancelled atomic.Bool
}

// NewTaskControls 返回未暂停、未取消的控制句柄。
func NewTaskControls() *TaskControls {
	return &TaskControls{wake: make(chan struct{})}
}

// SetPaused 设置暂停状态：true 时后续 WaitIfPaused 阻塞，false 时唤醒全部等待者。
func (c *TaskControls) SetPaused(paused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if paused == c.paused {
		return
	}
	if paused {
		c.paused = true
		c.wake = make(chan struct{})
		return
	}
	c.paused = false
	close(c.wake)
}

// IsPaused 报告当前是否暂停。
func (c *TaskControls) IsPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

// Cancel 置取消标志并解除暂停（正在下载的当前项会下完再退出）。
func (c *TaskControls) Cancel() {
	c.cancelled.Store(true)
	c.SetPaused(false)
}

// IsCancelled 报告是否已请求取消。
func (c *TaskControls) IsCancelled() bool {
	return c.cancelled.Load()
}

// waitObserved 是测试接缝：每次进入等待前调用，供回归用例确认等待者已
// 取得当前 wake 通道（生产为 nil）。
var waitObserved func()

// WaitIfPaused 阻塞到解除暂停（或 ctx 结束），返回本次挂起时长；
// 未暂停时立即返回 0。挂起时长用于从超时判定中剔除暂停时间。
//
// 唤醒后必须复检暂停状态：唤醒与「再次暂停」之间存在窗口，若不复检，
// 等待者会在新暂停已生效后放行，主循环多抓一项（Rust wait_if_paused 的
// loop + changed() 语义即「醒来复检」）。
func (c *TaskControls) WaitIfPaused(ctx context.Context) time.Duration {
	c.mu.Lock()
	if !c.paused {
		c.mu.Unlock()
		return 0
	}
	c.mu.Unlock()

	start := time.Now()
	for {
		c.mu.Lock()
		if !c.paused {
			c.mu.Unlock()
			return time.Since(start)
		}
		wake := c.wake
		c.mu.Unlock()

		if waitObserved != nil {
			waitObserved()
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return time.Since(start)
		}
	}
}
