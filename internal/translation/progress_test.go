package translation

import (
	"fmt"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// 同一份磁盘快照必须满足当前阶段的所有版本戳；保留旧文件不能复活旧结论。
func TestCompletionRejectsStaleArtifacts(t *testing.T) {
	for _, phase := range []agent.Phase{agent.PhaseTranslate, agent.PhaseReview, agent.PhaseGlobalReview} {
		t.Run(phase.String(), func(t *testing.T) {
			service, handle, _ := jobFixture(t, "gate", nil)
			ctx := handle.Ctx
			artifacts := translate.NewJobArtifacts(NewStoreIo(ctx.store))
			seedForTests(ctx, []seedEntry{{chunkID: "c0001", order: 1, source: "日", translated: "天", verdict: translate.ReviewVerdictPass}})
			if err := artifacts.WriteGlobalReview(&translate.GlobalReview{Passed: true}); err != nil {
				t.Fatal(err)
			}
			stamp(ctx, "global_review", "global", phaseVersions(ctx).GlobalReview)
			result := translate.TranslationResult{
				NovelID: ctx.scope.NovelID, JobID: ctx.scope.JobID, TargetLanguage: ctx.targetLanguage,
				Status: translate.PublishStatusComplete, Pages: map[uint32][]translate.TranslatedLine{1: {{Line: 1, Text: "天"}}},
			}
			if err := artifacts.WriteResult(&result); err != nil {
				t.Fatal(err)
			}
			if service.verifyComplete(ctx) {
				t.Fatal("缺少结果版本戳不应判定完成")
			}
			stamp(ctx, "result", "result", phaseVersions(ctx).GlobalReview)
			if !service.verifyComplete(ctx) {
				t.Fatal("同版本产物齐备应当通过")
			}
			result.Pages[1][0].Text = "旧"
			if err := artifacts.WriteResult(&result); err != nil {
				t.Fatal(err)
			}
			if service.verifyComplete(ctx) {
				t.Error("正式结果与当前已审草稿不一致，不得判完成")
			}
			result.Pages[1][0].Text = "天"
			if err := artifacts.WriteResult(&result); err != nil {
				t.Fatal(err)
			}
			resetPhaseVersions(ctx, phase)
			if service.verifyComplete(ctx) {
				t.Error("重置后的旧产物不得判完成")
			}
		})
	}
}

// 每块单独都能过审，但同一片段在不同块中只能出现一次。
func TestPublishRejectsOverlappingChunks(t *testing.T) {
	ctx := newToolFixture(t)
	artifacts := translate.NewJobArtifacts(NewStoreIo(ctx.store))
	const segment = "p001-l000-s0"
	for i := range 2 {
		id := fmt.Sprintf("c%04d", i+1)
		seedChunk(t, ctx, id, uint32(i+1), translate.SourceSegment{ID: segment, Text: "原", Kind: translate.SegmentKindText})
		if err := artifacts.WriteDraft(&translate.Draft{ChunkID: id, Version: 1, Segments: []translate.TranslatedSegment{{ID: segment, Text: "译"}}}); err != nil {
			t.Fatal(err)
		}
		if err := artifacts.WriteReview(&translate.Review{ChunkID: id, DraftVersion: 1, Verdict: translate.ReviewVerdictPass}); err != nil {
			t.Fatal(err)
		}
		stamp(ctx, "draft", id, 1)
		stamp(ctx, "review", id, 1)
	}
	if err := artifacts.WriteGlobalReview(&translate.GlobalReview{Passed: true}); err != nil {
		t.Fatal(err)
	}
	stamp(ctx, "global_review", "global", 1)
	for _, skipped := range [][]string{nil, {"c0001"}, {"c0002"}} {
		if err := ctx.updateManifest(func(m *agent.Manifest) { m.SkippedChunks = skipped }); err != nil {
			t.Fatal(err)
		}
		outcome, err := computeMerge(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ids := outcome.report.DuplicateIDs; len(ids) != 1 || ids[0] != segment {
			t.Errorf("跳过 %v，重复片段报告为 %v", skipped, ids)
		}
		raw, err := publishImpl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, ok, err := artifacts.ReadResult()
		if err != nil || !ok || result.Status != translate.PublishStatusNeedsAttention || result.Unresolved == 0 || decodeToolResult(t, raw)["published"] != false {
			t.Errorf("跳过 %v，重复片段错误地发布 %s %d %v", skipped, result.Status, result.Unresolved, err)
		}
	}
}

// 实际临时 Job 目录，64 个待译或已审块、256 个冻结术语；建档不计时。
func BenchmarkJobStatus(b *testing.B) {
	scope := testJobScope("progress")
	store, err := agent.CreateJobStore(paths.Paths{DataDir: b.TempDir()}, scope)
	if err != nil {
		b.Fatal(err)
	}
	ctx := newJobContext(jobContextOptions{Scope: scope, Store: store, TargetLanguage: "zh-CN"})
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	plan := ChunkPlan{Version: 1}
	for i := uint32(1); i <= 64; i++ {
		id := fmt.Sprintf("c%04d", i)
		chunk := testChunk(id, i, translate.SegmentID(1, i, 0), "一段原文")
		if err := artifacts.WriteChunk(&chunk); err != nil {
			b.Fatal(err)
		}
		plan.Entries = append(plan.Entries, PlanEntry{ID: id, Order: i})
	}
	if err := writePlan(ctx, plan); err != nil {
		b.Fatal(err)
	}
	constraints := translate.Constraints{Version: 1, Frozen: true}
	for i := range 256 {
		constraints.Terms = append(constraints.Terms, translate.AgentTerm{SourceTerm: fmt.Sprint("用語", i), LockedTranslation: fmt.Sprint("术语", i), TermType: "other"})
	}
	if err := artifacts.WriteConstraints(&constraints); err != nil {
		b.Fatal(err)
	}
	run := func(name string, reviewed uint32) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				state, counts := scanPendingAndCounts(ctx)
				if counts.Terms != 256 || len(state.PendingTranslate) != 64-int(reviewed) || counts.Reviewed != reviewed {
					b.Fatalf("不完整计数 %+v", counts)
				}
			}
		})
	}
	run("pending", 0)
	for _, entry := range plan.Entries {
		id := entry.ID
		seg := translate.TranslatedSegment{ID: translate.SegmentID(1, entry.Order, 0), Text: "一段译文"}
		if err := artifacts.WriteDraft(&translate.Draft{ChunkID: id, Segments: []translate.TranslatedSegment{seg}, Version: 1, Reviewed: true}); err != nil {
			b.Fatal(err)
		}
		if err := artifacts.WriteReview(&translate.Review{ChunkID: id, DraftVersion: 1, Verdict: translate.ReviewVerdictPass}); err != nil {
			b.Fatal(err)
		}
		if err := artifacts.WriteScan(&translate.ScanNote{ChunkID: id, Confidence: translate.ConfidenceHigh}); err != nil {
			b.Fatal(err)
		}
		for _, kind := range []string{"draft", "review", "scan"} {
			stamp(ctx, kind, id, 1)
		}
	}
	run("reviewed", 64)
}
