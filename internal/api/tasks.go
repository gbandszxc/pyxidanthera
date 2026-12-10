package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/crawl"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// errTasksUnassembled 是依赖未注入时的统一返回。
var errTasksUnassembled = errors.New("Pyxidanthera：任务服务尚未装配")

// CookieLoader 读取登录 Cookie（由 creds 包实现）；返回 (nil, nil) 表示未登录。
type CookieLoader interface {
	// Load 返回当前登录态 Cookie；无登录态时返回 nil。
	Load() (map[string]string, error)
}

// SettingsSource 返回当前设置快照（任务创建 / 重试时取一次）。
type SettingsSource func() config.Settings

// TasksOption 配置任务服务的可选依赖。
type TasksOption func(*Tasks)

// WithTasksManager 注入任务管理器（crawl.TaskManager）。
func WithTasksManager(manager *crawl.TaskManager) TasksOption {
	return func(s *Tasks) { s.manager = manager }
}

// WithTasksCookies 注入登录态读取器（creds.CookieStore）。
func WithTasksCookies(loader CookieLoader) TasksOption {
	return func(s *Tasks) { s.cookies = loader }
}

// WithTasksSettings 注入设置快照读取器。
func WithTasksSettings(source SettingsSource) TasksOption {
	return func(s *Tasks) { s.settings = source }
}

// WithTasksWindowSource 注入事件目标主窗口（只 Emit，禁止 Broadcast）。
func WithTasksWindowSource(window func() *mygo.Window) TasksOption {
	return func(s *Tasks) { s.window = window }
}

// Tasks 是抓取任务的绑定服务；返回体为原样 JSON（`{items}`、`{status}`、`{error}` 等）。
type Tasks struct {
	manager  *crawl.TaskManager
	cookies  CookieLoader
	settings SettingsSource
	window   func() *mygo.Window
}

// NewTasks 创建任务服务；选项由集成单元注入。
func NewTasks(opts ...TasksOption) *Tasks {
	s := &Tasks{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// List 返回任务列表，可按 category（novel / illustration）过滤。
func (s *Tasks) List(ctx context.Context, category *string) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	if category != nil && *category != "novel" && *category != "illustration" {
		return nil, fmt.Errorf("未知任务分类: %s", *category)
	}
	items, err := s.manager.ListTasks(ctx, category)
	if err != nil {
		return nil, err
	}
	return marshalTasks(struct {
		Items []store.TaskRow `json:"items"`
	}{Items: items})
}

// Create 创建抓取任务；category 缺省 novel，formats 缺省 ["txt","markdown"]，
// pages（0 起页码数组）仅在 illustration + single 时生效。
func (s *Tasks) Create(ctx context.Context, sourceType string, sourceID string, formats []string, category *string, pages []int64) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	cat := "novel"
	if category != nil {
		cat = *category
	}
	cookies := s.loadCookies()
	if cookies == nil {
		return marshalTasks(taskErrorResponse{Error: "未登录，请先登录"})
	}
	taskID, err := s.manager.CreateTask(ctx, crawl.CreateTaskParams{
		SourceType: sourceType,
		SourceID:   sourceID,
		Formats:    formats,
		Category:   cat,
		Cookies:    cookies,
		Settings:   s.settingsSnapshot(),
		Sink:       s.taskSink(),
		Pages:      pages,
	})
	if err != nil {
		// 分类 / 来源 / 登录校验失败：业务错误走 200 + error（对齐旧端点）。
		return marshalTasks(taskErrorResponse{Error: err.Error()})
	}
	return marshalTasks(taskCreatedResponse{TaskID: taskID, Status: "pending"})
}

// Pause 暂停任务。
func (s *Tasks) Pause(ctx context.Context, taskID string) (json.RawMessage, error) {
	return s.controlTask(ctx, taskID, "paused", func() error { return s.manager.Pause(ctx, taskID) })
}

// Resume 继续任务。
func (s *Tasks) Resume(ctx context.Context, taskID string) (json.RawMessage, error) {
	return s.controlTask(ctx, taskID, "running", func() error { return s.manager.Resume(ctx, taskID) })
}

// Cancel 取消任务。
func (s *Tasks) Cancel(ctx context.Context, taskID string) (json.RawMessage, error) {
	return s.controlTask(ctx, taskID, "canceled", func() error { return s.manager.Cancel(ctx, taskID) })
}

