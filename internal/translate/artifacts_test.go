package translate

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

func artifactsSampleDoc() SourceDoc {
	return SourceDoc{
		Pages: []SourcePage{{
			Page: 1,
			Text: "[chapter:序]\n正文",
			Lines: []SourceLine{
				{
					Line: 0,
					Text: "[chapter:序]",
					Segments: []SourceSegment{{
						ID:   SegmentID(1, 0, 0),
						Text: "[chapter:序]",
						Kind: SegmentKindChapter,
					}},
				},
				{
					Line: 1,
					Text: "正文",
					Segments: []SourceSegment{{
						ID:   SegmentID(1, 1, 0),
						Text: "正文",
						Kind: SegmentKindText,
					}},
				},
			},
		}},
		InputHash:      "hash",
		TargetLanguage: "zh-CN",
	}
}

func artifactsSampleChunk() *Chunk {
	doc := artifactsSampleDoc()
	return &Chunk{
		ID:       "c0001",
		Order:    1,
		Segments: doc.Pages[0].Lines[1].Segments,
		Chars:    2,
	}
}

func artifactsSampleDraft() *Draft {
	return &Draft{
		ChunkID: "c0001",
		Version: 1,
		Segments: []TranslatedSegment{{
			ID:   "p001-l001-s0",
			Text: "译文",
		}},
		Usage:       TokenUsage{Input: 10, Output: 5, Total: 15},
		Reviewed:    false,
		NeedsRepair: false,
	}
}

func artifactsSampleReview() *Review {
	return &Review{
		ChunkID:      "c0001",
		DraftVersion: 1,
		Verdict:      ReviewVerdictPass,
		Issues:       []Issue{},
		Notes:        "",
	}
}

func artifactsSampleResult() *TranslationResult {
	return &TranslationResult{
		NovelID:        1,
		JobID:          "20260101000000-abcdef",
		TargetLanguage: "zh-CN",
		Pages: map[uint32][]TranslatedLine{
			1: {{Line: 1, Text: "译文"}},
		},
		Status:     PublishStatusPartial,
		Unresolved: 0,
	}
}

func TestSourceRoundtrip(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	doc := artifactsSampleDoc()
	if err := artifacts.WriteSource(&doc); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, found, err := artifacts.ReadSource()
	if err != nil || !found {
		t.Fatalf("read: %v found=%v", err, found)
	}
	if !reflect.DeepEqual(doc, got) {
		t.Fatalf("roundtrip:\n got %+v\nwant %+v", got, doc)
	}
}

func TestEveryArtifactTypeRoundtrips(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)

	scan := ScanNote{
		ChunkID: "c0001",
		Terms: []AgentTerm{{
			SourceTerm:        "勇者",
			LockedTranslation: "勇者",
			TermType:          "character",
			Aliases:           []string{"勇気"},
			Notes:             "",
		}},
		Style:      "简洁",
		Notes:      "备注",
		Confidence: ConfidenceMedium,
	}
	if err := artifacts.WriteScan(&scan); err != nil {
		t.Fatalf("write scan: %v", err)
	}
	if got, found, err := artifacts.ReadScan("c0001"); err != nil || !found || !reflect.DeepEqual(got, scan) {
		t.Fatalf("scan roundtrip: %v %v %+v", err, found, got)
	}

	constraints := Constraints{
		Version: 2,
		Terms: []AgentTerm{{
			SourceTerm:        "勇者",
			LockedTranslation: "勇者",
			TermType:          "character",
			Aliases:           []string{},
			Notes:             "",
		}},
		Style: "简洁",
		Conflicts: []Conflict{{
			SourceTerm:           "勇者",
			ExistingTranslation:  "勇者",
			CandidateTranslation: "英雄",
			ChunkID:              "c0002",
			Notes:                "保留既有译名",
		}},
		Unresolved: []string{},
		Frozen:     true,
	}
	if err := artifacts.WriteConstraints(&constraints); err != nil {
		t.Fatalf("write constraints: %v", err)
	}
	if got, found, err := artifacts.ReadConstraints(); err != nil || !found || !reflect.DeepEqual(got, constraints) {
		t.Fatalf("constraints roundtrip: %v %v %+v", err, found, got)
	}

	if err := artifacts.WriteReview(artifactsSampleReview()); err != nil {
		t.Fatalf("write review: %v", err)
	}
	if got, found, err := artifacts.ReadReview("c0001"); err != nil || !found || !reflect.DeepEqual(got, *artifactsSampleReview()) {
		t.Fatalf("review roundtrip: %v %v %+v", err, found, got)
	}

	report := MergeReport{
		CoverageOK:   true,
		OrderOK:      true,
		DuplicateIDs: []string{},
		MissingIDs:   []string{},
		MarkupIssues: []Issue{},
	}
	if err := artifacts.WriteMergeReport(&report); err != nil {
		t.Fatalf("write report: %v", err)
	}
	if got, found, err := artifacts.ReadMergeReport(); err != nil || !found || !reflect.DeepEqual(got, report) {
		t.Fatalf("merge report roundtrip: %v %v %+v", err, found, got)
	}

	if err := artifacts.WriteResult(artifactsSampleResult()); err != nil {
		t.Fatalf("write result: %v", err)
	}
	if got, found, err := artifacts.ReadResult(); err != nil || !found || !reflect.DeepEqual(got, *artifactsSampleResult()) {
		t.Fatalf("result roundtrip: %v %v %+v", err, found, got)
	}

	global := GlobalReview{Passed: true, SampleChunkIDs: []string{"c0001"}, Notes: "抽样通过"}
	if err := artifacts.WriteGlobalReview(&global); err != nil {
		t.Fatalf("write global review: %v", err)
	}
	if got, found, err := artifacts.ReadGlobalReview(); err != nil || !found || !reflect.DeepEqual(got, global) {
		t.Fatalf("global review roundtrip: %v %v %+v", err, found, got)
	}
}

