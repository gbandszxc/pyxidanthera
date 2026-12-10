// 包内共享测试辅助（唯一文件：其它 *_test.go 只使用不重写）。
//
// 夹具全部使用 `t.TempDir()` 与临时 Job 目录：不读写用户的真实数据目录、凭据
// 库或网络。

package translation

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// testPaths 返回指向临时目录的应用目录（data / config / logs 都已创建）。
func testPaths(t *testing.T) paths.Paths {
	t.Helper()
	dir := t.TempDir()
	return paths.Paths{
		DataDir:   dir,
		ConfigDir: filepath.Join(dir, "config"),
		LogsDir:   filepath.Join(dir, "logs"),
	}
}

// testSettings 返回与 Rust `Settings::default()` 一致、但接口指向本机不可达
// 端点的设置（绝不发起真实请求）。
func testSettings() *config.Settings {
	settings := config.Default()
	settings.TranslationAPIURL = "http://127.0.0.1:9/v1"
	settings.TranslationModel = "mock"
	settings.TranslationTargetLanguage = "zh-CN"
	return settings
}

// testFixedStore 在临时目录创建（或补齐）一个 Job 存储。
func testFixedStore(t *testing.T, appPaths paths.Paths, scope agent.JobScope) *agent.JobStore {
	t.Helper()
	store, err := agent.CreateJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("创建 Job 存储: %v", err)
	}
	return store
}

// testJobContext 装配一个单测用 Job 上下文（真实 Job 存储、无 supervisor、不触网）。
//
// 与 Rust `test_job_context` 一致：固定 mock 模型、64 次调用预算、空 journal
// 缓冲、未加载计划缓存。
func testJobContext(t *testing.T, appPaths paths.Paths, settings *config.Settings, scope agent.JobScope, store *agent.JobStore) *JobContext {
	t.Helper()
	if settings == nil {
		settings = testSettings()
	}
	if store == nil {
		store = testFixedStore(t, appPaths, scope)
	}
	model := ModelConfig{
		Format:             "chat_completions",
		BaseURL:            settings.TranslationAPIURL,
		Model:              "mock",
		Extra:              map[string]any{},
		TimeoutSeconds:     60,
		IdleTimeoutSeconds: 10,
		SessionSeed:        "pixiv-tool-test-" + scope.JobID,
	}
	model.SetAPIKey("test-key")
	return newJobContext(jobContextOptions{
		Scope:              scope,
		Store:              store,
		Paths:              appPaths,
		Settings:           *settings,
		TargetLanguage:     "zh-CN",
		TargetLanguageName: "简体中文",
		SourceLanguage:     "ja",
		Budget:             agent.NewBudgetTracker(64),
		BudgetConfig:       agent.BudgetConfig{}.FromSettings(settings),
		Scheduler:          agent.NewScheduler(agent.RuntimeConfigFromSettings(settings)),
		Model:              model,
		Emitter:            agent.NewJobEmitter(NoopSink{}, scope),
		Control:            NewControl(),
		ConfirmBeforeStart: false,
	})
}

// testHandle 用给定上下文与状态构造 Job 句柄（不注册到服务索引）。
func testHandle(t *testing.T, ctx *JobContext, state agent.JobState) *JobHandle {
	t.Helper()
	return &JobHandle{
		Ctx:     ctx,
		Started: time.Now(),
		Runtime: JobRuntime{
			State:   state,
			Phase:   agent.PhasePrepareSource,
			Message: state.String(),
		},
	}
}

// testService 构造带固定凭据的测试服务（不触碰系统凭据库）。
func testService(t *testing.T, appPaths paths.Paths, settings *config.Settings, generation *agent.CacheGeneration) *TranslationService {
	t.Helper()
	key := "test-key"
	return ForTests(appPaths, settings, NoopSink{}, &key, generation)
}

// testJobScope 返回测试 Job 身份。
func testJobScope(tag string) agent.JobScope {
	return agent.JobScope{NovelID: 1, JobID: "20260101000000-" + tag, Generation: 0}
}

// testChunk 构造单片段分块（原文与切块产物同形）。
func testChunk(chunkID string, order uint32, segmentID, text string) translate.Chunk {
	return translate.Chunk{
		ID:    chunkID,
		Order: order,
		Segments: []translate.SourceSegment{
			{ID: segmentID, Text: text, Kind: translate.SegmentKindText},
		},
		Chars: uint32(len([]rune(text))),
	}
}

// testDraft 构造与给定块 / 版本对应的草稿。
func testDraft(chunkID string, version uint64, reviewed, needsRepair bool) translate.Draft {
	return translate.Draft{
		ChunkID:     chunkID,
		Version:     version,
		Segments:    []translate.TranslatedSegment{{ID: "p001-l001-s0", Text: "你好"}},
		Reviewed:    reviewed,
		NeedsRepair: needsRepair,
	}
}

// testReview 构造与给定块 / 草稿版本对应的审查结论。
func testReview(chunkID string, draftVersion uint64, verdict string) translate.Review {
	return translate.Review{
		ChunkID:      chunkID,
		DraftVersion: draftVersion,
		Verdict:      translate.ReviewVerdict(verdict),
		Issues:       []translate.Issue{},
	}
}

// seedChunkArtifacts 写入单块原文、草稿与审查结论（视图与计数测试用）。
//
// draftVersion=0 时只写块原文；verdict 为空串时不写审查结论。
func seedChunkArtifacts(t *testing.T, io *StoreIo, chunkID string, draftVersion uint64, reviewed, needsRepair bool, verdict string) {
	t.Helper()
	artifacts := translate.NewJobArtifacts(io)
	chunk := testChunk(chunkID, 1, "p001-l001-s0", "こんにちは")
	if err := artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	if draftVersion == 0 {
		return
	}
	draft := testDraft(chunkID, draftVersion, reviewed, needsRepair)
	if err := artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿: %v", err)
	}
	if verdict == "" {
		return
	}
	review := testReview(chunkID, draftVersion, verdict)
	if err := artifacts.WriteReview(&review); err != nil {
		t.Fatalf("写入审查: %v", err)
	}
}
