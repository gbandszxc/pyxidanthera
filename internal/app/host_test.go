package app

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/imgproxy"
	"github.com/gbandszxc/pyxidanthera/internal/ugoira"
)

func TestInstallRegistersProtocolsAndMenu(t *testing.T) {
	dir := t.TempDir()
	host := New(Config{
		ImageProxy: imgproxy.New(imgproxy.WithDataDir(dir)),
		Ugoira:     ugoira.New(filepath.Join(dir, "cache", "img")),
	})
	schemes := []string{"pixiv-img", "pixiv-avatar", "pixiv-download", "pixiv-ugoira"}
	t.Cleanup(func() {
		for _, scheme := range schemes {
			mygo.Protocol.Unhandle(scheme)
		}
	})
	if err := host.Install(); err != nil {
		t.Fatalf("安装宿主能力失败: %v", err)
	}
	for _, scheme := range schemes {
		if !mygo.Protocol.IsHandled(scheme) {
			t.Fatalf("协议 %s 未注册", scheme)
		}
	}
	menu := mygo.App.Menu()
	if menu == nil {
		t.Fatal("应用菜单未安装")
	}
	for _, id := range []string{"app-settings", "app-check-update", "app-quit"} {
		if menu.ItemByID(id) == nil {
			t.Fatalf("应用菜单缺少 %s", id)
		}
	}
}
