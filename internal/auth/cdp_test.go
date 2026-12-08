package auth

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestCDPErrorDoesNotExposeBrowserMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("websocket.Accept: %v", err)
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Errorf("读取请求: %v", err)
			return
		}
		var request struct {
			ID uint64 `json:"id"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			t.Errorf("解析请求: %v", err)
			return
		}
		response, _ := json.Marshal(map[string]any{
			"id":    request.ID,
			"error": map[string]any{"code": -32602, "message": "PHPSESSID=secret-test-value"},
		})
		_ = conn.Write(ctx, websocket.MessageText, response)
		_, _, _ = conn.Read(ctx) // 等客户端关连接
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/browser/x"
	client, err := dialCDP(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("dialCDP: %v", err)
	}
	_, callErr := client.call(context.Background(), "Storage.setCookies", map[string]any{"cookies": []any{}})
	if callErr == nil {
		t.Fatal("CDP 错误帧应返回错误")
	}
	message := callErr.Error()
	if !strings.Contains(message, "-32602") {
		t.Fatalf("错误应包含数字错误码: %q", message)
	}
	if strings.Contains(message, "secret-test-value") || strings.Contains(message, "PHPSESSID") {
		t.Fatalf("错误泄露浏览器 message: %q", message)
	}
	client.close()
}

func TestCDPCallTimeoutIsBounded(t *testing.T) {
	oldTimeout := cdpCallTimeout
	cdpCallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { cdpCallTimeout = oldTimeout })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, _ = conn.Read(ctx)
		// 静默不回帧，客户端必须自行超时。
		<-ctx.Done()
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/browser/x"
	client, err := dialCDP(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("dialCDP: %v", err)
	}
	start := time.Now()
	_, callErr := client.call(context.Background(), "Target.getTargets", nil)
	elapsed := time.Since(start)
	if callErr == nil || !strings.Contains(callErr.Error(), "请求超时") {
		t.Fatalf("静默浏览器应超时: %v", callErr)
	}
	if elapsed > time.Second {
		t.Fatalf("调用耗时 %v，未按 cdpCallTimeout 收敛", elapsed)
	}
	client.close()
}
