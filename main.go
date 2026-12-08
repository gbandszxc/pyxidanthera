package main

import (
	"log"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pixiv-tool/internal/api"
)

func main() {
	// 装配区：契约桩阶段以无参构造固定 13 个绑定服务；集成单元改为带选项注入，
	// 并在 App.WhenReady 里用 App.Protocol.Handle 注册四个图片/下载自定义协议、
	// 挂设置菜单与关闭确认。
	mygo.Bind(
		api.NewTranslation(),
		api.NewAuth(),
		api.NewBrowse(),
		api.NewTasks(),
		api.NewSettings(),
		api.NewMaintenance(),
		api.NewSync(),
		api.NewSaucenao(),
		api.NewHistory(),
		api.NewBrowseHistory(),
		api.NewLibrary(),
		api.NewApp(),
		api.NewUpdate(),
	)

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
