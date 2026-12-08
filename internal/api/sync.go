package api

import (
	"context"
	"errors"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
)

// errSyncUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errSyncUnassembled = errors.New("pixiv-tool：同步服务尚未装配")

// SyncOption 配置 WebDAV 同步服务的可选依赖（设置、凭据、数据库等）。
type SyncOption func(*Sync)

// Sync 是 WebDAV 同步的绑定服务；失败返回结构化错误 `{code, field, message}`
// （实现单元返回 *ipcerr.Error）。
type Sync struct{}

// NewSync 创建同步服务；选项由集成单元注入。
func NewSync(opts ...SyncOption) *Sync {
	s := &Sync{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// TestConnection 测试 WebDAV 连通性：建目录 + 探测远端同步包，不读不写包内容。
func (s *Sync) TestConnection(ctx context.Context, config *contract.SyncConfigOverride) (contract.SyncTestResult, error) {
	var zero contract.SyncTestResult
	return zero, errSyncUnassembled
}

// Upload 导出所选范围 → 加密 → 上传，返回包大小与导出条数。
func (s *Sync) Upload(ctx context.Context, scopes []string, config *contract.SyncConfigOverride) (contract.UploadSummary, error) {
	var zero contract.UploadSummary
	return zero, errSyncUnassembled
}

// Download 下载 → 解密 → 按所选范围合并写回。
func (s *Sync) Download(ctx context.Context, scopes []string, config *contract.SyncConfigOverride) (contract.DownloadSummary, error) {
	var zero contract.DownloadSummary
	return zero, errSyncUnassembled
}
