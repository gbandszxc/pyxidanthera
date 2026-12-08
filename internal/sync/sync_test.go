package sync

import (
	json "encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

func TestNormalizeScopes(t *testing.T) {
	scopes, err := NormalizeScopes([]string{"history", "auth", "saucenao", "history"})
	if err != nil {
		t.Fatalf("归一化失败: %v", err)
	}
	want := []Scope{ScopeHistory, ScopeAuth, ScopeSaucenaoKey}
	if !slices.Equal(scopes, want) {
		t.Fatalf("scopes = %v, want %v", scopes, want)
	}

	// 单项、trim、重复项仍非空
	for _, raw := range [][]string{{"history"}, {" saucenao "}, {"auth", "auth"}} {
		if _, err := NormalizeScopes(raw); err != nil {
			t.Fatalf("%v 不应失败: %v", raw, err)
		}
	}
	if scopes, err := NormalizeScopes([]string{"auth", "auth"}); err != nil || !slices.Equal(scopes, []Scope{ScopeAuth}) {
		t.Fatalf("重复 auth 归一化 = %v, %v", scopes, err)
	}

	for _, raw := range [][]string{nil, {}, {"cookies"}, {""}, {"saucenaoo"}} {
		if _, err := NormalizeScopes(raw); err == nil || err.Code != CodeNoScope {
			t.Fatalf("%v 应返回 sync_no_scope，实际 %v", raw, err)
		}
	}
}

func TestErrorPayloadShape(t *testing.T) {
	notFound := errNotFound()
	var payload map[string]any
	if err := json.Unmarshal([]byte(notFound.Error()), &payload); err != nil {
		t.Fatalf("错误载荷不是 JSON: %v（原文 %s）", err, notFound.Error())
	}
	if payload["code"] != "sync_not_found" {
		t.Fatalf("code = %v", payload["code"])
	}
	message, _ := payload["message"].(string)
	if !strings.Contains(message, "同步包") {
		t.Fatalf("message = %q 不含「同步包」", message)
	}

	httpErr := errHTTPStatus(500)
	if httpErr.Code != CodeHTTPError || !strings.Contains(httpErr.Message, "500") {
		t.Fatalf("HTTP 错误 = %+v", httpErr)
	}

	// 凭据相关错误码 / field 必须与前端字段停靠约定一致。
	auth := errAuthFailed()
	if auth.Code != CodeAuthFailed || auth.Field == nil || *auth.Field != "webdav_password" {
		t.Fatalf("认证错误 = %+v", auth)
	}
	decrypt := errDecryptFailed()
	if decrypt.Field == nil || *decrypt.Field != "sync_passphrase" {
		t.Fatalf("解密错误 field = %+v", decrypt.Field)
	}
}
