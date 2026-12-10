// 服务构造与 Job 生命周期（启动 / 查询 / 恢复 / 删除 / 缓存失效）。
//
// 行为规格来自 Rust `TranslationService::{new, with_sink, start, snapshot, jobs,
// result, export_translation, preview, constraints, issues, handle_snapshot,
// find_manifest, recover_interrupted, invalidate_cache, delete}`：错误文案、默认
// 值、目录布局与「先校验再建目录」的次序都不得改变，用户已有的 Job 数据要能被
// 原样读取。
package translation

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// New 是生产构造：凭据走系统凭据库，事件出口为无宿主实现。
//
// 宿主（`internal/api`）用 WithSink 注入真实事件目标；两者共享同一索引与世代，
// 因此从同一设置快照构造的多个服务实例看到同一批 Job。
func New(appPaths paths.Paths, settings SettingsProvider, generation *agent.CacheGeneration) *TranslationService {
	return buildService(appPaths, settings, generation, NoopSink{}, NewKeyringCredentials())
}

// WithSink 是宿主构造：注入事件出口（只发给该目标，禁止 Broadcast）。
func WithSink(appPaths paths.Paths, settings SettingsProvider, generation *agent.CacheGeneration, sink agent.EventSink) *TranslationService {
	return buildService(appPaths, settings, generation, sink, NewKeyringCredentials())
}

// ForTests 是离线测试构造：固定凭据、可注入记录出口、显式世代。
//
// 只用于测试与离线验证：不读写系统凭据库，不启动宿主通知。
func ForTests(appPaths paths.Paths, settings *config.Settings, sink agent.EventSink, apiKey *string, generation *agent.CacheGeneration) *TranslationService {
	var credentials CredentialProvider
	if apiKey != nil {
		credentials = NewFixedCredentials(*apiKey)
	} else {
		credentials = NewKeyringCredentials()
	}
	frozen := *config.Default()
	if settings != nil {
		frozen = *settings
	}
	provider := &fixedSettingsProvider{settings: frozen}
	if generation == nil {
		generation = agent.NewCacheGeneration(0)
	}
	if sink == nil {
		sink = NoopSink{}
	}
	return buildService(appPaths, provider, generation, sink, credentials)
}

// fixedSettingsProvider 是测试用设置来源：快照恒定，不随保存变化。
type fixedSettingsProvider struct {
	settings config.Settings
}

// Snapshot 实现 SettingsProvider。
func (p *fixedSettingsProvider) Snapshot() *config.Settings {
	snapshot := p.settings
	return &snapshot
}

// buildService 组装服务内部状态；调度器参数取自设置快照。
func buildService(
	appPaths paths.Paths,
	settings SettingsProvider,
	generation *agent.CacheGeneration,
	sink agent.EventSink,
	credentials CredentialProvider,
) *TranslationService {
	if generation == nil {
		generation = agent.NewCacheGeneration(0)
	}
	return &TranslationService{inner: newServiceInner(appPaths, settings, generation, sink, credentials)}
}

// blankService 是零值服务的可用形态：所有方法返回「尚未装配」而不是 panic。
func blankService() *TranslationService {
	return &TranslationService{inner: newServiceInner(paths.Paths{}, nil, agent.NewCacheGeneration(0), NoopSink{}, CredentialProvider{})}
}

// errServiceUnassembled 是未装配占位；`internal/api` 的桩阶段也返回同义文案。
var errServiceUnassembled = errors.New("Pyxidanthera：翻译服务尚未装配")

// SetDiagnostic 打开 / 关闭会话级详细诊断，返回生效后的状态。
//
// 只影响日志级别，不改变任何业务行为，也不写入设置文件（重启复位）。
func (s *TranslationService) SetDiagnostic(enabled bool) bool {
	if s == nil || s.inner == nil {
		return false
	}
	s.inner.Diagnostic.Store(enabled)
	level := "info"
	if enabled {
		level = "debug"
	}
	agentLogInfo("翻译诊断开关：" + level)
	return enabled
}

// Diagnostic 返回当前诊断开关状态。
func (s *TranslationService) Diagnostic() bool {
	if s == nil || s.inner == nil {
		return false
	}
	return s.inner.Diagnostic.Load()
}

// Generation 返回缓存世代句柄（诊断与恢复校验用）。
func (s *TranslationService) Generation() *agent.CacheGeneration { return s.generationRef() }

// Paths 返回应用目录。
func (s *TranslationService) Paths() paths.Paths { return s.pathsRef() }

// Scheduler 返回模型请求调度器。
func (s *TranslationService) Scheduler() *agent.Scheduler { return s.schedulerRef() }

