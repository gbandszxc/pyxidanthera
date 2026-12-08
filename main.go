package main

import (
	"log"

	"github.com/egoist/mygo"
)

// Bootstrap 目前只承载一个探针方法，用于证明前端到 Go 的 IPC 绑定管线可用；
// 领域服务由后续单元在 main 的 Bind 区注册。
type Bootstrap struct{}

// Ping 返回固定应答，供验收确认前端到 Go 的绑定管线。
func (Bootstrap) Ping() string { return "pong" }

func main() {
	// 装配区：后续单元在此依次 Bind 各领域服务，并在 App.WhenReady 里
	// 用 App.Protocol.Handle 注册四个图片/下载自定义协议、挂设置菜单与关闭确认。
	mygo.Bind(Bootstrap{})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Pixiv Tool",
			Width:     1200,
			Height:    800,
			MinWidth:  960,
			MinHeight: 640,
			URL:       "/",
		})
		// 页面 <title> 是 pixiv-tool；Tauri 版窗口标题固定为产品名，这里同样拦截页面标题更新。
		win.Page().OnPageTitleUpdated(func(e *mygo.TitleEvent) {
			e.PreventDefault()
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
