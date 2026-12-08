package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errLibraryUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errLibraryUnassembled = errors.New("pixiv-tool：文库服务尚未装配")

// LibraryOption 配置文库服务的可选依赖（数据库、路径、文件管理器等）。
type LibraryOption func(*Library)

// Library 是本地文库（小说 / 插画）的删除、打开与逐页保存绑定服务。
type Library struct{}

// NewLibrary 创建文库服务；选项由集成单元注入。
func NewLibrary(opts ...LibraryOption) *Library {
	s := &Library{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NovelDelete 删除单本小说；deleteFile 同时删除已下载文件。
func (s *Library) NovelDelete(ctx context.Context, novelID int64, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// NovelsBatchDelete 批量删除小说。
func (s *Library) NovelsBatchDelete(ctx context.Context, novelIDs []int64, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// NovelsDeleteAll 删除全部小说。
func (s *Library) NovelsDeleteAll(ctx context.Context, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// IllustrationDelete 删除单个插画作品。
func (s *Library) IllustrationDelete(ctx context.Context, artworkID int64, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// IllustrationsBatchDelete 批量删除插画作品。
func (s *Library) IllustrationsBatchDelete(ctx context.Context, artworkIDs []int64, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// IllustrationsDeleteAll 删除全部插画作品。
func (s *Library) IllustrationsDeleteAll(ctx context.Context, deleteFile bool) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// OpenNovelFile 用系统默认程序打开小说文件；kind 为 txt / md / epub，缺省取已下载格式。
func (s *Library) OpenNovelFile(ctx context.Context, novelID int64, kind *string) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// OpenIllustrationFolder 在文件管理器中打开作品目录。
func (s *Library) OpenIllustrationFolder(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// IllustSavedPages 返回作品已保存的页码列表。
func (s *Library) IllustSavedPages(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}

// IllustSavePage 保存作品指定页（page 从 1 起）。
func (s *Library) IllustSavePage(ctx context.Context, artworkID int64, page int64) (json.RawMessage, error) {
	return nil, errLibraryUnassembled
}