// ActiveJobs 返回仍在运行（含收尾中）的任务数；维护清理据此拒绝。
func (s *TranslationService) ActiveJobs() int {
	handles := s.handles()
	count := 0
	for _, handle := range handles {
		if handle == nil {
			continue
		}
		runtime := handle.RuntimeSnapshot()
		if handle.Running.Load() ||
			runtime.State == agent.JobStateRunning ||
			runtime.State == agent.JobStateQueued ||
			runtime.State == agent.JobStatePausing ||
			runtime.State == agent.JobStateCancelling {
			count++
		}
	}
	return count
}

// HasInflight 报告任务是否仍在写入（供清理门判定）。
func (s *TranslationService) HasInflight(jobID string) bool {
	handle, ok := s.handle(jobID)
	return ok && handle != nil && handle.Running.Load()
}

// Start 启动（或加入）一个整篇翻译 Job。
//
// 1. 启动前校验：设置、URL、模型、Key；任何失败都不创建 Job。
// 2. 同一小说、同一原文版本、同一目标语言：加入既有 Job（失败 / 暂停 / 中断
// 时按用户意图自动恢复）。
// 3. 新 Job：先估算块数与预算，再创建目录。
func (s *TranslationService) Start(ctx context.Context, novel contract.NovelInput, force bool) (TranslationJobSnapshot, error) {
	if s == nil || s.inner == nil {
		return TranslationJobSnapshot{}, errServiceUnassembled
	}
	settings := s.settingsSnapshot()
	if err := validateTranslationSettings(&settings); err != nil {
		return TranslationJobSnapshot{}, err
	}
	if strings.TrimSpace(settings.TranslationAPIURL) == "" ||
		strings.TrimSpace(settings.TranslationModel) == "" {
		return TranslationJobSnapshot{}, errors.New("请先在设置的小说翻译中配置 API URL、API Key 和模型 ID")
	}
	key, found, err := s.credentialsRef().Read()
	if err != nil {
		return TranslationJobSnapshot{}, err
	}
	if !found || strings.TrimSpace(key) == "" {
		return TranslationJobSnapshot{}, errors.New("请先配置翻译 API Key")
	}
	if len(key) > 8_192 || hasControlRune(key) {
		return TranslationJobSnapshot{}, errors.New("翻译 API Key 格式无效")
	}
	if novel.NovelID <= 0 || len(novel.Content) > 8_000_000 {
		return TranslationJobSnapshot{}, errors.New("小说翻译输入无效或过大")
	}
	targetCode, targetName, err := resolveTargetLanguage(&settings)
	if err != nil {
		return TranslationJobSnapshot{}, err
	}
	source, sourceLanguage, err := parseNovelSource(novel.Content, targetCode)
	if err != nil {
		return TranslationJobSnapshot{}, err
	}
	if !force && sameTargetLanguage(sourceLanguage, targetCode) {
		// 原文已是目标语言：不创建 Job，返回 completed 的空快照。
		return TranslationJobSnapshot{
			JobID:                 "",
			NovelID:               novel.NovelID,
			State:                 agent.JobStateCompleted.ToContract(),
			Phase:                 agent.PhasePublish.ToContract(),
			Counts:                contract.JobCounts{Pages: source.PageCount()},
			Budget:                contract.BudgetSnapshot{},
			Message:               "already_target_language",
			AlreadyTargetLanguage: true,
			TargetLanguage:        targetCode,
		}, nil
	}
	// 2. 加入既有 Job（同原文版本 + 同目标语言）。
	if !force {
		if existing, ok, findErr := s.findReusableJob(novel.NovelID, source.InputHash, targetCode); findErr != nil {
			return TranslationJobSnapshot{}, findErr
		} else if ok {
			snapshot, snapErr := s.Snapshot(ctx, existing)
			if snapErr != nil {
				return TranslationJobSnapshot{}, snapErr
			}
			state := agent.JobState(snapshot.State)
			if state == agent.JobStateNeedsAttention || state == agent.JobStatePaused || state == agent.JobStateInterrupted {
				if resumeErr := s.Resume(ctx, existing); resumeErr == nil {
					return s.Snapshot(ctx, existing)
				}
			}
			return snapshot, nil
		}
	}

	// 3. 新 Job：先估算块数与预算，再创建目录。
	chunkConfig := translate.ChunkConfig{
		TargetChars:  int(maxInt64(settings.TranslationAgentChunkTargetChars, 1)),
		MaxChars:     int(maxInt64(settings.TranslationAgentChunkMaxChars, 1)),
		ContextChars: int(maxInt64(settings.TranslationAgentContextChars, 0)),
	}
	jobID := s.newJobID(novel.NovelID)
	generation := uint64(0)
	if generationRef := s.generationRef(); generationRef != nil {
		generation = generationRef.Get()
	}
	scope := agent.JobScope{NovelID: novel.NovelID, JobID: jobID, Generation: generation}
	model := ModelConfig{
		Format:             settings.TranslationAPIFormat,
		BaseURL:            settings.TranslationAPIURL,
		Model:              settings.TranslationModel,
		Extra:              translationExtraObject(settings.TranslationExtra),
		TimeoutSeconds:     translationTimeoutSeconds(settings.TranslationTimeoutSeconds),
		IdleTimeoutSeconds: streamIdleSeconds(settings.TranslationStreamIdleSeconds),
		SessionSeed:        fmt.Sprintf("pixiv-tool-novel-%d", novel.NovelID),
	}
	model.SetAPIKey(key)
	settingsJSON := settingsSnapshotJSON(&settings, targetCode, model)
	resources := agent.CurrentResourceVersions()

	chunks := translate.ChunkSource(&source, chunkConfig)
	callLimit := uint32(0)
	if settings.TranslationCallBudget > 0 {
		callLimit = uint32(settings.TranslationCallBudget)
	} else {
		callLimit = agent.AutoCallBudget(saturatingUint32(len(chunks)))
	}
	counts := agent.JobCounts{Pages: source.PageCount(), Chunks: saturatingUint32(len(chunks))}

	store, err := agent.CreateGuardedJobStore(s.pathsRef(), scope, s.generationRef())
	if err != nil {
		return TranslationJobSnapshot{}, fmt.Errorf("无法创建翻译任务目录：%w", err)
	}
	io := NewStoreIo(store)
	artifacts := translate.NewJobArtifacts(io)
	if err := artifacts.WriteSource(&source); err != nil {
		return TranslationJobSnapshot{}, err
	}
	// 原文正文单独保存：重启或重置 Pass 0 后不再依赖前端重新提交。
	inputBytesText, err := marshalCompact(map[string]any{
		"title":       novel.Title,
		"tags":        novel.Tags,
		"description": novel.Description,
		"content":     novel.Content,
	})
	if err != nil {
		return TranslationJobSnapshot{}, errors.New("无法序列化翻译原文")
	}
	if err := store.WriteAtomic("source/input.json", []byte(inputBytesText)); err != nil {
		return TranslationJobSnapshot{}, fmt.Errorf("无法写入翻译原文：%w", err)
	}
	if err := store.WriteAtomic("settings_snapshot.json", prettyJSONBytes(settingsJSON)); err != nil {
		return TranslationJobSnapshot{}, fmt.Errorf("无法写入设置快照：%w", err)
	}
	if err := store.WriteAtomic("resources.json", prettyJSONValue(resources)); err != nil {
		return TranslationJobSnapshot{}, fmt.Errorf("无法写入资源版本：%w", err)
	}
	if err := store.UpdateManifest(func(manifest *agent.Manifest) {
		manifest.InputHash = source.InputHash
		manifest.TargetLanguage = targetCode
		manifest.SourceLanguage = languageCode(sourceLanguage)
		manifest.SettingsSnapshot = settingsJSON
		manifest.Counts = counts
		manifest.Attempts = agent.AttemptBudget{ModelCalls: 0, Limit: callLimit, ManualExtra: 0, Exits: 0}
		manifest.State = agent.JobStateQueued
		manifest.Phase = agent.PhasePrepareSource
	}); err != nil {
		return TranslationJobSnapshot{}, fmt.Errorf("无法写入任务清单：%w", err)
	}

	budget := agent.NewBudgetTracker(callLimit)
	emitter := agent.NewJobEmitter(s.sinkRef(), scope)
	jobContext := newJobContext(jobContextOptions{
		Scope:              scope,
		Store:              store,
		Paths:              s.pathsRef(),
		Settings:           settings,
		TargetLanguage:     targetCode,
		TargetLanguageName: targetName,
		SourceLanguage:     languageCode(sourceLanguage),
		Budget:             budget,
		BudgetConfig:       agent.BudgetConfig{}.FromSettings(&settings),
		Scheduler:          s.schedulerRef(),
		Model:              model,
		Emitter:            emitter,
		Control:            NewControl(),
		ConfirmBeforeStart: settings.TranslationConfirmBeforeStart,
	})
	handle := &JobHandle{
		Ctx:     jobContext,
		Started: time.Now(),
		Runtime: JobRuntime{
			State:   agent.JobStateQueued,
			Phase:   agent.PhasePrepareSource,
			Counts:  counts,
			Usage:   agent.TokenUsage{},
			Message: "queued",
		},
	}
	s.insertHandle(handle)
	snapshot := s.handleSnapshot(handle)
	s.spawnSupervisor(handle)
	return snapshot, nil
}