func TestAllPathsAreFixed(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	doc := artifactsSampleDoc()
	if err := artifacts.WriteSource(&doc); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := artifacts.WriteChunk(artifactsSampleChunk()); err != nil {
		t.Fatalf("write chunk: %v", err)
	}
	if err := artifacts.WriteScan(&ScanNote{ChunkID: "c0001", Style: "简洁", Confidence: ConfidenceHigh}); err != nil {
		t.Fatalf("write scan: %v", err)
	}
	if err := artifacts.WriteConstraints(&Constraints{Version: 1, Style: "简洁", Frozen: true}); err != nil {
		t.Fatalf("write constraints: %v", err)
	}
	if err := artifacts.WriteDraft(artifactsSampleDraft()); err != nil {
		t.Fatalf("write draft: %v", err)
	}
	if err := artifacts.WriteReview(artifactsSampleReview()); err != nil {
		t.Fatalf("write review: %v", err)
	}
	if err := artifacts.WriteMergeReport(&MergeReport{CoverageOK: true, OrderOK: true}); err != nil {
		t.Fatalf("write report: %v", err)
	}
	if err := artifacts.WriteResult(artifactsSampleResult()); err != nil {
		t.Fatalf("write result: %v", err)
	}
	if err := artifacts.WriteGlobalReview(&GlobalReview{Passed: true, SampleChunkIDs: []string{"c0001"}}); err != nil {
		t.Fatalf("write global review: %v", err)
	}

	expected := []string{
		"chunks/c0001.draft.json",
		"chunks/c0001.src.json",
		"output/global-review.json",
		"output/result.json",
		"preparation/constraints.json",
		"preparation/scan-c0001.json",
		"reviews/c0001.json",
		"reviews/merge-report.json",
		"source/source.json",
	}
	if got := io.Paths(); !reflect.DeepEqual(got, expected) {
		t.Fatalf("paths = %v", got)
	}
}

func TestChunkDraftRoundtripAndListing(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	if err := artifacts.WriteChunk(artifactsSampleChunk()); err != nil {
		t.Fatalf("write chunk: %v", err)
	}
	second := artifactsSampleChunk()
	second.ID = "c0002"
	second.Order = 2
	if err := artifacts.WriteChunk(second); err != nil {
		t.Fatalf("write second chunk: %v", err)
	}
	// 非法文件名不得出现在列表里。
	if err := io.WriteAtomic("chunks/notes.txt", []byte("{}")); err != nil {
		t.Fatalf("write junk: %v", err)
	}
	if err := io.WriteAtomic("chunks/c00x1.src.json", []byte("{}")); err != nil {
		t.Fatalf("write junk: %v", err)
	}

	ids, err := artifacts.ListChunks()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"c0001", "c0002"}) {
		t.Fatalf("ids = %v", ids)
	}
	if got, found, err := artifacts.ReadChunk("c0002"); err != nil || !found || !reflect.DeepEqual(got, *second) {
		t.Fatalf("chunk roundtrip: %v %v %+v", err, found, got)
	}

	draft := artifactsSampleDraft()
	if err := artifacts.WriteDraft(draft); err != nil {
		t.Fatalf("write draft: %v", err)
	}
	if got, found, err := artifacts.ReadDraft("c0001"); err != nil || !found || !reflect.DeepEqual(got, *draft) {
		t.Fatalf("draft roundtrip: %v %v %+v", err, found, got)
	}
}

