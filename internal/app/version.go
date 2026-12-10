package app

import (
	"strings"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/update"
)

// ResolveVersion 返回应用版本，与更新检查使用同一来源：
// ldflags 注入的 update.Version 优先，否则取 MyGo 打包版本
// （mygo.config.ts 的 version），都没有时为 "dev"。
func ResolveVersion() string {
	if version := strings.TrimSpace(update.Version); version != "" && version != "dev" {
		return version
	}
	if version := mygo.App.Version(); version != "" {
		return version
	}
	return "dev"
}