// NewJobID 生成新 Job ID：`<yyyymmddHHMMSS>-<6hex>`，同目录不重名。
func (s *TranslationService) newJobID(novelID int64) agent.JobID {
	directory := filepath.Join(s.pathsRef().DataDir, "translations", "v2", strconv.FormatInt(novelID, 10))
	return newJobIDInDirectory(directory, time.Now())
}

// newJobIDInDirectory 在给定目录内生成不冲突的 Job ID（32 次随机尝试后不再检查）。
func newJobIDInDirectory(directory string, now time.Time) agent.JobID {
	stamp := now.UTC().Format("20060102150405")
	for range 32 {
		suffix := randomUint32() & 0x00ff_ffff
		jobID := fmt.Sprintf("%s-%06x", stamp, suffix)
		if _, err := os.Stat(filepath.Join(directory, jobID)); err != nil {
			return jobID
		}
	}
	return fmt.Sprintf("%s-%06x", stamp, randomUint32()&0x00ff_ffff)
}

// findReusableJob 找同一原文版本 + 同目标语言的未终止 Job（最新优先）。
func (s *TranslationService) findReusableJob(novelID int64, inputHash, targetLanguage string) (string, bool, error) {
	summaries, err := agent.ListJobs(s.pathsRef(), novelID)
	if err != nil {
		return "", false, err
	}
	for _, summary := range summaries {
		if summary.Corrupt || summary.PendingDelete {
			continue
		}
		manifest, ok := ReadManifestAt(summary.Path)
		if !ok {
			continue
		}
		if manifest.InputHash == inputHash && manifest.TargetLanguage == targetLanguage &&
			manifest.State != agent.JobStateDeleted && manifest.State != agent.JobStateCancelled {
			return manifest.JobID, true, nil
		}
	}
	return "", false, nil
}

