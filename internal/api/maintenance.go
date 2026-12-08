package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errMaintenanceUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errMaintenanceUnassembled = errors.New("pixiv-tool：维护服务尚未装配")

// MaintenanceOption 配置维护服务的可选依赖（路径、缓存目录等）。
type MaintenanceOption func(*Maintenance)

// Maintenance 是维护动作的绑定服务（日志 / 缓存）。
type Maintenance struct{}

// NewMaintenance 创建维护服务；选项由集成单元注入。
func NewMaintenance(opts ...MaintenanceOption) *Maintenance {
	s := &Maintenance{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ClearLogs 清空日志目录下当前及轮转的 .log 文件，返回 `{"status":"success"}`。
func (s *Maintenance) ClearLogs(ctx context.Context) (json.RawMessage, error) {
	return nil, errMaintenanceUnassembled
}

// Info 返回维护信息（数据 / 配置 / 缓存目录与占用等 JSON）。
func (s *Maintenance) Info(ctx context.Context) (json.RawMessage, error) {
	return nil, errMaintenanceUnassembled
}

// ReadLogs 返回当前日志文件尾部文本。
func (s *Maintenance) ReadLogs(ctx context.Context) (string, error) {
	return "", errMaintenanceUnassembled
}

// ClearCache 清理缓存；kind 为 translation 或 images。
func (s *Maintenance) ClearCache(ctx context.Context, kind string) (json.RawMessage, error) {
	return nil, errMaintenanceUnassembled
}
