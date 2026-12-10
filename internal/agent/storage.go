package agent

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/paths"
)

// CacheGeneration 是缓存世代：清理成功后递增；迟到回调携带旧世代即被拒绝。
type CacheGeneration struct {
	value atomic.Uint64
}

// NewCacheGeneration 创建指定初值的缓存世代。
func NewCacheGeneration(value uint64) *CacheGeneration {
	generation := &CacheGeneration{}
	generation.value.Store(value)
	return generation
}

// Get 返回当前世代。
func (g *CacheGeneration) Get() uint64 { return g.value.Load() }

// Bump 递增并返回新世代。
func (g *CacheGeneration) Bump() uint64 { return g.value.Add(1) }

// ManifestSchema 是当前 manifest schema 版本。
const ManifestSchema uint32 = 2

// Manifest 是 Job manifest；字段沿用冻结接口，schema 固定为 2。
//
// JSON 字段名、必填性与可空性与 Rust serde 输出逐字段一致：用户已有的
// manifest.json 恢复时可直接解析，重写后语义不变。
type Manifest struct {
	Schema            uint32            `json:"schema"`
	JobID             JobID             `json:"job_id"`
	NovelID           int64             `json:"novel_id"`
	Generation        uint64            `json:"generation"`
	CreatedAt         string            `json:"created_at"`
	UpdatedAt         string            `json:"updated_at"`
	State             JobState          `json:"state"`
	Phase             Phase             `json:"phase"`
	InputHash         string            `json:"input_hash"`
	TargetLanguage    string            `json:"target_language"`
	SourceLanguage    string            `json:"source_language"`
	Resources         ResourceVersions  `json:"resources"`
	SettingsSnapshot  jsontext.Value    `json:"settings_snapshot"`
	Counts            JobCounts         `json:"counts"`
	Usage             TokenUsage        `json:"usage"`
	Attempts          AttemptBudget     `json:"attempts"`
	ConstraintVersion ConstraintVersion `json:"constraint_version"`
	LastError         *SafeError        `json:"last_error"`
	// SkippedChunks 是用户显式跳过的块（如内容政策被拒）：不再派发，发布时
	// 回退原文。跳过是持久决策，跨重启与恢复保留，只有重新发起任务才清空。
	SkippedChunks []string `json:"skipped_chunks"`
	// RefusedChunks 是被模型按内容政策拒绝的块（块 ID → 原因码）：恢复与重启
	// 都不自动重派，直到用户显式跳过或重新发起任务。
	RefusedChunks map[string]string `json:"refused_chunks"`
}

// NewManifest 新建一个 queued 状态的最小 manifest。
func NewManifest(scope JobScope) *Manifest {
	now := nowRFC3339()
	return &Manifest{
		Schema:           ManifestSchema,
		JobID:            scope.JobID,
		NovelID:          scope.NovelID,
		Generation:       scope.Generation,
		CreatedAt:        now,
		UpdatedAt:        now,
		State:            JobStateQueued,
		Phase:            PhasePrepareSource,
		Resources:        CurrentResourceVersions(),
		SettingsSnapshot: jsontext.Value(`{}`),
		SkippedChunks:    []string{},
		RefusedChunks:    map[string]string{},
	}
}

// StoreErrorKind 标识存储错误的类别，调用方可据此区分「不可用」与「越界」。
type StoreErrorKind int

const (
	StoreErrorInvalidPath StoreErrorKind = iota
	StoreErrorJobMissing
	StoreErrorDeleting
	StoreErrorJobDeleted
	StoreErrorGenerationMismatch
	StoreErrorMissingManifest
	StoreErrorCorruptManifest
	StoreErrorRootEscape
	StoreErrorInvalidJobID
	StoreErrorIO
	StoreErrorJSON
)

// StoreError 是存储层错误；文案与 Rust `StoreError` 逐字一致。
type StoreError struct {
	Kind     StoreErrorKind
	Path     string
	Detail   string
	Expected uint64
	Actual   uint64
	Err      error
}

