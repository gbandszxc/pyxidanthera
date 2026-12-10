package api

import (
	"context"
	"errors"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	syncdom "github.com/gbandszxc/Pyxidanthera/internal/sync"
)

// errSyncUnassembled 是契约桩阶段的统一返回；集成单元注入 Sync 服务后删除。
var errSyncUnassembled = errors.New("Pyxidanthera：同步服务尚未装配")

// SyncOption 配置 WebDAV 同步服务的可选依赖。
type SyncOption func(*Sync)

// WithSyncService 注入同步领域服务（含数据库、账号、凭据与设置的完整装配）。
func WithSyncService(service *syncdom.Service) SyncOption {
	return func(s *Sync) { s.service = service }
}

// Sync 是 WebDAV 同步的绑定服务；失败返回结构化错误 `{code, field, message}`
// （领域层返回 *ipcerr.Error，错误码与前端 `sync.errors.*` 逐字对应）。
type Sync struct {
	service *syncdom.Service
}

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
	if s.service == nil {
		return contract.SyncTestResult{}, errSyncUnassembled
	}
	outcome, err := s.service.TestConnection(ctx, config)
	if err != nil {
		return contract.SyncTestResult{}, err
	}
	return contract.SyncTestResult{
		Status:     "ok",
		HTTPStatus: outcome.HTTPStatus,
		HasBackup:  outcome.BackupTime != nil,
		BackupTime: outcome.BackupTime,
	}, nil
}

// Upload 导出所选范围 → 加密 → 上传，返回包大小与导出条数。
func (s *Sync) Upload(ctx context.Context, scopes []string, config *contract.SyncConfigOverride) (contract.UploadSummary, error) {
	if s.service == nil {
		return contract.UploadSummary{}, errSyncUnassembled
	}
	return s.service.Upload(ctx, scopes, config)
}

// Download 下载 → 解密 → 按所选范围合并写回。
func (s *Sync) Download(ctx context.Context, scopes []string, config *contract.SyncConfigOverride) (contract.DownloadSummary, error) {
	if s.service == nil {
		return contract.DownloadSummary{}, errSyncUnassembled
	}
	return s.service.Download(ctx, scopes, config)
}
