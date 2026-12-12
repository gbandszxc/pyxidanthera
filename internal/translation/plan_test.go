package translation

import (
	"encoding/json/v2"
	"sort"
	"sync"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
)

// memBlobStore 是 jobBlobStore 的内存实现：计划与版本戳的行为可以脱离 Job
// 目录测试，且并发安全（缓存双检用例需要）。
type memBlobStore struct {
	mu    sync.Mutex
	files map[string][]byte
}

func newMemBlobStore() *memBlobStore {
	return &memBlobStore{files: map[string][]byte{}}
}

func (s *memBlobStore) Read(path string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.files[path]
	if !ok {
		return nil, nil
	}
	return append([]byte(nil), data...), nil
}

func (s *memBlobStore) WriteAtomic(path string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = append([]byte(nil), data...)
	return nil
}

func (s *memBlobStore) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.files))
	for name := range s.files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestPhaseResetInvalidatesOnlyTargetAndDownstream 迁移自 Rust
// `phase_reset_invalidates_only_target_and_downstream`：重置只能让目标阶段与
// 下游失效，上游产物必须继续可用（否则已完成的工作会被要求重做）。
func TestPhaseResetInvalidatesOnlyTargetAndDownstream(t *testing.T) {
	versions := DefaultPhaseVersions()
	before := versions
	versions.Reset(agent.PhasePrepareConstraints)
	if versions.PrepareSource != before.PrepareSource {
		t.Errorf("上游保留: %d → %d", before.PrepareSource, versions.PrepareSource)
	}
	for name, pair := range map[string][2]uint64{
		"prepare_constraints": {before.PrepareConstraints, versions.PrepareConstraints},
		"translate":           {before.Translate, versions.Translate},
		"review":              {before.Review, versions.Review},
		"global_review":       {before.GlobalReview, versions.GlobalReview},
	} {
		if pair[1] <= pair[0] {
			t.Errorf("%s 应递增: %d → %d", name, pair[0], pair[1])
		}
	}

	versions = DefaultPhaseVersions()
	before = versions
	versions.Reset(agent.PhaseReview)
	if versions.Translate != before.Translate {
		t.Errorf("Pass 2 保留: %d → %d", before.Translate, versions.Translate)
	}
	if versions.Review <= before.Review || versions.GlobalReview <= before.GlobalReview {
		t.Errorf("审查及下游应递增: %+v → %+v", before, versions)
	}

	versions = DefaultPhaseVersions()
	before = versions
	versions.Reset(agent.PhasePrepareSource)
	if versions.PrepareSource <= before.PrepareSource || versions.PrepareConstraints <= before.PrepareConstraints {
		t.Errorf("原文重置应同时递增前两阶段: %+v → %+v", before, versions)
	}
}

// TestPhaseGetMapsRepairAndPublishToTheirGroups 迁移自 Rust
// `phase_get_maps_repair_and_publish_to_their_groups`。
func TestPhaseGetMapsRepairAndPublishToTheirGroups(t *testing.T) {
	versions := PhaseVersions{
		PrepareSource:      3,
		PrepareConstraints: 5,
		Translate:          7,
		Review:             11,
		GlobalReview:       13,
	}
	cases := []struct {
		phase agent.Phase
		want  uint64
	}{
		{agent.PhasePrepareSource, 3},
		{agent.PhasePrepareConstraints, 5},
		{agent.PhaseTranslate, 7},
		{agent.PhaseRepair, 7},
		{agent.PhaseReview, 11},
		{agent.PhaseGlobalReview, 13},
		{agent.PhasePublish, 13},
	}
	for _, testCase := range cases {
		if got := versions.Get(testCase.phase); got != testCase.want {
			t.Errorf("Get(%s) = %d, want %d", testCase.phase, got, testCase.want)
		}
	}
}

