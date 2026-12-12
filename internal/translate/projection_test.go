package translate

import (
	"slices"
	"testing"
)

// 独立枚举当前草稿、两枚版本戳、审查身份、阻断项和待修标记。
// 任意已审块必定已译，通过与返工互斥，旧戳、旧版或外块的审查均不生效。
func TestReviewStateSpace(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "原", SegmentKindText))
	for bits := range 256 {
		draft := validationDraft("p001-l000-s0", "译")
		valid, draftStamped, reviewStamped := bits&1 == 0, bits&2 == 0, bits&4 == 0
		matches, sameChunk, blocking, fix := bits&8 == 0, bits&16 == 0, bits&32 != 0, bits&64 != 0
		draft.NeedsRepair = bits&128 != 0
		if !valid {
			draft.Segments = nil
		}
		review := passReview(chunk.ID)
		if !matches {
			review.DraftVersion++
		}
		if !sameChunk {
			review.ChunkID = "c0002"
		}
		if blocking {
			review.Issues = []Issue{{Severity: SeverityMajor}}
		}
		if fix {
			review.Verdict = ReviewVerdictNeedsFix
		}
		current := valid && draftStamped && matches && sameChunk && reviewStamped
		want := ChunkGate{
			DraftValid:    valid && draftStamped,
			ReviewCurrent: current,
			ReviewPass:    current && !draft.NeedsRepair && !blocking && !fix,
			NeedsRework:   valid && draftStamped && (draft.NeedsRepair || current && (blocking || fix)),
		}
		if got := GateFrom(&chunk, &draft, draftStamped, &review, reviewStamped, nil, nil); got != want {
			t.Fatalf("状态 %08b，得到 %+v，期望 %+v", bits, got, want)
		}
	}
}

// 两页各有独占块和一个跨页块，验证所有 2³ 种审查组合与块顺序。
func TestReadyPageIntersection(t *testing.T) {
	chunks := []Chunk{
		publishChunk("c0001", 1, "p001-l000-s0", "一"),
		publishChunk("c0002", 2, "p001-l001-s0", "二"),
		publishChunk("c0003", 3, "p002-l001-s0", "四"),
	}
	chunks[1].Segments = append(chunks[1].Segments, validationSegment("p002-l000-s0", "三", SegmentKindText))
	for bits := range 8 {
		var drafts []Draft
		var reviews []Review
		for _, c := range chunks {
			d := Draft{ChunkID: c.ID, Version: 1, Reviewed: true}
			for _, s := range c.Segments {
				d.Segments = append(d.Segments, TranslatedSegment{ID: s.ID, Text: s.Text})
			}
			drafts = append(drafts, d)
			if bits&(1<<(c.Order-1)) != 0 {
				reviews = append(reviews, passReview(c.ID))
			}
		}
		want := ReviewedPages{}
		for i, mask := range []int{3, 6} {
			page := uint32(i + 1)
			if bits&mask == mask {
				want.Ready = append(want.Ready, page)
			} else {
				want.Pending = append(want.Pending, page)
			}
		}
		for range 2 {
			got := ComputeReviewedPages(chunks, drafts, reviews)
			if !slices.Equal(got.Ready, want.Ready) || !slices.Equal(got.Pending, want.Pending) {
				t.Fatalf("%03b %+v 预期 %+v", bits, got, want)
			}
			slices.Reverse(chunks)
		}
	}
}

// 文件名和信封内容必须指向同一块。仅交换两个文件不能让别的块通过。
func TestArtifactChunkIdentity(t *testing.T) {
	io := NewMemoryIO()
	a := NewJobArtifacts(io)
	chunk := validationChunk(validationSegment("p001-l000-s0", "甲", SegmentKindText))
	draft := validationDraft("p001-l000-s0", "乙")
	review := passReview(chunk.ID)
	note := ScanNote{ChunkID: chunk.ID, Confidence: ConfidenceHigh}
	for _, err := range []error{a.WriteChunk(&chunk), a.WriteScan(&note), a.WriteDraft(&draft), a.WriteReview(&review)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	const other = "c0002"
	for _, path := range []func(string) string{ChunkSourcePath, ScanPath, DraftPath, ReviewPath} {
		raw, ok, err := io.Read(path(chunk.ID))
		if err != nil || !ok {
			t.Fatalf("%q 原文件缺失 %v", path(chunk.ID), err)
		}
		if err := io.WriteAtomic(path(other), raw); err != nil {
			t.Fatal(err)
		}
	}
	check := func(kind string, found bool, err error) {
		t.Helper()
		if found || err == nil {
			t.Errorf("%s 读入了别的块", kind)
		}
	}
	_, found, err := a.ReadChunk(other)
	check("chunk", found, err)
	_, found, err = a.ReadScan(other)
	check("scan", found, err)
	_, found, err = a.ReadDraft(other)
	check("draft", found, err)
	_, found, err = a.ReadReview(other)
	check("review", found, err)
}
