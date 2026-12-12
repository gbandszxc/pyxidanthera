package agent

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/paths"
)

func storeFixture(t *testing.T) paths.Paths {
	t.Helper()
	dir := t.TempDir()
	appPaths := paths.Paths{
		DataDir:   filepath.Join(dir, "data"),
		ConfigDir: filepath.Join(dir, "config"),
		LogsDir:   filepath.Join(dir, "data", "logs"),
	}
	if err := os.MkdirAll(appPaths.DataDir, 0o755); err != nil {
		t.Fatalf("创建数据目录: %v", err)
	}
	return appPaths
}

func storeScope(generation uint64) JobScope {
	return JobScope{NovelID: 42, JobID: "20261024210000-abc123", Generation: generation}
}

// 清单更新回调与实际替换之间可能发生清理，提交前仍要复检世代。
func TestManifestRechecksGenerationBeforeCommit(t *testing.T) {
	for _, start := range []uint64{0, 1, 1 << 32} {
		generation := NewCacheGeneration(start)
		store, err := CreateGuardedJobStore(storeFixture(t), storeScope(start), generation)
		if err != nil {
			t.Fatal(err)
		}
		err = store.UpdateManifest(func(m *Manifest) {
			m.ConstraintVersion = 42
			generation.Bump()
		})
		if mustStoreKind(t, err) != StoreErrorGenerationMismatch {
			t.Fatalf("世代变化仍提交，%v", err)
		}
		if m, err := store.ReadManifest(); err != nil || m.ConstraintVersion != 0 {
			t.Fatal("失效写入覆盖了旧清单")
		}
	}
}

// TestAtomicWriteRoundTrips 迁移自 `atomic_write_round_trips_and_leaves_no_temp_files`。
func TestAtomicWriteRoundTrips(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.WriteAtomic("chunks/c0001.draft.json", []byte(`{"v":1}`)); err != nil {
		t.Fatalf("首次写入: %v", err)
	}
	if err := store.WriteAtomic("chunks/c0001.draft.json", []byte(`{"v":2}`)); err != nil {
		t.Fatalf("覆盖写入: %v", err)
	}
	data, err := store.Read("chunks/c0001.draft.json")
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	if string(data) != `{"v":2}` {
		t.Fatalf("覆盖后内容不符: %q", data)
	}
	if store.Exists("chunks/missing.json") {
		t.Fatal("不存在的产物不应报告存在")
	}
	if !fileExists(filepath.Join(store.Root(), "chunks/c0001.draft.json")) {
		t.Fatal("产物应落在 Job 根下")
	}
	entries, err := os.ReadDir(filepath.Join(store.Root(), "temporary"))
	if err != nil {
		t.Fatalf("读取临时目录: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("提交后不应遗留临时文件，实际 %d", len(entries))
	}
	if _, err := store.ReadManifest(); err != nil {
		t.Fatalf("manifest 应可读: %v", err)
	}
}

func TestAtomicWritePreservesDirectoryOnFailure(t *testing.T) {
	store, err := CreateJobStore(storeFixture(t), storeScope(1))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(store.Root(), "chunks", "occupied")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteAtomic("chunks/occupied", []byte("new")); err == nil {
		t.Error("不允许以文件替换已有目录")
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatal("提交失败必须保留原目标")
	}
}

// TestRejectsEscapePaths 迁移自 `rejects_escape_paths_without_touching_outside`。
func TestRejectsEscapePaths(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	for _, rel := range []string{
		"../escape.json",
		"chunks/../../escape.json",
		"/etc/passwd",
		"C:/Windows/win.ini",
		"C:relative",
		"\\\\server\\share\\x",
		"\\\\?\\C:\\x",
		".deleting",
		".DELETING",
		"chunks/.deleting.",
		"chunks/.. /x",
		"chunks/manifest.json/../../x",
		"",
	} {
		if err := store.WriteAtomic(rel, []byte("x")); err == nil {
			t.Errorf("%q 必须拒绝写入", rel)
		}
		if _, err := store.List(rel); err == nil {
			t.Errorf("%q 必须拒绝枚举", rel)
		}
		if _, err := store.Read(rel); err == nil {
			t.Errorf("%q 必须拒绝读取", rel)
		}
	}
	if fileExists(filepath.Join(appPaths.DataDir, "escape.json")) {
		t.Fatal("越界写入不得落盘")
	}
}

// 不做文件 IO。任意被接受的相对路径规范化后仍在根内，二次规范化不再变化。
func FuzzJobPaths(f *testing.F) {
	for _, p := range []string{"chunks/c0001.src.json", "../x", ".deLETING", "chunks//a", "临时/层/文件", "a\\b/.. /file", "\\\\host\\share", "C:job", "a:b", "a\x00"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, rel string) {
		clean, err := validateRelative(rel)
		if err != nil {
			return
		}
		if clean == "." || !filepath.IsLocal(clean) {
			t.Fatalf("非本地文件 %q", clean)
		}
		if again, err := validateRelative(clean); err != nil || again != clean {
			t.Fatalf("重复规范化 %q → %q → %q", rel, clean, again)
		}
		for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
			if part == "" || strings.TrimRight(part, " .") != part || strings.EqualFold(part, deletingMarker) || strings.ContainsAny(part, ":\x00\\") {
				t.Fatalf("非法组件 %q", part)
			}
		}
	})
}