// Snapshot 返回单个任务状态快照；进程内没有句柄时回落磁盘。
func (s *TranslationService) Snapshot(ctx context.Context, jobID string) (TranslationJobSnapshot, error) {
	if handle, ok := s.handle(jobID); ok {
		return s.handleSnapshot(handle), nil
	}
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return TranslationJobSnapshot{}, err
	}
	jobDir := V2JobDir(s.pathsRef().DataDir, manifest.NovelID, jobID)
	snapshot := SnapshotFromManifest(manifest, PlanChunkIDsAt(jobDir))
	if corrupt {
		snapshot.Message = "corrupt"
		code := "corrupt_manifest"
		snapshot.ErrorCode = &code
	}
	return snapshot, nil
}

// Jobs 返回内存索引 + 磁盘扫描合并后的任务列表（重启后仍能看到 interrupted /
// corrupt 任务）。
func (s *TranslationService) Jobs(ctx context.Context) JobList {
	byID := make(map[agent.JobID]TranslationJobSnapshot)
	for jobID, handle := range s.handles() {
		byID[jobID] = s.handleSnapshot(handle)
	}
	v2 := filepath.Join(s.pathsRef().DataDir, "translations", "v2")
	novels, err := os.ReadDir(v2)
	if err == nil {
		for _, novel := range novels {
			if !novel.IsDir() {
				continue
			}
			novelID, _ := strconv.ParseInt(novel.Name(), 10, 64)
			jobs, err := os.ReadDir(filepath.Join(v2, novel.Name()))
			if err != nil {
				continue
			}
			for _, job := range jobs {
				if !job.IsDir() {
					continue
				}
				jobDir := filepath.Join(v2, novel.Name(), job.Name())
				if _, err := os.Stat(filepath.Join(jobDir, ".deleting")); err == nil {
					continue
				}
				jobID := job.Name()
				if _, exists := byID[jobID]; exists {
					continue
				}
				if manifest, ok := ReadManifestAt(jobDir); ok {
					byID[jobID] = SnapshotFromManifest(manifest, PlanChunkIDsAt(jobDir))
					continue
				}
				generation := uint64(0)
				if ref := s.generationRef(); ref != nil {
					generation = ref.Get()
				}
				snapshot := SnapshotFromManifest(
					agent.NewManifest(agent.JobScope{NovelID: novelID, JobID: jobID, Generation: generation}),
					nil,
				)
				snapshot.State = agent.JobStateInterrupted.ToContract()
				code := "corrupt_manifest"
				snapshot.ErrorCode = &code
				snapshot.Message = "corrupt"
				byID[jobID] = snapshot
			}
		}
	}
	list := JobList{Jobs: make([]TranslationJobSnapshot, 0, len(byID))}
	ids := make([]string, 0, len(byID))
	for jobID := range byID {
		ids = append(ids, jobID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	for _, jobID := range ids {
		snapshot := byID[jobID]
		list.Jobs = append(list.Jobs, snapshot)
		if snapshot.Seq > list.Seq {
			list.Seq = snapshot.Seq
		}
	}
	return list
}

// Result 返回阅读器结果：优先最新已完成 v2 Job，其次 v1 只读缓存（标记 partial）。
func (s *TranslationService) Result(ctx context.Context, novelID int64) (*contract.TranslationResult, error) {
	appPaths := s.pathsRef()
	settings := s.settingsSnapshot()
	summaries, err := agent.ListJobs(appPaths, novelID)
	if err == nil {
		for _, summary := range summaries {
			if summary.Corrupt || summary.PendingDelete {
				continue
			}
			manifest, ok := ReadManifestAt(summary.Path)
			if !ok || manifest.State != agent.JobStateCompleted {
				continue
			}
			if result, ok := readJobResult(appPaths, manifest); ok &&
				result.Status == contract.PublishStatusComplete {
				return &result, nil
			}
		}
	}
	target, _, err := resolveTargetLanguage(&settings)
	if err != nil {
		return nil, nil
	}
	book, found, err := translate.ReadLatestBook(appPaths.DataDir, novelID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	result, ok := translate.ToPartialResult(novelID, target, book)
	if !ok {
		return nil, nil
	}
	return &result, nil
}

// ExportTranslation 把最新已完成 v2 译文渲染为 txt / md / epub 写入输出目录
// `novel/`（命名见 `make_translation_filename`，SPEC §4.4）。
//
// 不联网、与抓取任务无关；只接受 `manifest.state = Completed` 且
// `result.status = Complete` 的 Job。返回写入文件的绝对路径（同名覆盖）。
func (s *TranslationService) ExportTranslation(
	ctx context.Context,
	novelID int64,
	formats []string,
	naming *TranslationExportNaming,
) ([]string, error) {
	exts := normalizeExportFormats(formats)
	if len(exts) == 0 {
		return nil, errors.New("未选择有效的导出格式")
	}
	settings := s.settingsSnapshot()
	return exportTranslationBlocking(s.pathsRef(), &settings, novelID, exts, naming)
}

// normalizeExportFormats 归一化导出格式：只认 txt / markdown / epub，大小写不
// 敏感、顺序跟随输入、去重；`markdown` 与 `md` 同义。
func normalizeExportFormats(formats []string) []string {
	exts := make([]string, 0, len(formats))
	seen := make(map[string]struct{}, len(formats))
	for _, format := range formats {
		var ext string
		switch strings.ToLower(strings.TrimSpace(format)) {
		case "txt":
			ext = "txt"
		case "markdown", "md":
			ext = "md"
		case "epub":
			ext = "epub"
		default:
			continue
		}
		if _, exists := seen[ext]; exists {
			continue
		}
		seen[ext] = struct{}{}
		exts = append(exts, ext)
	}
	return exts
}

// Preview 返回浮层预览（原文 / 译文对照）。
func (s *TranslationService) Preview(ctx context.Context, jobID, chunkID string) (ChunkPreview, error) {
	if handle, ok := s.handle(jobID); ok {
		return previewFromStore(handle.Ctx.store, chunkID)
	}
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return ChunkPreview{}, err
	}
	if corrupt {
		return ChunkPreview{}, errors.New("任务清单损坏，无法预览")
	}
	scope := agent.JobScope{NovelID: manifest.NovelID, JobID: manifest.JobID, Generation: manifest.Generation}
	store, err := agent.OpenJobStore(s.pathsRef(), scope)
	if err != nil {
		return ChunkPreview{}, err
	}
	return previewFromStore(store, chunkID)
}

func previewFromStore(store *agent.JobStore, chunkID string) (ChunkPreview, error) {
	preview, err := PreviewFromIO(NewStoreIo(store), chunkID)
	if err != nil || preview.DraftVersion == 0 {
		return preview, err
	}
	versions, ok := readJSONAt[PhaseVersions](store, phasesPath)
	if !ok {
		versions = DefaultPhaseVersions()
	}
	if !stampedAt(store, "draft", chunkID, versions.Translate) {
		preview.Translated = preview.Translated[:0]
		preview.DraftVersion = 0
		preview.NeedsRepair = false
		preview.Reviewed = false
		preview.Review = nil
	} else if !stampedAt(store, "review", chunkID, versions.Review) {
		preview.Reviewed = false
		preview.Review = nil
	}
	return preview, nil
}

// Constraints 返回约束浮层只读查询：读 `preparation/constraints.json` 与 manifest 状态。
//
// 与运行中的 Job 并发安全：只读文件，不写 manifest、不发事件、不阻塞派发。
func (s *TranslationService) Constraints(ctx context.Context, jobID string) (ConstraintsView, error) {
	if handle, ok := s.handle(jobID); ok {
		awaiting := handle.RuntimeSnapshot().State == agent.JobStateAwaitingConfirmation
		view, found, err := ConstraintsViewOf(handle.Ctx.io, awaiting)
		if err != nil {
			return ConstraintsView{}, err
		}
		if !found {
			return ConstraintsView{}, fmt.Errorf("约束尚未生成：%s", jobID)
		}
		return view, nil
	}
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return ConstraintsView{}, err
	}
	if corrupt {
		return ConstraintsView{}, errors.New("任务清单损坏，无法读取约束")
	}
	io, ok := JobStoreFor(s.pathsRef(), manifest)
	if !ok {
		return ConstraintsView{}, fmt.Errorf("任务目录不可用：%s", jobID)
	}
	view, found, err := ConstraintsViewOf(io, manifest.State == agent.JobStateAwaitingConfirmation)
	if err != nil {
		return ConstraintsView{}, err
	}
	if !found {
		return ConstraintsView{}, fmt.Errorf("约束尚未生成：%s", jobID)
	}
	return view, nil
}

// Issues 返回审查问题浮层只读查询：汇总 `reviews/*.json`，按严重度与块顺序
// 稳定排序。只返回问题定位与计数，不含原文、译文。
func (s *TranslationService) Issues(ctx context.Context, jobID string) (IssuesView, error) {
	if handle, ok := s.handle(jobID); ok {
		planIDs := PlanIDsFromStore(handle.Ctx.store)
		return IssuesViewOf(handle.Ctx.io, planIDs)
	}
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return IssuesView{}, err
	}
	if corrupt {
		return IssuesView{}, errors.New("任务清单损坏，无法读取审查问题")
	}
	scope := agent.JobScope{NovelID: manifest.NovelID, JobID: manifest.JobID, Generation: manifest.Generation}
	store, err := agent.OpenJobStore(s.pathsRef(), scope)
	if err != nil {
		return IssuesView{}, fmt.Errorf("任务目录不可用：%w", err)
	}
	return IssuesViewOf(NewStoreIo(store), PlanIDsFromStore(store))
}

