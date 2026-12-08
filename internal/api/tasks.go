package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errTasksUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errTasksUnassembled = errors.New("pixiv-tool：任务服务尚未装配")

// TasksOption 配置任务服务的可选依赖（任务管理器、事件目标等）。
type TasksOption func(*Tasks)

// Tasks 是抓取任务的绑定服务；返回体为原样 JSON（`{items}`、`{status}`、`{error}` 等）。
type Tasks struct{}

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
	return nil, errTasksUnassembled
}

// Create 创建抓取任务；category 缺省 novel，formats 缺省 ["txt","markdown"]，
// pages（0 起页码数组）仅在 illustration + single 时生效。
func (s *Tasks) Create(ctx context.Context, sourceType string, sourceID string, formats []string, category *string, pages []int64) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// Pause 暂停任务。
func (s *Tasks) Pause(ctx context.Context, taskID string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// Resume 继续任务。
func (s *Tasks) Resume(ctx context.Context, taskID string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// Cancel 取消任务。
func (s *Tasks) Cancel(ctx context.Context, taskID string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// RetryFailed 只重试失败项。
func (s *Tasks) RetryFailed(ctx context.Context, taskID string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// Delete 删除单个任务。
func (s *Tasks) Delete(ctx context.Context, taskID string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// DeleteMany 批量删除任务。
func (s *Tasks) DeleteMany(ctx context.Context, taskIDs []string) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}

// DeleteCompleted 删除全部已完成任务。
func (s *Tasks) DeleteCompleted(ctx context.Context) (json.RawMessage, error) {
	return nil, errTasksUnassembled
}