// TestGenerationChangeBlocksWritesAndOpen 迁移自 `generation_change_blocks_writes_and_open`。
func TestGenerationChangeBlocksWritesAndOpen(t *testing.T) {
	appPaths := storeFixture(t)
	generation := NewCacheGeneration(7)
	scope := storeScope(7)
	store, err := CreateGuardedJobStore(appPaths, scope, generation)
	if err != nil {
		t.Fatalf("创建受保护 Job: %v", err)
	}
	if err := store.WriteAtomic("chunks/a.json", []byte("1")); err != nil {
		t.Fatalf("写入: %v", err)
	}
	generation.Bump()
	if err := store.WriteAtomic("chunks/a.json", []byte("2")); mustStoreKind(t, err) != StoreErrorGenerationMismatch {
		t.Fatalf("世代变化后写入必须被拒绝，实际 %v", err)
	}
	if _, err := OpenGuardedJobStore(appPaths, scope, generation); err == nil {
		t.Fatal("旧世代不得打开")
	}
	stale := storeScope(8)
	if _, err := OpenJobStore(appPaths, stale); err == nil {
		t.Fatal("世代不一致不得打开")
	}
}

// TestRemoveTreeMarksThenDeletes 迁移自
// `remove_tree_marks_then_deletes_and_write_fails_afterwards`。
func TestRemoveTreeMarksThenDeletes(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.WriteAtomic("output/result.json", []byte("{}")); err != nil {
		t.Fatalf("写入产物: %v", err)
	}
	root := store.Root()
	if err := store.RemoveTree(); err != nil {
		t.Fatalf("删除: %v", err)
	}
	if fileExists(root) {
		t.Fatal("删除后 Job 根目录必须消失")
	}
	if err := store.WriteAtomic("output/result.json", []byte("{}")); mustStoreKind(t, err) != StoreErrorJobMissing {
		t.Fatalf("删除后写入必须失败且不重建目录，实际 %v", err)
	}
	if fileExists(root) {
		t.Fatal("拒绝写入不等于重建目录")
	}
}

// TestRepeatedDeleteReportsFailure 迁移自
// `repeated_delete_reports_failure_instead_of_success`。
func TestRepeatedDeleteReportsFailure(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.RemoveTree(); err != nil {
		t.Fatalf("首次删除: %v", err)
	}
	if err := store.RemoveTree(); mustStoreKind(t, err) != StoreErrorJobMissing {
		t.Fatalf("已不存在的 Job 再次删除必须报错，实际 %v", err)
	}
}

// TestDeletingMarkerBlocksOpenAndWrite 迁移自 `deleting_marker_blocks_open_and_write`。
func TestDeletingMarkerBlocksOpenAndWrite(t *testing.T) {
	appPaths := storeFixture(t)
	scope := storeScope(1)
	store, err := CreateJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), deletingMarker), []byte("1"), 0o644); err != nil {
		t.Fatalf("写标记: %v", err)
	}
	if _, err := OpenJobStore(appPaths, scope); mustStoreKind(t, err) != StoreErrorDeleting {
		t.Fatalf("删除标记必须阻止打开，实际 %v", err)
	}
	if err := store.WriteAtomic("chunks/a.json", []byte("1")); mustStoreKind(t, err) != StoreErrorDeleting {
		t.Fatalf("删除标记必须阻止写入，实际 %v", err)
	}
}