// handleSnapshot 组装内存句柄的完整快照（块 ID、预览、预算与约束版本同源）。
func (s *TranslationService) handleSnapshot(handle *JobHandle) TranslationJobSnapshot {
	ctx := handle.Ctx
	chunkIDs := PlanIDsFromStore(ctx.store)
	preview := ctx.emitter.LastPreview()
	current := ctx.emitter.LastCurrent()
	seq := ctx.emitter.Seq()
	runtime := handle.RuntimeSnapshot()
	budget := ctx.budget.Snapshot()
	constraintVersion := runtime.ConstraintVersion
	var skipped []string
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		constraintVersion = manifest.ConstraintVersion
		skipped = manifest.SkippedChunks
	}
	currentWork := current
	if currentWork == nil && runtime.Current != nil {
		currentWork = runtime.Current
	}
	refused := make([]string, 0)
	for chunkID := range ctx.refusedMap() {
		refused = append(refused, chunkID)
	}
	sort.Strings(refused)
	return TranslationJobSnapshot{
		JobID:             ctx.scope.JobID,
		NovelID:           ctx.scope.NovelID,
		State:             runtime.State.ToContract(),
		Phase:             runtime.Phase.ToContract(),
		Counts:            runtime.Counts.ToContract(),
		Current:           currentWorkToContract(currentWork),
		Usage:             runtime.Usage.ToContract(),
		ElapsedMS:         uint64(time.Since(handle.Started).Milliseconds()),
		Preview:           preview.ToContract(),
		Message:           runtime.Message,
		ErrorCode:         runtime.ErrorCode,
		Seq:               seq,
		ConstraintVersion: constraintVersion,
		Budget: contract.BudgetSnapshot{
			Used:        budget.Used,
			Limit:       budget.Limit,
			Remaining:   budget.Remaining,
			ManualExtra: budget.ManualExtra,
		},
		AlreadyTargetLanguage: false,
		TargetLanguage:        ctx.targetLanguage,
		ChunkIDs:              append([]string(nil), chunkIDs...),
		RefusedChunks:         refused,
		SkippedChunks:         append([]string(nil), skipped...),
	}
}