// Error 实现 error 接口。
func (e *StoreError) Error() string {
	switch e.Kind {
	case StoreErrorInvalidPath:
		return fmt.Sprintf("路径必须是 Job 内的相对路径: %s", e.Path)
	case StoreErrorJobMissing:
		return fmt.Sprintf("Job 目录不存在或不可用: %s", e.Path)
	case StoreErrorDeleting:
		return "Job 正在删除（存在 .deleting 标记）"
	case StoreErrorJobDeleted:
		return "Job 已被标记删除，拒绝写入"
	case StoreErrorGenerationMismatch:
		return fmt.Sprintf("缓存世代不一致：期望 %d，当前 %d", e.Expected, e.Actual)
	case StoreErrorMissingManifest:
		return "manifest 缺失"
	case StoreErrorCorruptManifest:
		return fmt.Sprintf("manifest 损坏: %s", e.Detail)
	case StoreErrorRootEscape:
		return fmt.Sprintf("路径逃逸出 Job 根目录: %s", e.Path)
	case StoreErrorInvalidJobID:
		return fmt.Sprintf("Job 标识无效: %s", e.Detail)
	case StoreErrorIO:
		return fmt.Sprintf("IO 失败: %v", e.Err)
	case StoreErrorJSON:
		return fmt.Sprintf("JSON 失败: %v", e.Err)
	default:
		return "存储错误"
	}
}

// Unwrap 暴露底层错误（IO / JSON）。
func (e *StoreError) Unwrap() error { return e.Err }

// Is 允许 errors.Is(err, &StoreError{Kind: ...}) 按类别匹配。
func (e *StoreError) Is(target error) bool {
	other, ok := target.(*StoreError)
	return ok && e.Kind == other.Kind
}

// 常用错误哨兵：调用方用 errors.Is 判定类别。
var (
	ErrStoreDeleting        = &StoreError{Kind: StoreErrorDeleting}
	ErrStoreJobDeleted      = &StoreError{Kind: StoreErrorJobDeleted}
	ErrStoreMissingManifest = &StoreError{Kind: StoreErrorMissingManifest}
)

// StoreErrorKindOf 返回错误的存储类别；非存储错误返回 -1。
func StoreErrorKindOf(err error) (StoreErrorKind, bool) {
	var storeErr *StoreError
	if !asStoreError(err, &storeErr) {
		return 0, false
	}
	return storeErr.Kind, true
}

// asStoreError 是 errors.As 的轻量包装。
func asStoreError(err error, target **StoreError) bool {
	return errors.As(err, target)
}

// JobSummary 是目录列表里的一项；损坏或删除中的目录不作为可恢复任务。
type JobSummary struct {
	JobID         JobID
	Path          string
	State         *JobState
	Corrupt       bool
	PendingDelete bool
}

// jobSubdirs 是 Job 目录的固定子目录（与 Rust JOB_SUBDIRS 一致）。
var jobSubdirs = [...]string{
	"source",
	"preparation",
	"chunks",
	"reviews",
	"output",
	"sessions",
	"checkpoints",
	"temporary",
}

const (
	deletingMarker = ".deleting"
	manifestFile   = "manifest.json"
)

var tempCounter atomic.Uint64

// JobStore 是一个 Job 的存储句柄。
type JobStore struct {
	root          string
	canonicalRoot string
	v2Root        string
	scope         JobScope
	generation    *CacheGeneration
}

