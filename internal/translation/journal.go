// `sessions/journal.jsonl` 的内存缓冲。
//
// append 只进内存并标脏，flush 把全部内存行一次性原子写盘（替代「每条追加都
// 整文件读改写 + fsync」的写放大）。journal 是诊断回放辅助：崩溃时最多丢失
// 一个落盘间隔内的记录可接受；终态 transition 强制 flush，不受间隔限制。
//
// 单个互斥锁同时承担追加串行化与写盘互斥：flush 写盘期间并发 append 阻塞
// 等待，不丢行。

package translation

import (
	"strings"
	"sync"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

const (
	// JournalMaxLines 是 journal 单 Job 保留上限（行）。超出后一次裁掉一半旧行
	// 而非逐行，降低触顶后每次 flush 的重写体积。
	JournalMaxLines = 4_000
	// JournalKeepLines 是触顶裁剪后保留的行数（最新的一半）。
	JournalKeepLines = 2_000
	// JournalFlushInterval 是 journal 缓冲的落盘间隔。
	JournalFlushInterval = 5 * time.Second
	// JournalPath 是 `sessions/journal.jsonl` 在 Job 目录内的相对路径。
	JournalPath = "sessions/journal.jsonl"
)

// journalBuffer 是 journal 的内存缓冲。
type journalBuffer struct {
	mu        sync.Mutex
	lines     []string
	dirty     bool
	lastFlush time.Time
}

// newJournalBuffer 返回空缓冲（新建 Job：journal 必然不存在）。
func newJournalBuffer() *journalBuffer {
	return &journalBuffer{lastFlush: time.Now()}
}

// loadJournalBuffer 从磁盘装载既有记录（恢复路径；文件不存在即空缓冲）。
func loadJournalBuffer(store *agent.JobStore) *journalBuffer {
	buffer := newJournalBuffer()
	if store == nil {
		return buffer
	}
	data, err := store.Read(JournalPath)
	if err != nil || len(data) == 0 {
		return buffer
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		buffer.lines = append(buffer.lines, line)
	}
	return buffer
}

// append 追加一行并标脏，返回是否已到落盘间隔（调用方据此触发 flush）。
func (b *journalBuffer) append(line string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, line)
	if len(b.lines) > JournalMaxLines {
		keepFrom := len(b.lines) - JournalKeepLines
		retained := make([]string, JournalKeepLines)
		copy(retained, b.lines[keepFrom:])
		b.lines = retained
	}
	b.dirty = true
	return time.Since(b.lastFlush) >= JournalFlushInterval
}

// flush 把内存缓冲整体落盘。
//
// force=false 时仅在距上次落盘 ≥ JournalFlushInterval 且有新记录时写；
// force=true 无视间隔。写失败保留脏标记，由下一次 flush 重试。
func (b *journalBuffer) flush(store *agent.JobStore, force bool) {
	if b == nil || store == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dirty {
		return
	}
	if !force && time.Since(b.lastFlush) < JournalFlushInterval {
		return
	}
	var builder strings.Builder
	for _, line := range b.lines {
		builder.WriteString(line)
		builder.WriteByte('\n')
	}
	if err := store.WriteAtomic(JournalPath, []byte(builder.String())); err != nil {
		return
	}
	b.dirty = false
	b.lastFlush = time.Now()
}

// linesSnapshot 返回内存行副本（诊断与测试断言用）。
func (b *journalBuffer) linesSnapshot() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	clone := make([]string, len(b.lines))
	copy(clone, b.lines)
	return clone
}

// len 返回内存行数。
func (b *journalBuffer) len() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.lines)
}

// isDirty 报告是否有未落盘记录。
func (b *journalBuffer) isDirty() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dirty
}