// currentWorkToContract 把内核工作位置转换为跨 IPC 类型；nil 返回 nil。
func currentWorkToContract(work *agent.CurrentWork) *contract.CurrentWork {
	if work == nil {
		return nil
	}
	converted := work.ToContract()
	return &converted
}

// findManifest 定位任务的 manifest：内存句柄优先，其次扫描 v2 目录。
//
// 第二个返回值表示清单损坏（目录存在但 manifest 不可解析），调用方据此给出
// 明确的「损坏」错误而不是「不存在」。
func (s *TranslationService) findManifest(jobID string) (*agent.Manifest, bool, error) {
	if handle, ok := s.handle(jobID); ok {
		manifest, err := handle.Ctx.store.ReadManifest()
		if err != nil {
			return nil, false, err
		}
		return manifest, false, nil
	}
	v2 := filepath.Join(s.pathsRef().DataDir, "translations", "v2")
	novels, err := os.ReadDir(v2)
	if err != nil {
		return nil, false, fmt.Errorf("翻译任务不存在：%s", jobID)
	}
	for _, novel := range novels {
		if !novel.IsDir() {
			continue
		}
		jobDir := filepath.Join(v2, novel.Name(), jobID)
		info, err := os.Stat(jobDir)
		if err != nil || !info.IsDir() {
			continue
		}
		novelID, _ := strconv.ParseInt(novel.Name(), 10, 64)
		if manifest, ok := ReadManifestAt(jobDir); ok {
			return manifest, false, nil
		}
		generation := uint64(0)
		if ref := s.generationRef(); ref != nil {
			generation = ref.Get()
		}
		manifest := agent.NewManifest(agent.JobScope{NovelID: novelID, JobID: jobID, Generation: generation})
		manifest.State = agent.JobStateInterrupted
		return manifest, true, nil
	}
	return nil, false, fmt.Errorf("翻译任务不存在：%s", jobID)
}