// TestDeletedManifestBlocksWrites 迁移自
// `deleted_manifest_blocks_writes_without_recreating`。
func TestDeletedManifestBlocksWrites(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.UpdateManifest(func(m *Manifest) { m.State = JobStateDeleted }); err != nil {
		t.Fatalf("标记删除: %v", err)
	}
	if err := store.WriteAtomic("source/source.json", []byte("{}")); mustStoreKind(t, err) != StoreErrorJobDeleted {
		t.Fatalf("已删除 Job 必须拒绝写入，实际 %v", err)
	}
	if _, err := OpenJobStore(appPaths, storeScope(1)); mustStoreKind(t, err) != StoreErrorJobDeleted {
		t.Fatalf("已删除 Job 必须拒绝打开，实际 %v", err)
	}
	if info, statErr := os.Stat(store.Root()); statErr != nil || !info.IsDir() {
		t.Fatal("拒绝写入不等于删除目录")
	}
}

// TestCorruptManifestFlaggedNotResumable 迁移自 `corrupt_manifest_is_flagged_not_resumable`。
func TestCorruptManifestFlaggedNotResumable(t *testing.T) {
	appPaths := storeFixture(t)
	good, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := os.WriteFile(filepath.Join(good.Root(), manifestFile), []byte("not json"), 0o644); err != nil {
		t.Fatalf("写坏 manifest: %v", err)
	}
	newerScope := JobScope{NovelID: 42, JobID: "20261024210001-def456", Generation: 1}
	if _, err := CreateJobStore(appPaths, newerScope); err != nil {
		t.Fatalf("创建新 Job: %v", err)
	}
	jobs, err := ListJobs(appPaths, 42)
	if err != nil {
		t.Fatalf("列出 Job: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("应有 2 个 Job，实际 %d", len(jobs))
	}
	if jobs[0].JobID != "20261024210001-def456" {
		t.Fatalf("应按目录名倒序，实际 %s", jobs[0].JobID)
	}
	if jobs[0].Corrupt {
		t.Fatal("有效 manifest 不应标记 corrupt")
	}
	if !jobs[1].Corrupt || jobs[1].State != nil {
		t.Fatalf("损坏 manifest 必须标记 corrupt 且无状态，实际 %+v", jobs[1])
	}
}

// TestTouchCheckpointUpdatesManifestAndLatest 迁移自
// `touch_checkpoint_updates_manifest_and_latest`。
func TestTouchCheckpointUpdatesManifestAndLatest(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.TouchCheckpoint(PhaseTranslate); err != nil {
		t.Fatalf("记录检查点: %v", err)
	}
	manifest, err := store.ReadManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.Phase != PhaseTranslate {
		t.Fatalf("manifest 阶段应为 translate，实际 %s", manifest.Phase)
	}
	data, err := store.Read("checkpoints/latest.json")
	if err != nil || data == nil {
		t.Fatalf("检查点应落盘: %v", err)
	}
	var value map[string]jsontext.Value
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("检查点应是 JSON: %v", err)
	}
	var phase string
	if err := json.Unmarshal(value["phase"], &phase); err != nil || phase != "translate" {
		t.Fatalf("检查点阶段应为 translate，实际 %q (%v)", phase, err)
	}
}

// mustStoreKind 返回存储错误类别；非存储错误直接失败（测试辅助）。
func mustStoreKind(t *testing.T, err error) StoreErrorKind {
	t.Helper()
	kind, ok := StoreErrorKindOf(err)
	if !ok {
		t.Fatalf("不是存储错误: %v", err)
	}
	return kind
}

