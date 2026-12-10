package translation

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
)

// TestJournalAppendBuffersInMemoryAndFlushesOnDemand 迁移自 Rust
// `journal_append_buffers_in_memory_and_flushes_on_demand`：落盘间隔内不重写文件，
// 强制 flush 后文件与内存缓冲逐行一致，重复 flush 不产生重复行。
func TestJournalAppendBuffersInMemoryAndFlushesOnDemand(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("journal-buffer")
	store := testFixedStore(t, appPaths, scope)
	ctx := testJobContext(t, appPaths, testSettings(), scope, store)

	ctx.appendSession(map[string]any{"kind": "a", "n": 1})
	ctx.appendSession(map[string]any{"kind": "b", "n": 2})
	if store.Exists(JournalPath) {
		t.Fatal("落盘间隔内不应产生整文件重写")
	}

	ctx.flushJournal(true)
	data, err := store.Read(JournalPath)
	if err != nil {
		t.Fatalf("读取 journal: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("flush 后 journal 应存在")
	}
	flushed := splitJournalLines(string(data))
	if len(flushed) != 2 {
		t.Fatalf("flush 后应有 2 行，实际 %d: %v", len(flushed), flushed)
	}
	if !strings.Contains(flushed[0], `"kind":"a"`) {
		t.Errorf("第一行内容不符：%s", flushed[0])
	}
	if !strings.Contains(flushed[1], `"kind":"b"`) {
		t.Errorf("第二行内容不符：%s", flushed[1])
	}
	buffered := ctx.journalLines()
	if len(buffered) != len(flushed) {
		t.Fatalf("文件与内存行数不一致：%d vs %d", len(flushed), len(buffered))
	}
	for index := range buffered {
		if buffered[index] != flushed[index] {
			t.Fatalf("第 %d 行不一致：%q vs %q", index, buffered[index], flushed[index])
		}
	}

	ctx.flushJournal(true)
	again, err := store.Read(JournalPath)
	if err != nil {
		t.Fatalf("重复读取 journal: %v", err)
	}
	if got := len(splitJournalLines(string(again))); got != 2 {
		t.Fatalf("重复 flush 不应产生重复行，实际 %d 行", got)
	}
}

// TestJournalNonForcedFlushRespectsInterval 保护写放大约束：非强制 flush 在间隔内
// 不得落盘，但必须保留脏标记，使后续强制 flush 仍写出全部行。
func TestJournalNonForcedFlushRespectsInterval(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("journal-interval")
	store := testFixedStore(t, appPaths, scope)
	ctx := testJobContext(t, appPaths, testSettings(), scope, store)

	ctx.appendSession(map[string]any{"kind": "tick"})
	ctx.flushJournal(false)
	if store.Exists(JournalPath) {
		t.Fatal("间隔内非强制 flush 不得落盘")
	}
	if !ctx.journal.isDirty() {
		t.Fatal("未落盘时必须保留脏标记")
	}
	ctx.flushJournal(true)
	if !store.Exists(JournalPath) {
		t.Fatal("强制 flush 必须落盘")
	}
	if ctx.journal.isDirty() {
		t.Fatal("落盘成功后脏标记应清除")
	}
}

// TestJournalTrimsOldestHalfWhenExceedingLimit 迁移自 Rust
// `journal_trims_oldest_half_when_exceeding_limit`：触顶一次裁掉一半旧行，内存与
// flush 后的文件都只保留最新 JournalKeepLines 条。
func TestJournalTrimsOldestHalfWhenExceedingLimit(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("journal-trim")
	store := testFixedStore(t, appPaths, scope)
	ctx := testJobContext(t, appPaths, testSettings(), scope, store)

	total := JournalMaxLines + 8
	for index := range total {
		// 直接写缓冲：避免每条都触发间隔之外的落盘判定，保持断言确定性。
		ctx.journal.append(mustCompact(map[string]any{"kind": "tick", "i": index}))
	}

	lines := ctx.journalLines()
	if len(lines) < JournalKeepLines || len(lines) > JournalMaxLines {
		t.Fatalf("内存行数应在保留窗口与上限之间，实际 %d", len(lines))
	}
	if !strings.Contains(lines[0], `"i":`+strconv.Itoa(JournalKeepLines+1)) {
		t.Fatalf("最旧保留行应是裁剪后的第 %d 条：%s", JournalKeepLines+1, lines[0])
	}
	if !strings.Contains(lines[len(lines)-1], `"i":`+strconv.Itoa(total-1)) {
		t.Fatalf("最新行应保留：%s", lines[len(lines)-1])
	}
	expected := append([]string(nil), lines...)

	ctx.flushJournal(true)
	data, err := store.Read(JournalPath)
	if err != nil {
		t.Fatalf("读取 journal: %v", err)
	}
	flushed := splitJournalLines(string(data))
	if len(flushed) != len(expected) {
		t.Fatalf("flush 后应有 %d 行，实际 %d", len(expected), len(flushed))
	}
	for index := range expected {
		if flushed[index] != expected[index] {
			t.Fatalf("第 %d 行不一致：%q vs %q", index, flushed[index], expected[index])
		}
	}
}

// TestJournalLoadRestoresExistingLines 保护恢复路径：既有 journal 装载后与磁盘
// 逐行一致，空行被忽略。
func TestJournalLoadRestoresExistingLines(t *testing.T) {
	appPaths := testPaths(t)
	scope := testJobScope("journal-load")
	store := testFixedStore(t, appPaths, scope)
	if err := store.WriteAtomic(JournalPath, []byte("{\"a\":1}\n\n{\"b\":2}\n")); err != nil {
		t.Fatalf("预置 journal: %v", err)
	}
	buffer := loadJournalBuffer(store)
	lines := buffer.linesSnapshot()
	if len(lines) != 2 {
		t.Fatalf("应装载 2 行（空行忽略），实际 %d", len(lines))
	}
	if lines[0] != `{"a":1}` || lines[1] != `{"b":2}` {
		t.Fatalf("装载内容不符：%v", lines)
	}
	if buffer.isDirty() {
		t.Fatal("刚装载的缓冲不应是脏的")
	}
}

// splitJournalLines 按换行切分并丢弃空行。
func splitJournalLines(text string) []string {
	parts := strings.Split(text, "\n")
	lines := make([]string, 0, len(parts))
	for _, line := range parts {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// mustCompact 序列化测试载荷（失败即 panic，测试辅助专用）。
func mustCompact(value any) string {
	line, err := marshalCompact(value)
	if err != nil {
		panic(err)
	}
	return line
}

// 编译期断言：journal 路径与常量保持文档化的关系。
var (
	_ = JournalMaxLines - JournalKeepLines
	_ = JournalFlushInterval > time.Duration(0)
	_ agent.CancelToken
)