// CreateJobStore 创建（或补齐）Job 目录并确保 manifest 存在。不会覆盖已有 manifest。
func CreateJobStore(appPaths paths.Paths, scope JobScope) (*JobStore, error) {
	if err := validateScope(scope); err != nil {
		return nil, err
	}
	v2Root, root := jobPaths(appPaths, scope)
	if err := os.MkdirAll(v2Root, 0o755); err != nil {
		return nil, ioError(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, ioError(err)
	}
	if err := ensureNotReparse(root); err != nil {
		return nil, err
	}
	for _, dir := range jobSubdirs {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return nil, ioError(err)
		}
	}
	canonicalRoot, err := canonicalize(root)
	if err != nil {
		return nil, ioError(err)
	}
	canonicalV2, err := canonicalize(v2Root)
	if err != nil {
		return nil, ioError(err)
	}
	if !pathWithin(canonicalV2, canonicalRoot) {
		return nil, &StoreError{Kind: StoreErrorRootEscape, Path: root}
	}
	store := &JobStore{
		root:          root,
		canonicalRoot: canonicalRoot,
		v2Root:        v2Root,
		scope:         scope,
	}
	if fileExists(filepath.Join(root, deletingMarker)) {
		return nil, ErrStoreDeleting
	}
	if !fileIsFile(filepath.Join(root, manifestFile)) {
		manifest := NewManifest(scope)
		if err := store.writeAtomicInner(manifestFile, manifest, false); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// CreateGuardedJobStore 创建并绑定全局世代；写入前会校验世代未变。
func CreateGuardedJobStore(appPaths paths.Paths, scope JobScope, generation *CacheGeneration) (*JobStore, error) {
	store, err := CreateJobStore(appPaths, scope)
	if err != nil {
		return nil, err
	}
	return store.WithGeneration(generation)
}

// OpenJobStore 打开已有 Job；`.deleting`、deleted、损坏 manifest 与世代不一致都拒绝。
func OpenJobStore(appPaths paths.Paths, scope JobScope) (*JobStore, error) {
	if err := validateScope(scope); err != nil {
		return nil, err
	}
	v2Root, root := jobPaths(appPaths, scope)
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || isReparse(root, info) {
		return nil, &StoreError{Kind: StoreErrorJobMissing, Path: root}
	}
	if fileExists(filepath.Join(root, deletingMarker)) {
		return nil, ErrStoreDeleting
	}
	canonicalRoot, err := canonicalize(root)
	if err != nil {
		return nil, ioError(err)
	}
	canonicalV2, err := canonicalize(v2Root)
	if err != nil {
		return nil, ioError(err)
	}
	if !pathWithin(canonicalV2, canonicalRoot) {
		return nil, &StoreError{Kind: StoreErrorRootEscape, Path: root}
	}
	store := &JobStore{
		root:          root,
		canonicalRoot: canonicalRoot,
		v2Root:        v2Root,
		scope:         scope,
	}
	manifest, err := store.ReadManifest()
	if err != nil {
		return nil, err
	}
	if manifest.Generation != scope.Generation {
		return nil, &StoreError{
			Kind:     StoreErrorGenerationMismatch,
			Expected: scope.Generation,
			Actual:   manifest.Generation,
		}
	}
	if manifest.State == JobStateDeleted {
		return nil, ErrStoreJobDeleted
	}
	return store, nil
}

// OpenGuardedJobStore 打开并绑定全局世代。
func OpenGuardedJobStore(appPaths paths.Paths, scope JobScope, generation *CacheGeneration) (*JobStore, error) {
	store, err := OpenJobStore(appPaths, scope)
	if err != nil {
		return nil, err
	}
	return store.WithGeneration(generation)
}

// WithGeneration 绑定全局世代并立即校验一次（含 manifest 中记录的世代）。
func (s *JobStore) WithGeneration(generation *CacheGeneration) (*JobStore, error) {
	actual := generation.Get()
	if actual != s.scope.Generation {
		return nil, &StoreError{Kind: StoreErrorGenerationMismatch, Expected: s.scope.Generation, Actual: actual}
	}
	// 绑定后再读一次 manifest，确保打开与绑定之间没有被清理。
	manifest, err := s.ReadManifest()
	if err != nil {
		return nil, err
	}
	if manifest.Generation != s.scope.Generation {
		return nil, &StoreError{
			Kind:     StoreErrorGenerationMismatch,
			Expected: s.scope.Generation,
			Actual:   manifest.Generation,
		}
	}
	s.generation = generation
	return s, nil
}

// Root 实现 CheckpointStore：返回 Job 目录。
func (s *JobStore) Root() string { return s.root }

// Scope 返回 Job 身份。
func (s *JobStore) Scope() JobScope { return s.scope }

// Read 实现 CheckpointStore：读取相对路径产物；不存在返回 (nil, nil)。
// 符号链接目标视为不存在。
func (s *JobStore) Read(rel string) ([]byte, error) {
	absolute, err := s.validatedTarget(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return nil, nil
	}
	if isReparse(absolute, info) || !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(absolute)
	if err != nil {
		return nil, ioError(err)
	}
	return data, nil
}

// WriteAtomic 实现 CheckpointStore：原子写入（先写 temporary/，再 rename 到目标）。
func (s *JobStore) WriteAtomic(rel string, data []byte) error {
	return s.writeAtomicInner(rel, data, true)
}

// Exists 实现 CheckpointStore：判断产物是否存在（符号链接视为不存在）。
func (s *JobStore) Exists(rel string) bool {
	absolute, err := s.validatedTarget(rel)
	if err != nil {
		return false
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return false
	}
	return !isReparse(absolute, info) && info.Mode().IsRegular()
}

// TouchCheckpoint 实现 CheckpointStore：manifest 的 phase 与
// `checkpoints/latest.json` 同批更新。
func (s *JobStore) TouchCheckpoint(phase Phase) error {
	if err := s.UpdateManifest(func(manifest *Manifest) { manifest.Phase = phase }); err != nil {
		return err
	}
	checkpoint := struct {
		Phase     Phase  `json:"phase"`
		UpdatedAt string `json:"updated_at"`
	}{Phase: phase, UpdatedAt: nowRFC3339()}
	data, err := marshalIndent(checkpoint)
	if err != nil {
		return &StoreError{Kind: StoreErrorJSON, Err: err}
	}
	return s.WriteAtomic("checkpoints/latest.json", data)
}

// WriteAtomicInner 是内部原子写；checkLive=false 只用于创建 Job 时的首个 manifest。
func (s *JobStore) writeAtomicInner(rel string, value any, checkLive bool) error {
	var data []byte
	switch typed := value.(type) {
	case []byte:
		data = typed
	case *Manifest:
		typed.Normalize()
		encoded, err := marshalIndent(typed)
		if err != nil {
			return &StoreError{Kind: StoreErrorJSON, Err: err}
		}
		data = encoded
	default:
		encoded, err := marshalIndent(value)
		if err != nil {
			return &StoreError{Kind: StoreErrorJSON, Err: err}
		}
		data = encoded
	}
	absolute, err := s.validatedTarget(rel)
	if err != nil {
		return err
	}
	if checkLive {
		if err := s.ensureLive(); err != nil {
			return err
		}
	}
	parent := filepath.Dir(absolute)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return ioError(err)
	}
	canonicalParent, err := canonicalize(parent)
	if err != nil {
		return ioError(err)
	}
	if !pathWithin(s.canonicalRoot, canonicalParent) {
		return &StoreError{Kind: StoreErrorRootEscape, Path: rel}
	}
	if info, err := os.Lstat(absolute); err == nil && isReparse(absolute, info) {
		return &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
	}

	tempDir := filepath.Join(s.root, "temporary")
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return ioError(err)
	}
	canonicalTemp, err := canonicalize(tempDir)
	if err != nil {
		return ioError(err)
	}
	if !pathWithin(s.canonicalRoot, canonicalTemp) {
		return &StoreError{Kind: StoreErrorRootEscape, Path: rel}
	}
	temp := filepath.Join(tempDir, fmt.Sprintf("write-%d-%d.tmp", os.Getpid(), tempCounter.Add(1)))
	file, err := os.Create(temp)
	if err != nil {
		return ioError(err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return ioError(err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return ioError(err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temp)
		return ioError(err)
	}
	if err := os.Rename(temp, absolute); err != nil {
		// Windows 不允许 rename 覆盖已有文件；目标存在时先移除再重命名一次。
		retry := err
		if fileExists(absolute) {
			if removeErr := os.Remove(absolute); removeErr == nil {
				retry = os.Rename(temp, absolute)
			} else {
				retry = removeErr
			}
		}
		if retry != nil {
			_ = os.Remove(temp)
			return ioError(retry)
		}
	}
	return nil
}

// RemoveTree 删除本 Job 根目录。先写 `.deleting`，失败时保留标记并返回错误。
func (s *JobStore) RemoveTree() error {
	info, err := os.Lstat(s.root)
	if err != nil || !info.IsDir() || isReparse(s.root, info) {
		return &StoreError{Kind: StoreErrorJobMissing, Path: s.root}
	}
	// 只允许删除 `<v2>/<novel>/<job>` 这一层。
	expectedParent := filepath.Join(s.v2Root, fmt.Sprint(s.scope.NovelID))
	if filepath.Dir(s.root) != expectedParent || filepath.Base(s.root) != s.scope.JobID {
		return &StoreError{Kind: StoreErrorInvalidPath, Path: s.root}
	}
	if err := os.WriteFile(filepath.Join(s.root, deletingMarker), []byte("1"), 0o644); err != nil {
		return ioError(err)
	}
	if err := os.RemoveAll(s.root); err != nil {
		return ioError(err)
	}
	return nil
}

// ReadManifest 读取并校验 manifest。
func (s *JobStore) ReadManifest() (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(s.root, manifestFile))
	if err != nil {
		return nil, ErrStoreMissingManifest
	}
	manifest, err := parseManifest(data)
	if err != nil {
		return nil, err
	}
	if manifest.JobID != s.scope.JobID || manifest.NovelID != s.scope.NovelID {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "manifest 与 Job 身份不一致"}
	}
	return manifest, nil
}

