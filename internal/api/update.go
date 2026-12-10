package api

import (
	"context"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/update"
)

// UpdateOption 配置更新服务的可选依赖。
type UpdateOption func(*Update)

// WithUpdateService 注入更新领域服务（默认使用 MyGo 宿主更新器；集成单元
// 需要替换版本来源 / 宿主能力时注入自己的实例）。
func WithUpdateService(service *update.Service) UpdateOption {
	return func(s *Update) { s.service = service }
}

// Update 是应用自更新的绑定服务。
type Update struct {
	service *update.Service
}

// NewUpdate 创建更新服务；选项由集成单元注入。
func NewUpdate(opts ...UpdateOption) *Update {
	s := &Update{service: update.New()}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Check 检查 GitHub releases 是否有新的稳定版。
func (s *Update) Check(ctx context.Context) (contract.UpdateCheckInfo, error) {
	return s.service.Check(ctx)
}

// Download 下载更新包，进度经通道推送（phase / file_name / downloaded / total /
// bytes_per_second，节流 200ms + 2s 滑动窗口算速率）。
func (s *Update) Download(ctx context.Context, version string, progress *mygo.Channel[contract.UpdateProgress]) (contract.UpdateDownloadResult, error) {
	var sender func(contract.UpdateProgress) error
	if progress == nil {
		sender = func(contract.UpdateProgress) error { return nil }
	} else {
		sender = updateProgressSender(progress)
	}
	return s.service.Download(ctx, version, sender)
}

// Install 安装已下载的更新包。
func (s *Update) Install(ctx context.Context) error {
	return s.service.Install(ctx)
}

// Cancel 取消进行中的更新包下载。
func (s *Update) Cancel(ctx context.Context) error {
	return s.service.Cancel()
}

// OpenDirectory 在文件管理器中打开更新包所在目录。
func (s *Update) OpenDirectory(ctx context.Context) error {
	return s.service.OpenDirectory()
}

// updateProgressChannel 是进度通道的发送面；*mygo.Channel 实现它，测试可用 fake。
type updateProgressChannel interface {
	Send(contract.UpdateProgress) error
}

// updateProgressSender 把通道发送适配为领域层的进度回调。
//
// Send 失败（页面已关闭通道）后停止发送；页面关闭通道本身会取消调用的 ctx，
// 进行中的下载由领域层随之中止。
func updateProgressSender(channel updateProgressChannel) func(contract.UpdateProgress) error {
	closed := false
	return func(progress contract.UpdateProgress) error {
		if closed {
			return nil
		}
		if err := channel.Send(progress); err != nil {
			closed = true
		}
		return nil
	}
}