func TestSchemaMismatchIsRecognizable(t *testing.T) {
	io := NewMemoryIO()
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":1,"kind":"source","data":{"pages":[],"input_hash":"x","target_language":"zh-CN"}}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	artifacts := NewJobArtifacts(io)
	_, _, err := artifacts.ReadSource()
	if err == nil || !strings.Contains(err.Error(), errSchema) {
		t.Fatalf("错误应可识别：%v", err)
	}
}

func TestKindMismatchAndMissingFieldsAreRecognizable(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)

	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":2,"kind":"chunk","data":{"id":"c0001"}}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_, _, err := artifacts.ReadSource()
	if err == nil || !strings.Contains(err.Error(), errKind) {
		t.Fatalf("错误应可识别：%v", err)
	}

	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":2,"kind":"source","data":{"pages":[]}}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_, _, err = artifacts.ReadSource()
	if err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("字段缺失应可识别：%v", err)
	}
}

func TestNestedMissingFieldAndUnknownEnumAreInvalid(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)

	// 嵌套的 SourceLine 缺 segments：Rust serde 反序列化失败，归入 artifact_invalid。
	missingNested := `{"schema":2,"kind":"source","data":{` +
		`"pages":[{"page":1,"text":"x","lines":[{"line":0,"text":"x"}]}],` +
		`"input_hash":"h","target_language":"zh-CN"}}`
	if err := io.WriteAtomic(SourcePath, []byte(missingNested)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("嵌套字段缺失应可识别：%v", err)
	}

	// 未知的 SegmentKind 字符串：serde 枚举拒绝，读取方不得当成合法产物。
	unknownEnum := `{"schema":2,"kind":"source","data":{` +
		`"pages":[{"page":1,"text":"x","lines":[{"line":0,"text":"x",` +
		`"segments":[{"id":"p001-l000-s0","text":"x","kind":"strike"}]}]}],` +
		`"input_hash":"h","target_language":"zh-CN"}}`
	if err := io.WriteAtomic(SourcePath, []byte(unknownEnum)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("未知枚举应可识别：%v", err)
	}
}

func TestCorruptDataTypeIsInvalid(t *testing.T) {
	io := NewMemoryIO()
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":2,"kind":"source","data":[]}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	artifacts := NewJobArtifacts(io)
	_, _, err := artifacts.ReadSource()
	if err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("data 类型损坏应可识别：%v", err)
	}
}

func TestDraftVersionCheckReadsOnlyVersionHead(t *testing.T) {
	io := NewMemoryIO()
	// 旧草稿 data 缺少除 version 外的必填字段：完整读取仍报 invalid，
	// 但写前回退检查只依赖 version，允许更高版本覆盖自愈。
	head := `{"schema":2,"kind":"draft","data":{"chunk_id":"c0001","version":1}}`
	if err := io.WriteAtomic(DraftPath("c0001"), []byte(head)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	artifacts := NewJobArtifacts(io)
	if _, _, err := artifacts.ReadDraft("c0001"); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("完整读取应校验全字段：%v", err)
	}

	draft := artifactsSampleDraft()
	draft.Version = 2
	if err := artifacts.WriteDraft(draft); err != nil {
		t.Fatalf("更高版本覆盖: %v", err)
	}
	got, found, err := artifacts.ReadDraft("c0001")
	if err != nil || !found || got.Version != 2 {
		t.Fatalf("version 以外字段损坏的旧草稿可被更高版本覆盖：%v %v %v", got.Version, found, err)
	}

	older := artifactsSampleDraft()
	older.Version = 1
	if err := artifacts.WriteDraft(older); err == nil || !strings.Contains(err.Error(), errVersion) {
		t.Fatalf("版本回退仍应被拒绝：%v", err)
	}
}

