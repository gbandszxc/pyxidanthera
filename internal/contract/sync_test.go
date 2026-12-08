package contract

import (
	json "encoding/json/v2"
	"testing"
)

// Rust 的 SyncConfigOverride 用 serde alias 同时接受 snake_case 与 camelCase；
// 当前前端封装仍发送 camelCase，因此两种键名都必须能解码。
func TestSyncConfigOverrideAcceptsBothKeyStyles(t *testing.T) {
	check := func(t *testing.T, raw string, wantURL, wantUser, wantPassword, wantPassphrase string) {
		t.Helper()
		var decoded SyncConfigOverride
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("解析失败: %v（raw=%s）", err, raw)
		}
		if decoded.WebdavURL == nil || *decoded.WebdavURL != wantURL {
			t.Fatalf("webdav_url = %v", decoded.WebdavURL)
		}
		if decoded.WebdavUsername == nil || *decoded.WebdavUsername != wantUser {
			t.Fatalf("webdav_username = %v", decoded.WebdavUsername)
		}
		if decoded.WebdavPassword == nil || *decoded.WebdavPassword != wantPassword {
			t.Fatalf("webdav_password = %v", decoded.WebdavPassword)
		}
		if decoded.SyncPassphrase == nil || *decoded.SyncPassphrase != wantPassphrase {
			t.Fatalf("sync_passphrase = %v", decoded.SyncPassphrase)
		}
	}

	t.Run("snake_case", func(t *testing.T) {
		check(t, `{"webdav_url":"https://dav.example.com","webdav_username":"u","webdav_password":"p","sync_passphrase":"s"}`, "https://dav.example.com", "u", "p", "s")
	})
	t.Run("camelCase", func(t *testing.T) {
		check(t, `{"webdavUrl":"https://dav.example.com","webdavUsername":"u","webdavPassword":"p","syncPassphrase":"s"}`, "https://dav.example.com", "u", "p", "s")
	})

	// 缺省字段保持 nil（= 读取已保存值 / 凭据库）。
	var empty SyncConfigOverride
	if err := json.Unmarshal([]byte(`{}`), &empty); err != nil {
		t.Fatalf("空对象解析失败: %v", err)
	}
	if empty.WebdavURL != nil || empty.WebdavUsername != nil || empty.WebdavPassword != nil || empty.SyncPassphrase != nil {
		t.Fatalf("空对象字段应全为 nil: %+v", empty)
	}
}