// TestPhaseVersionsPersistDefaultsAndReset 覆盖版本文件的落盘语义：
// 缺失时按全 1 落盘，重置只递增目标阶段及下游。
func TestPhaseVersionsPersistDefaultsAndReset(t *testing.T) {
	store := newMemBlobStore()
	versions, err := phaseVersionsAt(store, true)
	if err != nil {
		t.Fatal(err)
	}
	if versions != DefaultPhaseVersions() {
		t.Fatalf("缺失文件应按默认全 1: %+v", versions)
	}
	if data, err := store.Read(phasesPath); err != nil || len(data) == 0 {
		t.Fatal("默认值必须落盘（否则重启会重复写）")
	}
	// 落盘内容必须是 snake_case 字段名，用户已有文件可直接解析。
	raw, _ := store.Read(phasesPath)
	var decoded map[string]uint64
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("版本文件应是 JSON: %v", err)
	}
	if decoded["global_review"] != 1 {
		t.Fatalf("字段名必须是 snake_case: %v", decoded)
	}

	// 再次读取必须拿到磁盘值（而不是重置）。
	updated, err := resetPhaseVersionsAt(store, agent.PhaseTranslate)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Translate != 2 || updated.Review != 2 || updated.GlobalReview != 2 {
		t.Fatalf("重置递增不符: %+v", updated)
	}
	if updated.PrepareSource != 1 || updated.PrepareConstraints != 1 {
		t.Fatalf("上游不得递增: %+v", updated)
	}
	if reread, err := phaseVersionsAt(store, true); err != nil || reread != updated {
		t.Fatalf("重置结果应落盘: %+v vs %+v", reread, updated)
	}
}

// TestPlanPathsAreJobRelativeAndKindSpecific 迁移自 Rust
// `plan_paths_are_job_relative_and_kind_specific`：路径只能是 Job 内相对路径。
func TestPlanPathsAreJobRelativeAndKindSpecific(t *testing.T) {
	cases := map[string]string{
		MetaPath("draft", "c0001"):          "chunks/c0001.draft.meta.json",
		MetaPath("review", "c0001"):         "reviews/c0001.meta.json",
		MetaPath("scan", "c0001"):           "preparation/scan-c0001.meta.json",
		MetaPath("global_review", "global"): "output/global-review.meta.json",
		MetaPath("result", "result"):        "output/result.meta.json",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("MetaPath 不符: got %q want %q", got, want)
		}
	}
	if got := MetaPath("custom", "c0001"); got != "checkpoints/custom-c0001.meta.json" {
		t.Errorf("未知类别应回落 checkpoints: %q", got)
	}
	paths := []string{planPath, phasesPath, resetNotesPath, MetaPath("draft", "c0001")}
	for _, path := range paths {
		if len(path) > 0 && (path[0] == '/' || path[0] == '\\') {
			t.Errorf("不得是绝对路径: %q", path)
		}
		for i := 0; i+1 < len(path); i++ {
			if path[i] == '.' && path[i+1] == '.' {
				t.Errorf("不得含父目录: %q", path)
			}
		}
	}
}

// TestStampTracksPhaseVersion 覆盖版本戳：写入时记版本，版本不匹配即失效，
// 且戳文件保留（不删除产物）。
func TestStampTracksPhaseVersion(t *testing.T) {
	store := newMemBlobStore()
	if stampedAt(store, "draft", "c0001", 1) {
		t.Fatal("没有戳时不得视为有效")
	}
	stampAt(store, "draft", "c0001", 2)
	if !stampedAt(store, "draft", "c0001", 2) {
		t.Fatal("同版本应有效")
	}
	if stampedAt(store, "draft", "c0001", 3) {
		t.Fatal("版本不匹配必须失效")
	}
	raw, readErr := store.Read(MetaPath("draft", "c0001"))
	if readErr != nil || len(raw) == 0 {
		t.Fatal("戳文件必须保留")
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("戳应是 JSON: %v", err)
	}
	if decoded["phase_version"] != float64(2) {
		t.Fatalf("phase_version 字段不符: %v", decoded)
	}
	if at, _ := decoded["at"].(string); at == "" {
		t.Fatal("戳应带写入时刻")
	}
}

