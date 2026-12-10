package app

// menuText 是随界面语言变化的菜单与更新对话框文案。
type menuText struct {
	settings        string
	checkUpdate     string
	quit            string
	edit            string
	updateTitle     string
	updateLatest    string
	updateAvailable string
	updateFailed    string
}

// menuTextFor 返回指定语言的文案；未知语言回落中文。
func menuTextFor(language string) menuText {
	switch language {
	case "en-US":
		return menuText{
			settings:        "Settings…",
			checkUpdate:     "Check for Updates…",
			quit:            "Quit Pyxidanthera",
			edit:            "Edit",
			updateTitle:     "Check for Updates",
			updateLatest:    "Pyxidanthera %s is up to date.",
			updateAvailable: "Version %s is available (current %s). You can update from the account menu.",
			updateFailed:    "Could not check for updates: %s",
		}
	case "ja-JP":
		return menuText{
			settings:        "設定…",
			checkUpdate:     "アップデートを確認…",
			quit:            "Pyxidanthera を終了",
			edit:            "編集",
			updateTitle:     "アップデートの確認",
			updateLatest:    "Pyxidanthera %s は最新版です。",
			updateAvailable: "バージョン %s が利用可能です（現在 %s）。アカウントメニューから更新できます。",
			updateFailed:    "アップデートを確認できませんでした: %s",
		}
	default:
		return menuText{
			settings:        "设置…",
			checkUpdate:     "检查更新…",
			quit:            "退出 Pyxidanthera",
			edit:            "编辑",
			updateTitle:     "检查更新",
			updateLatest:    "当前已是最新版本（%s）。",
			updateAvailable: "发现新版本 %s（当前 %s），可在账号菜单中更新。",
			updateFailed:    "检查更新失败：%s",
		}
	}
}