// UpdateManifest 读-改-写 manifest（原子写）。
func (s *JobStore) UpdateManifest(update func(*Manifest)) error {
	if err := s.ensureLive(); err != nil {
		return err
	}
	manifest, err := s.ReadManifest()
	if err != nil {
		return err
	}
	update(manifest)
	manifest.UpdatedAt = nowRFC3339()
	return s.writeAtomicInner(manifestFile, manifest, true)
}

// ensureLive 是写入前的存活校验：世代、目录、`.deleting`、manifest 状态。
func (s *JobStore) ensureLive() error {
	if s.generation != nil {
		actual := s.generation.Get()
		if actual != s.scope.Generation {
			return &StoreError{Kind: StoreErrorGenerationMismatch, Expected: s.scope.Generation, Actual: actual}
		}
	}
	info, err := os.Lstat(s.root)
	if err != nil || !info.IsDir() || isReparse(s.root, info) {
		return &StoreError{Kind: StoreErrorJobMissing, Path: s.root}
	}
	if fileExists(filepath.Join(s.root, deletingMarker)) {
		return ErrStoreDeleting
	}
	manifest, err := s.ReadManifest()
	if err != nil {
		return err
	}
	if manifest.Generation != s.scope.Generation {
		return &StoreError{Kind: StoreErrorGenerationMismatch, Expected: s.scope.Generation, Actual: manifest.Generation}
	}
	if manifest.State == JobStateDeleted {
		return ErrStoreJobDeleted
	}
	return nil
}

