// task_manager.go 实现任务状态机：pending → running ⇄ paused → done/failed/canceled。
//
// 语义对齐 Rust `core/task_manager.rs`：
//   - CreateTask 校验通过后 INSERT pending、注册控制句柄、后台 goroutine 跑
//     爬虫，立即返回 task_id；
//   - RetryFailed 读原任务 failed_ids，逗号拼接为新任务 source_id，串行复用
//     同一 items 管线（共用新 task_id，计数累计）；
//   - 删除 / 批量删除：非终态任务先 cancel 再删记录；
//   - 任务终态后移除运行句柄防泄漏；程序退出不清理（进程即生命周期）。
package crawl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/pixiv"
	"github.com/gbandszxc/pixiv-tool/internal/store"
)

// ErrTaskNotFound 是「任务不存在」的结构化错误（绑定层按它返回 200+error）。
var ErrTaskNotFound = errors.New("任务不存在")

// ErrNoFailedItems 是「没有失败项」的结构化错误。
var ErrNoFailedItems = errors.New("没有失败项")

// ErrNotLoggedIn 是任务创建 / 重试时的登录守卫文案（与 Rust 逐字一致）。
var ErrNotLoggedIn = errors.New("未登录，请先登录")

// TaskManager 管理任务生命周期：创建、暂停、继续、取消、重试失败、删除。
type TaskManager struct {
	db      *store.DB
	dataDir string

	apiFactory func(cookies map[string]string) (*pixiv.API, error)

	mu    sync.Mutex
	tasks map[string]*TaskControls
}

// TaskManagerOption 配置任务管理器的可选依赖。
type TaskManagerOption func(*TaskManager)

// WithAPIFactory 注入 pixiv API 构造器（测试注入 httptest 基址；缺省按真实
// 客户端构造）。cookies 为登录态。
func WithAPIFactory(factory func(cookies map[string]string) (*pixiv.API, error)) TaskManagerOption {
	return func(m *TaskManager) {
		if factory != nil {
			m.apiFactory = factory
		}
	}
}