// RetryFailed 只重试失败项（返回新任务 id）。
func (s *Tasks) RetryFailed(ctx context.Context, taskID string) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	cookies := s.loadCookies()
	if cookies == nil {
		return marshalTasks(taskErrorResponse{Error: "未登录，请先登录"})
	}
	newTaskID, err := s.manager.RetryFailed(ctx, taskID, cookies, s.settingsSnapshot(), s.taskSink())
	if err != nil {
		return marshalTasks(taskErrorResponse{Error: err.Error()})
	}
	return marshalTasks(taskCreatedResponse{TaskID: newTaskID, Status: "pending"})
}

// Delete 删除单个任务（进行中任务先 cancel）。
func (s *Tasks) Delete(ctx context.Context, taskID string) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	deleted, err := s.manager.DeleteTasks(ctx, []string{taskID})
	if err != nil {
		return nil, err
	}
	return marshalTasks(taskDeletedResponse{Deleted: deleted})
}

// DeleteMany 批量删除任务（进行中任务先 cancel）；空列表 / 有不存在 → reject。
func (s *Tasks) DeleteMany(ctx context.Context, taskIDs []string) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	deleted, err := s.manager.DeleteTasks(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	return marshalTasks(taskDeletedResponse{Deleted: deleted})
}

// DeleteCompleted 删除全部已完成任务。
func (s *Tasks) DeleteCompleted(ctx context.Context) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	deleted, err := s.manager.DeleteCompleted(ctx)
	if err != nil {
		return nil, err
	}
	return marshalTasks(taskDeletedResponse{Deleted: deleted})
}

// controlTask 是 pause / resume / cancel 的公共形状：成功 → {"status":...}；
// 「任务不存在」→ 200 + error（对齐旧 404 detail 转 error 风格）；其余错误 reject。
func (s *Tasks) controlTask(ctx context.Context, taskID, okStatus string, op func() error) (json.RawMessage, error) {
	if s.manager == nil {
		return nil, errTasksUnassembled
	}
	if err := op(); err != nil {
		if errors.Is(err, crawl.ErrTaskNotFound) {
			return marshalTasks(taskErrorResponse{Error: err.Error()})
		}
		return nil, err
	}
	return marshalTasks(taskStatusResponse{Status: okStatus})
}

// loadCookies 读取登录 Cookie；未登录 / 读取失败 → nil（调用方返回 200+error）。
func (s *Tasks) loadCookies() map[string]string {
	if s.cookies == nil {
		return nil
	}
	cookies, err := s.cookies.Load()
	if err != nil {
		slog.Warn("读取登录态失败", "error", err)
		return nil
	}
	if len(cookies) == 0 {
		return nil
	}
	return cookies
}

// settingsSnapshot 返回设置快照；未注入时用默认设置（集成单元必须注入）。
func (s *Tasks) settingsSnapshot() config.Settings {
	if s.settings != nil {
		return s.settings()
	}
	return *config.Default()
}

// taskSink 构建事件出口：只 Emit 到主窗口，窗口未注入时丢弃。
func (s *Tasks) taskSink() crawl.Sink {
	if s.window == nil {
		return nil
	}
	win := s.window()
	if win == nil {
		return nil
	}
	return crawl.SinkFunc{
		ProgressFunc: func(p contract.TaskProgress) {
			// 前端未监听 / 窗口已关闭不算错误，静默丢弃。
			_ = TaskProgress.Emit(win, p)
		},
		DoneFunc: func(d contract.TaskDone) {
			_ = TaskDone.Emit(win, d)
		},
	}
}

// taskCreatedResponse 是 task_create / task_retry_failed 的成功回执。
type taskCreatedResponse struct {
	TaskID string `json:"task_id"`
	Status string `json:"status"`
}

// taskStatusResponse 是 pause / resume / cancel 的成功回执。
type taskStatusResponse struct {
	Status string `json:"status"`
}

// taskDeletedResponse 是删除类方法的成功回执。
type taskDeletedResponse struct {
	Deleted int `json:"deleted"`
}

// taskErrorResponse 是业务错误回执（200 + {"error":...}）。
type taskErrorResponse struct {
	Error string `json:"error"`
}

// marshalTasks 把回执编码为 json/v2 原文（字段名 snake_case、大小写敏感）。
func marshalTasks(value any) (json.RawMessage, error) {
	raw, err := jsonv2.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
