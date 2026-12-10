// Package api 注册跨 IPC 的绑定服务与事件声明。
//
// 事件只允许 Emit 到主窗口，禁止 Broadcast：登录窗 / reCAPTCHA 窗加载的是第三方
// 页面（pixiv.net），Broadcast 会把翻译预览与错误码泄露给第三方页面 JS。事件目标
// （主窗口）由集成单元通过选项注入到需要发射事件的服务。
package api

import (
	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
)

var (
	// JobEvent 是整篇翻译的 Job 状态 / 进度事件（原 `translation://job`）。
	//
	// 只能 Emit 到主窗口；禁止 Broadcast，避免翻译预览泄露给登录窗 / reCAPTCHA 窗
	// 里的第三方页面。
	JobEvent = mygo.NewEvent[contract.JobEvent]("translation:job")

	// TaskProgress 是抓取任务进度事件（原 `task://progress`），每个 item 结束发一次。
	//
	// 只能 Emit 到主窗口；禁止 Broadcast（第三方页面不应看到任务标题）。
	TaskProgress = mygo.NewEvent[contract.TaskProgress]("task:progress")

	// TaskDone 是抓取任务终态事件（原 `task://done`），终态发一次。
	//
	// 只能 Emit 到主窗口；禁止 Broadcast。
	TaskDone = mygo.NewEvent[contract.TaskDone]("task:done")

	// AppConfirmExit 是关闭 / 退出确认事件（原 `app://confirm-exit`，无负载）。
	//
	// 只能 Emit 到主窗口；禁止 Broadcast，否则第三方页面可伪造退出确认流程。
	AppConfirmExit = mygo.NewEvent[contract.ConfirmExit]("app:confirm-exit")
)