func TestSameVersionWriteIsIdempotentAndRegressionIsRejected(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)

	draft := artifactsSampleDraft()
	if err := artifacts.WriteDraft(draft); err != nil {
		t.Fatalf("write: %v", err)
	}
	draft.Segments[0].Text = "第二版"
	if err := artifacts.WriteDraft(draft); err != nil {
		t.Fatalf("同版本覆盖: %v", err)
	}
	got, _, err := artifacts.ReadDraft("c0001")
	if err != nil || got.Segments[0].Text != "第二版" {
		t.Fatalf("read = %+v, %v", got, err)
	}

	older := artifactsSampleDraft()
	older.Version = 0
	if err := artifacts.WriteDraft(older); err == nil || !strings.Contains(err.Error(), errVersion) {
		t.Fatalf("错误应可识别：%v", err)
	}
	got, _, err = artifacts.ReadDraft("c0001")
	if err != nil || got.Version != 1 {
		t.Fatalf("版本回退不得覆盖现有草稿：%d %v", got.Version, err)
	}
}

func TestInvalidChunkIDIsRejectedBeforeIO(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	if _, _, err := artifacts.ReadChunk("../source"); err == nil || !strings.Contains(err.Error(), errInvalidID) {
		t.Fatalf("err = %v", err)
	}
	if len(io.Paths()) != 0 {
		t.Fatalf("非法 ID 不得产生写操作：%v", io.Paths())
	}
}

func TestValidateChunkID(t *testing.T) {
	cases := map[string]bool{
		"c0001":    true,
		"c123456":  true,
		"c000":     false,
		"c1":       false,
		"c0001x":   false,
		"C0001":    false,
		"../c0001": false,
		"":         false,
	}
	for chunkID, want := range cases {
		err := ValidateChunkID(chunkID)
		if (err == nil) != want {
			t.Fatalf("ValidateChunkID(%q) err = %v", chunkID, err)
		}
	}
}

func TestMissingFileReadsNone(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	if _, found, err := artifacts.ReadSource(); err != nil || found {
		t.Fatalf("source: %v %v", found, err)
	}
	if _, found, err := artifacts.ReadConstraints(); err != nil || found {
		t.Fatalf("constraints: %v %v", found, err)
	}
	if _, found, err := artifacts.ReadResult(); err != nil || found {
		t.Fatalf("result: %v %v", found, err)
	}
}

type artifactsFailingIO struct {
	inner *MemoryIO
}

func (f artifactsFailingIO) Read(path string) ([]byte, bool, error) {
	return f.inner.Read(path)
}

func (artifactsFailingIO) WriteAtomic(string, []byte) error {
	return errArtifactShape
}

func (f artifactsFailingIO) Exists(path string) bool {
	return f.inner.Exists(path)
}

func (f artifactsFailingIO) List(dir string) ([]string, error) {
	return f.inner.List(dir)
}

func TestErrorPriorityFollowsRustClassification(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)

	// data 类型损坏时，schema 版本不符仍应优先报告（Rust classify 的顺序）。
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":1,"kind":"source","data":[]}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errSchema) {
		t.Fatalf("schema 应优先：%v", err)
	}

	// kind 不符也应优先于 data 损坏。
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":2,"kind":"chunk","data":[]}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errKind) {
		t.Fatalf("kind 应优先：%v", err)
	}

	// schema / kind 都合法、data 损坏 → artifact_invalid。
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":2,"kind":"source","data":[]}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("data 损坏应归入 invalid：%v", err)
	}

	// schema 不是 JSON 整数（字符串）→ artifact_invalid，而不是 schema 版本错误。
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":"2","kind":"source","data":{}}`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("非法 schema 类型应归入 invalid：%v", err)
	}

	// 信封后有尾随内容：整体 JSON 非法 → artifact_invalid。
	if err := io.WriteAtomic(SourcePath, []byte(`{"schema":1,"kind":"source","data":{}} trailing`)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, _, err := artifacts.ReadSource(); err == nil || !strings.Contains(err.Error(), errInvalid) {
		t.Fatalf("尾随内容应归入 invalid：%v", err)
	}
}