// RecoverInterrupted 启动恢复：未结束状态 → interrupted；不自动请求模型。
//
// 顺带收尾上次中断的删除（存在 `.deleting` 的目录）。
func (s *TranslationService) RecoverInterrupted(ctx context.Context) ([]agent.JobID, error) {
	v2 := filepath.Join(s.pathsRef().DataDir, "translations", "v2")
	recovered := make([]agent.JobID, 0)
	novels, err := os.ReadDir(v2)
	if err != nil {
		return recovered, nil
	}
	for _, novel := range novels {
		if !novel.IsDir() {
			continue
		}
		jobs, err := os.ReadDir(filepath.Join(v2, novel.Name()))
		if err != nil {
			continue
		}
		for _, job := range jobs {
			jobDir := filepath.Join(v2, novel.Name(), job.Name())
			info, err := os.Stat(jobDir)
			if err != nil || !info.IsDir() {
				continue
			}
			if _, err := os.Stat(filepath.Join(jobDir, ".deleting")); err == nil {
				_ = os.RemoveAll(jobDir)
				continue
			}
			manifest, ok := ReadManifestAt(jobDir)
			if !ok {
				continue
			}
			switch manifest.State {
			case agent.JobStateQueued, agent.JobStateRunning, agent.JobStatePausing, agent.JobStateCancelling:
				manifest.State = agent.JobStateInterrupted
				manifest.UpdatedAt = rfc3339Now()
				manifest.LastError = &agent.SafeError{
					Code:    "interrupted",
					Message: "应用退出时任务未结束",
					Step:    manifest.Phase.String(),
				}
				if err := writeManifestAt(jobDir, manifest); err == nil {
					recovered = append(recovered, manifest.JobID)
				}
			}
		}
	}
	return recovered, nil
}

// InvalidateCache 缓存清理后调用：递增世代、取消在途任务、清空索引。
//
// 先递增世代：任何迟到回调携带旧世代都会被写入层拒绝，也不会重建 Job 目录。
func (s *TranslationService) InvalidateCache() {
	generation := uint64(0)
	if ref := s.generationRef(); ref != nil {
		generation = ref.Bump()
	}
	agentLogInfo(fmt.Sprintf("翻译缓存清理：世代递增至 %d", generation))
	handles := s.handles()
	for _, handle := range handles {
		if handle == nil || handle.Ctx == nil {
			continue
		}
		handle.Ctx.control.Cancel()
		handle.MutateRuntime(func(runtime *JobRuntime) {
			runtime.State = agent.JobStateInterrupted
			runtime.Message = "cache_cleared"
		})
	}
	if s == nil || s.inner == nil {
		return
	}
	s.inner.JobsMu.Lock()
	s.inner.Jobs = make(map[agent.JobID]*JobHandle)
	s.inner.JobsMu.Unlock()
}