// validatedTarget 是相对路径校验 + 现有祖先的符号链接检查。
func (s *JobStore) validatedTarget(rel string) (string, error) {
	clean, err := validateRelative(rel)
	if err != nil {
		return "", err
	}
	target := filepath.Join(s.root, clean)
	if info, err := os.Lstat(s.root); err == nil && isReparse(s.root, info) {
		return "", &StoreError{Kind: StoreErrorRootEscape, Path: rel}
	}
	cursor := s.root
	for _, part := range strings.Split(clean, string(os.PathSeparator)) {
		if part == "" {
			continue
		}
		cursor = filepath.Join(cursor, part)
		if info, err := os.Lstat(cursor); err == nil && isReparse(cursor, info) {
			return "", &StoreError{Kind: StoreErrorRootEscape, Path: rel}
		}
	}
	return target, nil
}

// validateScope 校验 Job 身份（novel_id 为正整数，job_id 为受限字符集）。
func validateScope(scope JobScope) error {
	if scope.NovelID <= 0 {
		return &StoreError{Kind: StoreErrorInvalidJobID, Detail: fmt.Sprintf("novel_id 必须为正整数: %d", scope.NovelID)}
	}
	job := strings.TrimSpace(scope.JobID)
	if job == "" || len(job) > 64 || !isJobIDChars(job) {
		return &StoreError{Kind: StoreErrorInvalidJobID, Detail: scope.JobID}
	}
	return nil
}