// NewTaskManager 创建任务管理器；dataDir 是相对 output_dir 的锚定根。
func NewTaskManager(db *store.DB, dataDir string, opts ...TaskManagerOption) *TaskManager {
	m := &TaskManager{
		db:      db,
		dataDir: dataDir,
		tasks:   make(map[string]*TaskControls),
		apiFactory: func(cookies map[string]string) (*pixiv.API, error) {
			client, err := pixiv.NewClient(cookies)
			if err != nil {
				return nil, err
			}
			return pixiv.NewAPI(client), nil
		},
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// CreateTaskParams 是 CreateTask 的入参（对齐 Rust create_task 的八个参数）。
type CreateTaskParams struct {
	SourceType string
	SourceID   string
	Formats    []string
	Category   string
	Cookies    map[string]string
	Settings   config.Settings
	Sink       Sink
	// Pages 是 0 起页码数组（仅 illustration + single 生效）；nil = 未指定。
	Pages []int64
}

// CreateTask 创建任务并立即返回 task_id，爬取在后台 goroutine 内执行。
//
// 校验（不通过返回 error，不落库）：
//   - category ∈ {novel, illustration}，否则「未知任务分类: {c}」；
//   - source_type 合法（novel: single/series/user；illustration: single/user），
//     否则「未知来源类型: {t}」；
//   - cookies 含非空 PHPSESSID，否则「未登录，请先登录」；
//   - pages 仅在 illustration + single 时生效：空数组 / 含负数 →
//     「页码必须是非负整数」；其余组合忽略（不报错）。
func (m *TaskManager) CreateTask(ctx context.Context, p CreateTaskParams) (string, error) {
	if p.Category != "novel" && p.Category != "illustration" {
		return "", fmt.Errorf("未知任务分类: %s", p.Category)
	}
	allowed := false
	if p.Category == "novel" {
		allowed = p.SourceType == "single" || p.SourceType == "series" || p.SourceType == "user"
	} else {
		allowed = p.SourceType == "single" || p.SourceType == "user"
	}
	if !allowed {
		return "", fmt.Errorf("未知来源类型: %s", p.SourceType)
	}
	if !hasPHPSESSID(p.Cookies) {
		return "", ErrNotLoggedIn
	}
	sourceNum, err := parsePositiveID(p.SourceID)
	if err != nil {
		return "", err
	}
	// 页码只在「插画 + 单作品」时生效；其它组合静默忽略。
	var pages []int
	if p.Category == "illustration" && p.SourceType == "single" {
		pages, err = normalizePages(p.Pages)
		if err != nil {
			return "", err
		}
	}
	pagesJSON := "[]"
	if pages != nil {
		pagesJSON = marshalIntArray(pages)
	}

	taskID := newTaskID()
	now := store.NowISO()
	if err := m.db.InsertTask(ctx, &store.TaskInsert{
		TaskID:     taskID,
		SourceType: p.SourceType,
		SourceID:   p.SourceID,
		Category:   p.Category,
		Status:     "pending",
		Pages:      pagesJSON,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		return "", err
	}
	controls := NewTaskControls()
	m.register(taskID, controls)

	// 后台任务使用独立 context：IPC 调用返回后请求 context 会取消，不能让它
	// 中断抓取（Rust tokio::spawn 的等价物）。
	bgCtx := context.WithoutCancel(ctx)
	db, dataDir := m.db, m.dataDir
	category := p.Category
	sourceType := p.SourceType
	settings := p.Settings
	formats := p.Formats
	cookies := p.Cookies
	sink := p.Sink
	go func() {
		api, err := m.apiFactory(cookies)
		if err != nil {
			failFast(bgCtx, db, sink, taskID, fmt.Sprintf("创建 HTTP 客户端失败: %v", err))
			m.removeControls(taskID)
			return
		}
		if category == "novel" {
			source := NovelSource{Kind: NovelSingle, ID: sourceNum}
			switch sourceType {
			case "series":
				source.Kind = NovelSeries
			case "user":
				source.Kind = NovelUser
			}
			RunNovelCrawler(bgCtx, NovelCrawlArgs{
				DB:                          db,
				API:                         api,
				Source:                      source,
				TaskID:                      taskID,
				Formats:                     formats,
				OutputDir:                   settings.OutputDir,
				DataDir:                     dataDir,
				NovelFilenameTemplate:       settings.NovelFilenameTemplate,
				NovelSeriesFilenameTemplate: settings.NovelSeriesFilenameTemplate,
				MaxWaitSeconds:              settings.MaxWaitSeconds,
				Controls:                    controls,
				Sink:                        sink,
			})
		} else {
			var userID *int64
			source := IllustSource{Kind: IllustSingle, ID: sourceNum}
			if sourceType == "user" {
				uid := sourceNum
				userID = &uid
				source.Kind = IllustUser
			}
			RunIllustCrawler(bgCtx, IllustCrawlArgs{
				DB:                     db,
				API:                    api,
				Source:                 source,
				TaskID:                 taskID,
				Formats:                formats,
				OutputDir:              settings.OutputDir,
				DataDir:                dataDir,
				UserID:                 userID,
				IllustFilenameTemplate: settings.IllustFilenameTemplate,
				Pages:                  pages,
				MaxWaitSeconds:         settings.MaxWaitSeconds,
				Controls:               controls,
				Sink:                   sink,
			})
		}
		m.removeControls(taskID)
	}()
	return taskID, nil
}

// Pause 暂停：闸门置 true + 状态写 paused。
func (m *TaskManager) Pause(ctx context.Context, taskID string) error {
	controls, err := m.controlsOf(taskID)
	if err != nil {
		return err
	}
	controls.SetPaused(true)
	return m.db.UpdateTaskFields(ctx, taskID, []store.TaskField{{Name: "status", Value: "paused"}})
}

// Resume 继续：闸门置 false + 状态写 running。
func (m *TaskManager) Resume(ctx context.Context, taskID string) error {
	controls, err := m.controlsOf(taskID)
	if err != nil {
		return err
	}
	controls.SetPaused(false)
	return m.db.UpdateTaskFields(ctx, taskID, []store.TaskField{{Name: "status", Value: "running"}})
}

// Cancel 取消：cancel 标志 + 解除暂停 + 状态写 canceled（终态由爬虫侧确认：
// 正在下载的当前项会下完）。
func (m *TaskManager) Cancel(ctx context.Context, taskID string) error {
	controls, err := m.controlsOf(taskID)
	if err != nil {
		return err
	}
	controls.Cancel()
	return m.db.UpdateTaskFields(ctx, taskID, []store.TaskField{{Name: "status", Value: "canceled"}})
}

// RetryFailed 重试任务失败项并返回新任务 id。
//
// 原任务不存在 → ErrTaskNotFound；没有失败项 → ErrNoFailedItems；
// 未登录 → ErrNotLoggedIn。source_type 保留原任务标签、source_id 为逗号拼接。
func (m *TaskManager) RetryFailed(ctx context.Context, taskID string, cookies map[string]string, settings config.Settings, sink Sink) (string, error) {
	task, err := m.db.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrTaskNotFound
		}
		return "", err
	}
	failedIDs := parseFailedIDs(task.FailedIDs)
	if len(failedIDs) == 0 {
		return "", ErrNoFailedItems
	}
	if !hasPHPSESSID(cookies) {
		return "", ErrNotLoggedIn
	}

	retryID := newTaskID()
	now := store.NowISO()
	// 页码随原任务复制（重试仍只补原任务选中的页）；坏 JSON 视为全部页。
	var retryPages []int
	if parsed := parseInt64Array(task.Pages); parsed != nil {
		if normalized, err := normalizePages(parsed); err == nil {
			retryPages = normalized
		}
	}
	retryPagesJSON := "[]"
	if retryPages != nil {
		retryPagesJSON = marshalIntArray(retryPages)
	}
	if err := m.db.InsertTask(ctx, &store.TaskInsert{
		TaskID: retryID,
		// 与 Python 版一致：source_type 保留原任务标签，source_id 为逗号拼接。
		SourceType: task.SourceType,
		SourceID:   joinInt64(failedIDs),
		Category:   task.Category,
		Status:     "pending",
		Pages:      retryPagesJSON,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		return "", err
	}
	controls := NewTaskControls()
	m.register(retryID, controls)

	bgCtx := context.WithoutCancel(ctx)
	db, dataDir := m.db, m.dataDir
	category := task.Category
	outputDir := settings.OutputDir
	formats := settings.OutputFormats
	retryTaskID := retryID
	go func() {
		api, err := m.apiFactory(cookies)
		if err != nil {
			failFast(bgCtx, db, sink, retryTaskID, fmt.Sprintf("创建 HTTP 客户端失败: %v", err))
			m.removeControls(retryTaskID)
			return
		}
		if category == "novel" {
			// 逐 id 串行、共用一个 task_id（计数累计），order 固定 nil。
			items := make([]NovelItem, len(failedIDs))
			for i, id := range failedIDs {
				items[i] = NovelItem{NovelID: id}
			}
			runNovelItems(bgCtx, NovelCrawlArgs{
				DB:                          db,
				API:                         api,
				Source:                      NovelSource{Kind: NovelSingle, ID: 0},
				TaskID:                      retryTaskID,
				Formats:                     formats,
				OutputDir:                   outputDir,
				DataDir:                     dataDir,
				NovelFilenameTemplate:       settings.NovelFilenameTemplate,
				NovelSeriesFilenameTemplate: settings.NovelSeriesFilenameTemplate,
				MaxWaitSeconds:              settings.MaxWaitSeconds,
				Controls:                    controls,
				Sink:                        sink,
			}, items)
		} else {
			// 插画重试：逐 id 单作品语义、目录 {output}/pic/、增量计数。
			runIllustItems(bgCtx, IllustCrawlArgs{
				DB:                     db,
				API:                    api,
				Source:                 IllustSource{Kind: IllustSingle, ID: 0},
				TaskID:                 retryTaskID,
				Formats:                nil,
				OutputDir:              outputDir,
				DataDir:                dataDir,
				UserID:                 nil,
				IllustFilenameTemplate: settings.IllustFilenameTemplate,
				Pages:                  retryPages,
				MaxWaitSeconds:         settings.MaxWaitSeconds,
				Controls:               controls,
				Sink:                   sink,
			}, failedIDs)
		}
		m.removeControls(retryTaskID)
	}()
	return retryID, nil
}

// ListTasks 返回任务列表（created_at 倒序）；category 为 nil 表示不过滤。
func (m *TaskManager) ListTasks(ctx context.Context, category *string) ([]store.TaskRow, error) {
	filter := ""
	if category != nil {
		filter = *category
	}
	return m.db.ListTasks(ctx, filter)
}

// GetTask 返回任务详情；不存在时返回 (nil, nil)（Rust `get_task` 语义）。
func (m *TaskManager) GetTask(ctx context.Context, taskID string) (*store.TaskRow, error) {
	row, err := m.db.GetTask(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// DeleteTasks 批量删除任务记录（非终态先取消）；有任意 id 不存在时返回
// ErrTaskNotFound 且整个批次不删除。
func (m *TaskManager) DeleteTasks(ctx context.Context, taskIDs []string) (int, error) {
	if len(taskIDs) == 0 {
		return 0, errors.New("task_ids 不能为空")
	}
	for _, taskID := range taskIDs {
		// 查询失败仅记日志（删除本身会再暴露底层错误）。
		if task, err := m.GetTask(ctx, taskID); err == nil && task != nil {
			if !store.IsTerminalTaskStatus(task.Status) {
				if err := m.Cancel(ctx, taskID); err != nil {
					slog.Warn("取消进行中任务失败", "task_id", taskID, "error", err)
				}
			}
		}
	}
	deleted, missing, err := m.db.DeleteTasks(ctx, taskIDs)
	if err != nil {
		return 0, err
	}
	if len(missing) > 0 {
		return 0, ErrTaskNotFound
	}
	return deleted, nil
}

// DeleteCompleted 清除全部已完成任务记录。
func (m *TaskManager) DeleteCompleted(ctx context.Context) (int, error) {
	return m.db.DeleteCompletedTasks(ctx)
}

// register 登记任务控制句柄。
func (m *TaskManager) register(taskID string, controls *TaskControls) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks[taskID] = controls
}

// controlsOf 取任务控制句柄；任务不存在 / 已终态移除 → ErrTaskNotFound。
func (m *TaskManager) controlsOf(taskID string) (*TaskControls, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	controls, ok := m.tasks[taskID]
	if !ok {
		return nil, ErrTaskNotFound
	}
	return controls, nil
}

// removeControls 后台任务结束时移除运行句柄（防泄漏）。
func (m *TaskManager) removeControls(taskID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tasks, taskID)
}

// failFast 是 spawn 前置失败（HTTP 客户端构造失败）：直接标记 failed 并发终态事件。
func failFast(ctx context.Context, db *store.DB, sink Sink, taskID, errorMessage string) {
	slog.Error("任务启动失败", "task_id", taskID, "error", errorMessage)
	if err := db.UpdateTaskFields(ctx, taskID, []store.TaskField{
		{Name: "status", Value: "failed"},
		{Name: "error", Value: errorMessage},
	}); err != nil {
		slog.Error("任务写失败状态出错", "task_id", taskID, "error", err)
	}
	emitDone(sink, taskID, "failed", &taskCounters{})
}

// normalizePages 是页码校验与归一（纯函数）：nil → nil（全部页）；空数组 /
// 含负数 → 「页码必须是非负整数」；否则去重升序。
func normalizePages(pages []int64) ([]int, error) {
	if pages == nil {
		return nil, nil
	}
	if len(pages) == 0 {
		return nil, errors.New("页码必须是非负整数")
	}
	normalized := make([]int, 0, len(pages))
	seen := make(map[int]struct{}, len(pages))
	for _, p := range pages {
		if p < 0 {
			return nil, errors.New("页码必须是非负整数")
		}
		idx := int(p)
		if _, ok := seen[idx]; ok {
			continue
		}
		seen[idx] = struct{}{}
		normalized = append(normalized, idx)
	}
	sortInts(normalized)
	return normalized, nil
}

// parsePositiveID 校验来源 id：先 trim 后解析，必须为正整数。
func parsePositiveID(sourceID string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(sourceID), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("来源 ID 必须是数字: %s", sourceID)
	}
	if id <= 0 {
		return 0, errors.New("来源 ID 必须是正整数")
	}
	return id, nil
}

// hasPHPSESSID 判定登录 Cookie 是否含非空 PHPSESSID（空白视为未登录）。
func hasPHPSESSID(cookies map[string]string) bool {
	v, ok := cookies["PHPSESSID"]
	return ok && strings.TrimSpace(v) != ""
}

// parseFailedIDs 解析 failed_ids JSON 数组；坏 JSON 视为空。
func parseFailedIDs(raw string) []int64 {
	parsed := parseInt64Array(raw)
	if parsed == nil {
		return nil
	}
	out := make([]int64, 0, len(parsed))
	for _, id := range parsed {
		if id > 0 {
			out = append(out, id)
		}
	}
	return out
}
