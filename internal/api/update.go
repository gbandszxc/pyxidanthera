package api

import (
	"context"
	"errors"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
)

// errUpdateUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errUpdateUnassembled = errors.New("pixiv-tool：更新服务尚未装配")

// UpdateOption 配置更新服务的可选依赖（应用版本、下载目录、宿主打开能力等）。
type UpdateOption func(*Update)

// Update 是应用自更新的绑定服务。
type Update struct{}

// NewUpdate 创建更新服务；选项由集成单元注入。
func NewUpdate(opts ...UpdateOption) *Update {
	s := &Update{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Check 检查 GitHub releases 是否有新的稳定版。
func (s *Update) Check(ctx context.Context) (contract.UpdateCheckInfo, error) {
	var zero contract.UpdateCheckInfo
	return zero, errUpdateUnassembled
}

// Download 下载更新包，进度经通道推送（phase / file_name / downloaded / total /
// bytes_per_second，节流 200ms + 2s 滑动窗口算速率）。
func (s *Update) Download(ctx context.Context, version string, progress *mygo.Channel[contract.UpdateProgress]) (contract.UpdateDownloadResult, error) {
	var zero contract.UpdateDownloadResult
	return zero, errUpdateUnassembled
}

// Install 安装已下载的更新包。
func (s *Update) Install(ctx context.Context) error {
	return errUpdateUnassembled
}

// Cancel 取消进行中的更新包下载。
func (s *Update) Cancel(ctx context.Context) error {
	return errUpdateUnassembled
}

// OpenDirectory 在文件管理器中打开更新包所在目录。
func (s *Update) OpenDirectory(ctx context.Context) error {
	return errUpdateUnassembled
}