// TestPlanRoundTripAndCacheInvalidation 覆盖计划读写与缓存：
// 写路径落盘后缓存同步更新；磁盘被替换（模拟其他进程 / 旧计划）时缓存优先，
// 清空缓存后回填磁盘新值——这正是 `split_chunk` 后计数不再读到旧块集合的前提。
func TestPlanRoundTripAndCacheInvalidation(t *testing.T) {
	store := newMemBlobStore()
	plan := ChunkPlan{
		Version: 1,
		Entries: []PlanEntry{
			{ID: "c0001", Order: 1},
			{ID: "c0002", Order: 2},
		},
	}
	if err := writePlanAt(store, plan); err != nil {
		t.Fatalf("写计划: %v", err)
	}
	loaded, ok := readPlanAt(store)
	if !ok || len(loaded.Entries) != 2 || loaded.Entries[0].ID != "c0001" {
		t.Fatalf("计划往返失败: %+v", loaded)
	}
	if loaded.Entries[0].Parent != nil {
		t.Fatalf("顶层块 parent 必须是 null: %+v", loaded.Entries[0].Parent)
	}

	ctx := newToolFixture(t)
	if _, err := ctx.planIDs(); err == nil {
		t.Fatal("无计划时不能返回块 ID")
	}
	if err := writePlan(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	ids, err := ctx.planIDs()
	if err != nil || len(ids) != 2 || ids[1] != "c0002" {
		t.Fatalf("缓存内容不符: %v", ids)
	}
	ids[0] = "c9999"
	if again, _ := ctx.planIDs(); again[0] != "c0001" {
		t.Fatal("缓存必须返回副本")
	}

	// 派生计划（缩块）落盘后缓存同步：旧块被两个派生块顶替。
	parent := "c0001"
	derived := ChunkPlan{
		Version: 1,
		Entries: []PlanEntry{
			{ID: "c0003", Order: 1, Parent: &parent, Depth: 1},
			{ID: "c0004", Order: 1, Parent: &parent, Depth: 1},
			{ID: "c0002", Order: 2},
		},
	}
	if err := writePlanAt(store, derived); err != nil {
		t.Fatalf("写派生计划: %v", err)
	}
	if err := writePlan(ctx, derived); err != nil {
		t.Fatal(err)
	}
	if got, _ := ctx.planIDs(); len(got) != 3 || got[0] != "c0003" {
		t.Fatalf("派生计划缓存不符: %v", got)
	}
	parentRoundTrip, _ := readPlanAt(store)
	if parentRoundTrip.Entries[0].Parent == nil || *parentRoundTrip.Entries[0].Parent != "c0001" {
		t.Fatalf("parent 往返失败: %+v", parentRoundTrip.Entries[0])
	}
}

// TestReadPlanMissingReturnsFalse 覆盖「尚未 prepare_source」路径：
// 读计划失败必须走统一文案，而不是 panic 或返回空计划。
func TestReadPlanMissingReturnsFalse(t *testing.T) {
	store := newMemBlobStore()
	if _, ok := readPlanAt(store); ok {
		t.Fatal("缺失计划应返回 false")
	}
	// 损坏的计划同样按缺失处理（可重建的调度元数据）。
	if err := store.WriteAtomic(planPath, []byte("{not json")); err != nil {
		t.Fatalf("写损坏计划: %v", err)
	}
	if _, ok := readPlanAt(store); ok {
		t.Fatal("损坏计划应返回 false")
	}
}

// TestContainsKanaRecognizesJapaneseSyllabaries 保护旧任务兼容路径：
// 只有含假名的锁定译名才算「假名豁免」，汉字 / 拉丁文本不得豁免。
func TestContainsKanaRecognizesJapaneseSyllabaries(t *testing.T) {
	cases := map[string]bool{
		"あ":     true,
		"アリス":   true,
		"ｱ":     true,
		"ー":     true,
		"爱丽丝":   false,
		"Alice": false,
		"":      false,
		"漢字かな":  true,
	}
	for text, want := range cases {
		if got := containsKana(text); got != want {
			t.Errorf("containsKana(%q) = %v, want %v", text, got, want)
		}
	}
}