func isJobIDChars(job string) bool {
	for _, r := range job {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// jobPaths 返回 (v2 根, Job 根)：`<data>/translations/v2/<novel_id>/<job_id>`。
func jobPaths(appPaths paths.Paths, scope JobScope) (string, string) {
	v2Root := filepath.Join(appPaths.DataDir, "translations", "v2")
	root := filepath.Join(v2Root, fmt.Sprint(scope.NovelID), strings.TrimSpace(scope.JobID))
	return v2Root, root
}

// validateRelative 是相对路径白名单：只有普通组件，拒绝盘符、UNC、`\\?\`、
// `..`、`.` 与越界字符。
//
// 校验与平台无关（Linux 构建也拒绝 Windows 形状的路径），保证用户数据跨平台
// 拷贝时行为一致。
func validateRelative(rel string) (string, error) {
	if rel == "" || len(rel) > 512 || strings.ContainsRune(rel, 0) {
		return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
	}
	normalized := strings.ReplaceAll(rel, "\\", "/")
	if len(normalized) >= 2 && normalized[1] == ':' {
		return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
	}
	var parts []string
	for _, part := range strings.Split(normalized, "/") {
		switch part {
		case "":
			continue
		case ".", "..", deletingMarker:
			return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
		}
		if strings.ContainsRune(part, ':') || strings.ContainsRune(part, 0) {
			return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "", &StoreError{Kind: StoreErrorInvalidPath, Path: rel}
	}
	return strings.Join(parts, string(os.PathSeparator)), nil
}

// ensureNotReparse 拒绝重解析点（符号链接 / Windows junction）。
func ensureNotReparse(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return ioError(err)
	}
	if isReparse(path, info) {
		return &StoreError{Kind: StoreErrorRootEscape, Path: path}
	}
	return nil
}

// nowRFC3339 返回与 Rust chrono `Utc::now().to_rfc3339()` 同形的 UTC 时间。
func nowRFC3339() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.999999999-07:00")
}

// marshalIndent 以 2 空格缩进、确定性键序序列化 JSON（近似 serde_json::to_vec_pretty）。
func marshalIndent(value any) ([]byte, error) {
	return json.Marshal(value, jsontext.WithIndent("  "), json.Deterministic(true))
}

// ioError 包装 IO 错误。
func ioError(err error) error {
	if err == nil {
		return nil
	}
	return &StoreError{Kind: StoreErrorIO, Err: err}
}

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && !isReparse(path, info)
}

func fileIsFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && !isReparse(path, info) && info.Mode().IsRegular()
}

// canonicalize 解析符号链接并返回规范化绝对路径。
func canonicalize(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

// pathWithin 判断 child 是否位于 parent 之下（含相等，语义同 Rust `starts_with`）。
func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// ListJobs 列出某本小说的全部 Job，按目录名倒序；损坏 / 删除中的目录只作标记。
func ListJobs(appPaths paths.Paths, novelID int64) ([]JobSummary, error) {
	dir := filepath.Join(appPaths.DataDir, "translations", "v2", fmt.Sprint(novelID))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []JobSummary{}, nil
	}
	jobs := make([]JobSummary, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if !info.IsDir() || isReparse(filepath.Join(dir, entry.Name()), info) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		jobID := entry.Name()
		if fileExists(filepath.Join(path, deletingMarker)) {
			jobs = append(jobs, JobSummary{
				JobID: jobID, Path: path, Corrupt: true, PendingDelete: true,
			})
			continue
		}
		data, err := os.ReadFile(filepath.Join(path, manifestFile))
		var manifest *Manifest
		if err == nil {
			manifest, _ = parseManifest(data)
		}
		if manifest != nil && manifest.JobID == jobID && manifest.NovelID == novelID {
			state := manifest.State
			jobs = append(jobs, JobSummary{JobID: jobID, Path: path, State: &state})
		} else {
			jobs = append(jobs, JobSummary{JobID: jobID, Path: path, Corrupt: true})
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].JobID > jobs[j].JobID })
	return jobs, nil
}

