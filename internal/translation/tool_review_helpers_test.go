// 缩块（split_chunk）与计划缓存一致性的行为测试。
package translation

import (
	"sync"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// splittableChunk 返回四片段块：可被 splitChunk 对半细分。
func splittableChunk(chunkID string, order, page uint32) (string, uint32, []translate.SourceSegment) {
	segments := make([]translate.SourceSegment, 0, 4)
	for index := range 4 {
		segments = append(segments, translate.SourceSegment{
			ID:   formatSegmentID(page, uint32(index)),
			Text: "てすと",
			Kind: translate.SegmentKindText,
		})
	}
	return chunkID, order, segments
}

// formatSegmentID 构造 `pNNN-l000-sN` 片段 ID。
func formatSegmentID(page, seq uint32) string {
	pagePart := []byte{'p'}
	for _, digit := range []byte{byte('0' + (page/100)%10), byte('0' + (page/10)%10), byte('0' + page%10)} {
		pagePart = append(pagePart, digit)
	}
	pagePart = append(pagePart, []byte("-l000-s")...)
	return string(append(pagePart, byte('0'+seq%10)))
}

// TestSplitChunkUpdatesPlanAndCacheInStep 保护「落盘计划与元数据缓存同批更新」：
// 缓存的读路径（计数 / 待办 / 块 ID）必须立即与磁盘一致，不能残留缩块前的旧块集合。
func TestSplitChunkUpdatesPlanAndCacheInStep(t *testing.T) {
	ctx := newToolFixture(t)
	firstID, firstOrder, firstSegments := splittableChunk("c0001", 1, 1)
	secondID, secondOrder, secondSegments := splittableChunk("c0002", 2, 2)
	seedChunk(t, ctx, firstID, firstOrder, firstSegments...)
	seedChunk(t, ctx, secondID, secondOrder, secondSegments...)

	// 预热缓存：此时与磁盘一致。
	before, err := planIDs(ctx)
	if err != nil || len(before) != 2 {
		t.Fatalf("计划预热失败：%v %v", before, err)
	}

	derived, status := splitChunk(ctx, firstID)
	if status != "" {
		t.Fatalf("缩块失败：%s", status)
	}
	if len(derived) != 2 {
		t.Fatalf("应派生两块：%v", derived)
	}
	plan, ok := readPlan(ctx)
	if !ok {
		t.Fatal("计划应存在")
	}
	onDisk := planEntryIDs(plan)
	expected := []string{derived[0], derived[1], secondID}
	if len(onDisk) != len(expected) {
		t.Fatalf("计划条目数量不符：%v", onDisk)
	}
	for index := range expected {
		if onDisk[index] != expected[index] {
			t.Fatalf("派生块应按计划顺序顶替原块：%v", onDisk)
		}
	}
	cached, err := planIDs(ctx)
	if err != nil {
		t.Fatalf("读取缓存计划失败：%v", err)
	}
	for index := range expected {
		if cached[index] != expected[index] {
			t.Fatalf("缓存与磁盘计划不一致：cache=%v disk=%v", cached, onDisk)
		}
	}
	if want := uint32(3); computeCounts(ctx).Chunks != want {
		t.Fatalf("计数块数应为 %d：%d", want, computeCounts(ctx).Chunks)
	}
	state := pendingState(ctx)
	if len(state.ChunkIDs) != 3 {
		t.Fatalf("待办块集合应与计划一致：%v", state.ChunkIDs)
	}
	// 派生块是对半细分：各 2 片段，父块仍保留在磁盘（只被移出计划）。
	for _, id := range derived {
		chunk, found, err := readChunk(ctx, id)
		if err != nil || !found {
			t.Fatalf("派生块 %s 缺失：%v", id, err)
		}
		if len(chunk.Segments) != 2 {
			t.Fatalf("派生块 %s 应各含 2 片段：%d", id, len(chunk.Segments))
		}
	}
	original, found, _ := readChunk(ctx, firstID)
	if !found || len(original.Segments) != 4 {
		t.Fatal("父块产物应保留（只从计划移除）")
	}
	// 深度上限内再次细分派生块。
	if _, status := splitChunk(ctx, derived[0]); status != "" {
		t.Fatalf("派生块仍可继续细分：%s", status)
	}
}

// TestConcurrentSplitKeepsAllDerivedChunks 复现派发闸门放行多块并行、同时命中
// 输入超限的竞争场景：计划条目不丢、派生 ID 不冲突、四份派生产物都在。
func TestConcurrentSplitKeepsAllDerivedChunks(t *testing.T) {
	ctx := newToolFixture(t)
	firstID, firstOrder, firstSegments := splittableChunk("c0001", 1, 1)
	secondID, secondOrder, secondSegments := splittableChunk("c0002", 2, 2)
	seedChunk(t, ctx, firstID, firstOrder, firstSegments...)
	seedChunk(t, ctx, secondID, secondOrder, secondSegments...)

	var (
		waitGroup sync.WaitGroup
		start     sync.WaitGroup
		results   [2][]string
		statuses  [2]string
	)
	waitGroup.Add(2)
	start.Add(2)
	for index, chunkID := range []string{firstID, secondID} {
		go func(slot int, id string) {
			defer waitGroup.Done()
			start.Done()
			start.Wait()
			results[slot], statuses[slot] = splitChunk(ctx, id)
		}(index, chunkID)
	}
	waitGroup.Wait()

	seen := make(map[string]struct{}, 4)
	for slot := range 2 {
		if statuses[slot] != "" {
			t.Fatalf("第 %d 块缩块失败：%s", slot, statuses[slot])
		}
		for _, id := range results[slot] {
			if _, duplicate := seen[id]; duplicate {
				t.Fatalf("派生 ID 冲突（同 ID 会相互覆盖产物）：%v", results)
			}
			seen[id] = struct{}{}
		}
	}
	if len(seen) != 4 {
		t.Fatalf("应生成四个互不相同的派生 ID：%v", results)
	}
	plan, ok := readPlan(ctx)
	if !ok {
		t.Fatal("计划应存在")
	}
	if len(plan.Entries) != 4 {
		t.Fatalf("两块的 split 条目都应在计划中：%d", len(plan.Entries))
	}
	for id := range seen {
		chunk, found, err := readChunk(ctx, id)
		if err != nil || !found {
			t.Fatalf("派生块 %s 缺失：%v", id, err)
		}
		if len(chunk.Segments) != 2 {
			t.Fatalf("派生块 %s 应为对半细分：%d", id, len(chunk.Segments))
		}
	}
}

// TestSplitChunkRespectsDepthAndSegmentLimits 验证不可细分的三种情况返回
// `too_large` 且不改计划：深度上限、单片段块、不在计划中的块。
func TestSplitChunkRespectsDepthAndSegmentLimits(t *testing.T) {
	ctx := newToolFixture(t)
	ctx.settings.TranslationAgentSplitDepth = 0
	chunkID, order, segments := splittableChunk("c0001", 1, 1)
	seedChunk(t, ctx, chunkID, order, segments...)
	if _, status := splitChunk(ctx, chunkID); status != "too_large" {
		t.Fatalf("深度 0 时不得细分：%q", status)
	}

	ctx.settings.TranslationAgentSplitDepth = 5
	singleID, singleOrder, singleSegments := simpleChunk("c0002", 2, "p002-l000-s0", "一文")
	seedChunk(t, ctx, singleID, singleOrder, singleSegments...)
	if _, status := splitChunk(ctx, singleID); status != "too_large" {
		t.Fatalf("单片段块不得细分：%q", status)
	}
	if _, status := splitChunk(ctx, "c9999"); status != "too_large" {
		t.Fatalf("计划外的块不得细分：%q", status)
	}
}

// TestChunkNumberParsing 保护派生 ID 的计算口径：只接受 `c` + 十进制。
func TestChunkNumberParsing(t *testing.T) {
	cases := []struct {
		id     string
		number uint32
		ok     bool
	}{
		{"c0001", 1, true},
		{"c9999", 9999, true},
		{"c12345", 12345, true},
		{"c", 0, false},
		{"x0001", 0, false},
		{"c00a1", 0, false},
	}
	for _, testCase := range cases {
		number, ok := chunkNumber(testCase.id)
		if ok != testCase.ok || (ok && number != testCase.number) {
			t.Fatalf("chunkNumber(%q) = (%d,%v)，期望 (%d,%v)", testCase.id, number, ok, testCase.number, testCase.ok)
		}
	}
	if got := formatChunkNumber(7); got != "c0007" {
		t.Fatalf("formatChunkNumber 结果不符：%q", got)
	}
	if got := formatChunkNumber(12345); got != "c12345" {
		t.Fatalf("超四位数值应原样扩展：%q", got)
	}
}