func timeParseRFC3339(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

// TestManifestRoundTripMatchesRustShape 保护 manifest 的字段形状、可空字段与
// BTreeSet/BTreeMap 顺序（用户已有检查点必须能续跑）。
func TestManifestRoundTripMatchesRustShape(t *testing.T) {
	appPaths := storeFixture(t)
	store, err := CreateJobStore(appPaths, storeScope(1))
	if err != nil {
		t.Fatalf("创建 Job: %v", err)
	}
	if err := store.UpdateManifest(func(m *Manifest) {
		m.InputHash = "abc"
		m.TargetLanguage = "zh-CN"
		m.SourceLanguage = "ja"
		m.SkippedChunks = []string{"c0002", "c0001"}
		m.RefusedChunks = map[string]string{"c0003": "content_refused"}
		m.SettingsSnapshot = jsontext.Value(`{"b":2,"a":1}`)
		m.LastError = &SafeError{Code: "e", Message: "m", Step: "s"}
		m.Attempts = AttemptBudget{ModelCalls: 3, Limit: 10}
		m.ConstraintVersion = 2
	}); err != nil {
		t.Fatalf("更新 manifest: %v", err)
	}
	manifest, err := store.ReadManifest()
	if err != nil {
		t.Fatalf("读 manifest: %v", err)
	}
	if manifest.InputHash != "abc" || manifest.TargetLanguage != "zh-CN" || manifest.SourceLanguage != "ja" {
		t.Fatalf("字符串字段未往返: %+v", manifest)
	}
	if len(manifest.SkippedChunks) != 2 || manifest.SkippedChunks[0] != "c0001" || manifest.SkippedChunks[1] != "c0002" {
		t.Fatalf("skipped_chunks 应按 BTreeSet 顺序，实际 %v", manifest.SkippedChunks)
	}
	if manifest.RefusedChunks["c0003"] != "content_refused" {
		t.Fatalf("refused_chunks 未往返: %v", manifest.RefusedChunks)
	}
	if manifest.LastError == nil || manifest.LastError.Code != "e" {
		t.Fatalf("last_error 未往返: %+v", manifest.LastError)
	}
	if manifest.ConstraintVersion != 2 || manifest.Attempts.ModelCalls != 3 {
		t.Fatalf("数字字段未往返: %+v", manifest)
	}
	if timeParseRFC3339(manifest.CreatedAt) == false || timeParseRFC3339(manifest.UpdatedAt) == false {
		t.Fatalf("时间戳必须是 RFC3339: %q / %q", manifest.CreatedAt, manifest.UpdatedAt)
	}
}

// TestOldManifestWithoutDefaultFieldsParses 保护 serde default 字段的兼容性。
func TestOldManifestWithoutDefaultFieldsParses(t *testing.T) {
	scope := storeScope(1)
	manifest := NewManifest(scope)
	encoded, err := marshalIndent(manifest)
	if err != nil {
		t.Fatalf("序列化: %v", err)
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("解析对象: %v", err)
	}
	delete(object, "skipped_chunks")
	delete(object, "refused_chunks")
	encoded, err = marshalIndent(object)
	if err != nil {
		t.Fatalf("重新序列化: %v", err)
	}
	parsed, err := parseManifest(encoded)
	if err != nil {
		t.Fatalf("旧 manifest（缺少 default 字段）必须可解析: %v", err)
	}
	if parsed.SkippedChunks == nil || len(parsed.SkippedChunks) != 0 {
		t.Fatalf("缺省 skipped_chunks 应为空集合，实际 %v", parsed.SkippedChunks)
	}
	if parsed.RefusedChunks == nil || len(parsed.RefusedChunks) != 0 {
		t.Fatalf("缺省 refused_chunks 应为空映射，实际 %v", parsed.RefusedChunks)
	}
}

// TestMissingRequiredManifestFieldIsCorrupt 保护「缺字段按 CorruptManifest 处理」。
func TestMissingRequiredManifestFieldIsCorrupt(t *testing.T) {
	manifest := NewManifest(storeScope(1))
	encoded, err := marshalIndent(manifest)
	if err != nil {
		t.Fatalf("序列化: %v", err)
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("解析对象: %v", err)
	}
	delete(object, "generation")
	delete(object, "resources")
	encoded, err = marshalIndent(object)
	if err != nil {
		t.Fatalf("重新序列化: %v", err)
	}
	if _, err := parseManifest(encoded); mustStoreKind(t, err) != StoreErrorCorruptManifest {
		t.Fatalf("缺必填字段应判损坏，实际 %v", err)
	}
}