// parseManifest 严格解析 manifest：模拟 Rust serde 的必填字段与枚举校验。
//
// serde 缺失必填字段会报错（对应 CorruptManifest）；Go 默认把缺失字段置零，
// 因此先按对象键校验必填集合，再解码并校验枚举字符串。
func parseManifest(data []byte) (*Manifest, error) {
	var object map[string]jsontext.Value
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: err.Error()}
	}
	required := []string{
		"schema", "job_id", "novel_id", "generation", "created_at", "updated_at",
		"state", "phase", "input_hash", "target_language", "source_language",
		"resources", "settings_snapshot", "counts", "usage", "attempts",
		"constraint_version", "last_error",
	}
	for _, key := range required {
		if _, ok := object[key]; !ok {
			return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "缺少字段 " + key}
		}
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: err.Error()}
	}
	if !validJobState(manifest.State) {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "state 无效: " + string(manifest.State)}
	}
	if !validPhase(manifest.Phase) {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "phase 无效: " + string(manifest.Phase)}
	}
	// ResourceVersions 的三个字段在 Rust 侧都是必填（无 default）。
	var resources map[string]jsontext.Value
	if err := json.Unmarshal(object["resources"], &resources); err != nil {
		return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "resources 无效"}
	}
	for _, key := range []string{"prompts", "agents", "skill"} {
		if _, ok := resources[key]; !ok {
			return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "resources 缺少字段 " + key}
		}
	}
	if manifest.LastError != nil {
		var lastError map[string]jsontext.Value
		raw := object["last_error"]
		if err := json.Unmarshal(raw, &lastError); err != nil {
			return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "last_error 无效"}
		}
		for _, key := range []string{"code", "message", "step"} {
			if _, ok := lastError[key]; !ok {
				return nil, &StoreError{Kind: StoreErrorCorruptManifest, Detail: "last_error 缺少字段 " + key}
			}
		}
	}
	manifest.Normalize()
	return &manifest, nil
}

// Normalize 维护与 Rust BTreeSet / BTreeMap 相同的确定性顺序。
func (m *Manifest) Normalize() {
	if len(m.SkippedChunks) > 1 {
		sort.Strings(m.SkippedChunks)
	}
	unique := m.SkippedChunks[:0]
	for i, chunk := range m.SkippedChunks {
		if i > 0 && chunk == m.SkippedChunks[i-1] {
			continue
		}
		unique = append(unique, chunk)
	}
	m.SkippedChunks = unique
	if m.RefusedChunks == nil {
		m.RefusedChunks = map[string]string{}
	}
	if m.SkippedChunks == nil {
		m.SkippedChunks = []string{}
	}
}

func validJobState(state JobState) bool {
	switch state {
	case JobStateQueued, JobStateRunning, JobStateAwaitingConfirmation, JobStatePausing,
		JobStatePaused, JobStateNeedsAttention, JobStateCancelling, JobStateCancelled,
		JobStateInterrupted, JobStateCompleted, JobStateDeleted:
		return true
	default:
		return false
	}
}

func validPhase(phase Phase) bool {
	switch phase {
	case PhasePrepareSource, PhasePrepareConstraints, PhaseTranslate, PhaseReview,
		PhaseRepair, PhaseGlobalReview, PhasePublish:
		return true
	default:
		return false
	}
}

// 编译期接口断言：JobStore 必须始终实现 CheckpointStore。
var _ CheckpointStore = (*JobStore)(nil)