func TestUnknownArtifactMembersAreIgnored(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	// 更新版本可能追加字段；旧读取方（与 serde 默认一致）必须忽略未知成员。
	draftJSON := `{"schema":2,"kind":"draft","data":{"chunk_id":"c0001","version":3,` +
		`"segments":[{"id":"p001-l001-s0","text":"译文"}],` +
		`"usage":{"input":1,"output":1,"total":2},"reviewed":true,"needs_repair":false,` +
		`"future_field":{"nested":[1,2,3]}},"future_envelope":true}`
	if err := io.WriteAtomic(DraftPath("c0001"), []byte(draftJSON)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	draft, found, err := artifacts.ReadDraft("c0001")
	if err != nil || !found {
		t.Fatalf("read: %v %v", found, err)
	}
	if draft.Version != 3 || !draft.Reviewed || len(draft.Segments) != 1 {
		t.Fatalf("draft = %+v", draft)
	}
}

func TestFailedAtomicWriteKeepsOldContent(t *testing.T) {
	io := NewMemoryIO()
	good := NewJobArtifacts(io)
	doc := artifactsSampleDoc()
	if err := good.WriteSource(&doc); err != nil {
		t.Fatalf("write: %v", err)
	}
	before := io.Snapshot()

	bad := NewJobArtifacts(artifactsFailingIO{inner: io})
	changed := artifactsSampleDoc()
	changed.TargetLanguage = "en"
	if err := bad.WriteSource(&changed); err == nil {
		t.Fatalf("失败写入应返回错误")
	}
	if !reflect.DeepEqual(io.Snapshot(), before) {
		t.Fatalf("失败写入不得产生部分文件")
	}
}

func TestMemoryIOListReturnsDirectChildrenOnly(t *testing.T) {
	io := NewMemoryIO()
	if err := io.WriteAtomic("chunks/c0001.src.json", []byte("{}")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := io.WriteAtomic("chunks/nested/c0002.src.json", []byte("{}")); err != nil {
		t.Fatalf("write: %v", err)
	}
	names, err := io.List("chunks")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !reflect.DeepEqual(names, []string{"c0001.src.json"}) {
		t.Fatalf("names = %v", names)
	}
}

// TestDraftEnvelopeWireFormat 锁定落盘 JSON 的逐字段形状。
//
// 检查点与产物是跨重启 / 跨版本数据：字段名、枚举字符串与字段顺序必须与 Rust
// serde 输出一致，用户已有草稿才能被新实现读取与续跑。
func TestDraftEnvelopeWireFormat(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	if err := artifacts.WriteDraft(artifactsSampleDraft()); err != nil {
		t.Fatalf("write: %v", err)
	}
	raw, found, err := io.Read(DraftPath("c0001"))
	if err != nil || !found {
		t.Fatalf("read: %v %v", found, err)
	}
	const expected = `{"schema":2,"kind":"draft","data":{"chunk_id":"c0001","version":1,` +
		`"segments":[{"id":"p001-l001-s0","text":"译文"}],` +
		`"usage":{"input":10,"output":5,"total":15},"reviewed":false,"needs_repair":false}}`
	if string(raw) != expected {
		t.Fatalf("wire = %s", raw)
	}
}

func TestSourceEnvelopeWireFormat(t *testing.T) {
	io := NewMemoryIO()
	artifacts := NewJobArtifacts(io)
	doc := artifactsSampleDoc()
	if err := artifacts.WriteSource(&doc); err != nil {
		t.Fatalf("write: %v", err)
	}
	raw, _, err := io.Read(SourcePath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	const expected = `{"schema":2,"kind":"source","data":{"pages":[{"page":1,` +
		`"text":"[chapter:序]\n正文","lines":[{"line":0,"text":"[chapter:序]",` +
		`"segments":[{"id":"p001-l000-s0","text":"[chapter:序]","kind":"chapter"}]},` +
		`{"line":1,"text":"正文","segments":[{"id":"p001-l001-s0","text":"正文","kind":"text"}]}]}],` +
		`"input_hash":"hash","target_language":"zh-CN"}}`
	if string(raw) != expected {
		t.Fatalf("wire = %s", raw)
	}
}

func TestTokenUsageAddRecomputesTotal(t *testing.T) {
	usage := TokenUsage{Input: 10, Output: 5, Total: 15}
	usage.Add(TokenUsage{Input: 1, Output: 2, Total: 3})
	if usage != (TokenUsage{Input: 11, Output: 7, Total: 18}) {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestTokenUsageFromLLM(t *testing.T) {
	usage := TokenUsageFromLLM(llm.Usage{Input: 100, Output: 20, Total: 120})
	if usage != (TokenUsage{Input: 100, Output: 20, Total: 120}) {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestIsBlocking(t *testing.T) {
	cases := []struct {
		severity Severity
		want     bool
	}{
		{SeverityCritical, true},
		{SeverityMajor, true},
		{SeverityMinor, false},
	}
	for _, testCase := range cases {
		if got := IsBlocking(Issue{Severity: testCase.severity}); got != testCase.want {
			t.Fatalf("IsBlocking(%q) = %v", testCase.severity, got)
		}
	}
}