// Delete 删除 Job 根目录及全部后代。
func (s *TranslationService) Delete(ctx context.Context, jobID string) error {
	if handle, ok := s.handle(jobID); ok {
		if handle.Running.Load() {
			return errors.New("任务正在运行，请先取消或暂停")
		}
		handle.Ctx.control.Cancel()
		novelID := handle.Ctx.scope.NovelID
		if err := handle.Ctx.store.RemoveTree(); err != nil {
			return err
		}
		s.removeHandle(jobID)
		s.removeIdleNovelLock(novelID)
		return nil
	}
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return err
	}
	if corrupt {
		return errors.New("任务清单损坏，无法安全删除；请清理翻译缓存")
	}
	scope := agent.JobScope{NovelID: manifest.NovelID, JobID: jobID, Generation: manifest.Generation}
	store, err := agent.OpenJobStore(s.pathsRef(), scope)
	if err != nil {
		return err
	}
	if err := store.RemoveTree(); err != nil {
		return err
	}
	s.removeIdleNovelLock(manifest.NovelID)
	return nil
}

// removeIdleNovelLock 删除任务后回收该小说的小说锁条目（novel_locks 只增不减会
// 随小说数膨胀）。
//
// 判据是「是否仍有持有者」：Go 不能读引用计数，等价条件是「该锁当前被持有
// （token 已取走）」或「该小说仍有 running 的 supervisor（排队中或运行中，它已
// 或将要克隆这份锁）」。任一成立即保留条目；两者都不成立才删除。清理与 novelLock 的 get-or-create 在同
// 一把 NovelLocksMu 内互斥，不存在「删掉后旧锁仍被并发取走、同小说两把锁失去
// 互斥」的窗口——排队 supervisor 在获取前已把 Running 置真，因此总能被 (2) 看到。
func (s *TranslationService) removeIdleNovelLock(novelID int64) {
	if s == nil || s.inner == nil {
		return
	}
	s.inner.NovelLocksMu.Lock()
	defer s.inner.NovelLocksMu.Unlock()
	lock, ok := s.inner.NovelLocks[novelID]
	if !ok {
		return
	}
	if !lock.isIdle() || s.novelHasRunningJobLocked(novelID) {
		return
	}
	delete(s.inner.NovelLocks, novelID)
}

// novelHasRunningJobLocked 报告该小说是否仍有 running 的 supervisor。
//
// 调用方必须已持有 NovelLocksMu（与 novelLock 的创建互斥）；JobsMu 在其内层取，
// 与 insertHandle / evictTerminalJob 的取锁顺序一致，不会形成锁环。
func (s *TranslationService) novelHasRunningJobLocked(novelID int64) bool {
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	for _, handle := range s.inner.Jobs {
		if handle == nil || handle.Ctx == nil {
			continue
		}
		if handle.Ctx.scope.NovelID == novelID && handle.Running.Load() {
			return true
		}
	}
	return false
}

// isIdle 报告锁当前空闲（token 在池内）。
func (m *keyedMutex) isIdle() bool {
	if m == nil {
		return false
	}
	select {
	case <-m.token:
		// 取到即空闲；立即归还，保持状态不变。
		m.token <- struct{}{}
		return true
	default:
		return false
	}
}

// rfc3339Now 返回与 Rust chrono 同形的当前 UTC 时间。
func rfc3339Now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.999999999-07:00") }

// randomUint32 返回一个随机 32 位值（Job ID 后缀，不需要密码学强度）。
func randomUint32() uint32 {
	var buffer [4]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return uint32(time.Now().UnixNano())
	}
	return binary.LittleEndian.Uint32(buffer[:])
}

// prettyJSONBytes 把已压紧的 JSON 重新缩进（与 serde_json::to_vec_pretty 同形）。
func prettyJSONBytes(raw jsontext.Value) []byte {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return []byte(raw)
	}
	encoded, err := json.Marshal(value, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return []byte(raw)
	}
	return encoded
}

// prettyJSONValue 以 2 空格缩进序列化任意值（近似 serde_json::to_vec_pretty）。
func prettyJSONValue(value any) []byte {
	encoded, err := json.Marshal(value, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return []byte("{}")
	}
	return encoded
}

// writeManifestAt 把 manifest 原子写回任务目录（启动恢复用；不经过 JobStore，
// 因为它可能在世代不一致时拒绝打开）。
func writeManifestAt(jobDir string, manifest *agent.Manifest) error {
	if manifest == nil {
		return errors.New("任务清单不可用")
	}
	manifest.Normalize()
	data, err := json.Marshal(manifest, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	target := filepath.Join(jobDir, "manifest.json")
	temp := filepath.Join(jobDir, fmt.Sprintf("manifest.tmp-%d", randomUint32()))
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		if removeErr := os.Remove(target); removeErr == nil {
			if retry := os.Rename(temp, target); retry == nil {
				return nil
			}
		}
		_ = os.Remove(temp)
		return err
	}
	return nil
}
