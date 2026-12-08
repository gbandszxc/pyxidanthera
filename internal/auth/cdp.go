// cdp.go 是 Chrome DevTools Protocol 的极简 WebSocket 客户端，语义对齐
// Rust `auth/cdp.rs`（tokio-tungstenite）：
//
//   - 自增 id 发 `{"id":N,"method":...,"params":...}`，循环读 Text 帧直到
//     id 匹配（事件通知帧无 id，直接跳过）；
//   - 应答含 error 字段 → 只返回数字错误码，绝不回显浏览器返回的 message/data
//     （其中可能含凭据）；
//   - 单次调用 10s、握手 3s；调用方串行调用，无并发读取。
package auth

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

// 以下时序在生产即常量；声明为变量供离线测试缩短（不并发修改）。
var (
	cdpConnectTimeout = 3 * time.Second
	cdpCallTimeout    = 10 * time.Second
	cdpPollRounds     = 50
	cdpPollInterval   = 100 * time.Millisecond
	cdpPollTimeout    = 300 * time.Millisecond
)

// cdpReadLimit 放宽 WebSocket 单帧上限：Storage.getCookies 的全量快照可达数十 KB。
const cdpReadLimit = 1 << 20

// cdpClient 是浏览器级 CDP WebSocket 客户端（连 /json/version 的 webSocketDebuggerUrl）。
type cdpClient struct {
	conn   *websocket.Conn
	nextID uint64
}

// cdpNoProxyClient 显式不走系统代理：本机调试端口必须回环直连（对齐 Rust `.no_proxy()`）。
func cdpNoProxyClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil}}
}

// dialCDP 连接 ws://127.0.0.1:{port}/devtools/browser/{id}，握手超时 3s。
func dialCDP(ctx context.Context, wsURL string) (*cdpClient, error) {
	dialCtx, cancel := context.WithTimeout(ctx, cdpConnectTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{HTTPClient: cdpNoProxyClient()})
	if err != nil {
		if errors.Is(dialCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("连接 CDP 超时（%ds）", int(cdpConnectTimeout/time.Second))
		}
		return nil, fmt.Errorf("连接 CDP 失败: %w", err)
	}
	conn.SetReadLimit(cdpReadLimit)
	return &cdpClient{conn: conn}, nil
}

// cdpResponse 是 CDP 应答帧；事件帧没有 id，Result 与 Error 都可能缺省。
type cdpResponse struct {
	ID     *uint64        `json:"id"`
	Result jsontext.Value `json:"result"`
	Error  *cdpError      `json:"error"`
}

type cdpError struct {
	// Code 用指针区分「错误帧没有 code」与合法数字 0。
	Code *int64 `json:"code"`
}

// call 调用 CDP 方法并返回 result 原文；params 为 nil 时省略 params 字段。
func (c *cdpClient) call(ctx context.Context, method string, params any) (jsontext.Value, error) {
	callCtx, cancel := context.WithTimeout(ctx, cdpCallTimeout)
	defer cancel()
	result, err := c.callWith(callCtx, method, params)
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("CDP %s 请求超时（%ds）", method, int(cdpCallTimeout/time.Second))
		}
		return nil, err
	}
	return result, nil
}

func (c *cdpClient) callWith(ctx context.Context, method string, params any) (jsontext.Value, error) {
	c.nextID++
	id := c.nextID
	request := struct {
		ID     uint64 `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{ID: id, Method: method, Params: params}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("序列化 CDP 请求失败: %w", err)
	}
	if err := c.conn.Write(ctx, websocket.MessageText, payload); err != nil {
		return nil, fmt.Errorf("发送 CDP 请求失败: %w", err)
	}

	for {
		messageType, data, err := c.conn.Read(ctx)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("读取 CDP 应答失败: %w", err)
		}
		// 与 Rust 一致：只处理 Text；Pong / Binary 与本协议无关。
		if messageType != websocket.MessageText {
			continue
		}
		var message cdpResponse
		if err := json.Unmarshal(data, &message); err != nil {
			return nil, fmt.Errorf("CDP 应答不是有效 JSON: %w", err)
		}
		// 事件通知帧（无 id 或 id 不匹配）跳过。
		if message.ID == nil || *message.ID != id {
			continue
		}
		if message.Error != nil {
			code := "None"
			if message.Error.Code != nil {
				code = strconv.FormatInt(*message.Error.Code, 10)
			}
			// 只报方法与数字错误码；浏览器 error.message 可能回显参数原文。
			return nil, fmt.Errorf("CDP %s 失败（错误代码 %s）", method, code)
		}
		return message.Result, nil
	}
}

// callInto 调用 CDP 方法并把 result 解码到 out；解码失败不包含响应原文。
func (c *cdpClient) callInto(ctx context.Context, method string, params, out any) error {
	result, err := c.call(ctx, method, params)
	if err != nil {
		return err
	}
	if len(result) == 0 {
		return nil
	}
	if err := json.Unmarshal(result, out); err != nil {
		return fmt.Errorf("解析 CDP %s 应答失败: %w", method, err)
	}
	return nil
}

// close 发送 Browser.close（失败静默，由调用方兜底 kill），再关 WebSocket
// （最多 3s，超时强制关闭）。
func (c *cdpClient) close() {
	closeCtx, cancel := context.WithTimeout(context.Background(), cdpCallTimeout)
	_, _ = c.call(closeCtx, "Browser.close", nil)
	cancel()

	done := make(chan struct{})
	go func() {
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(cdpConnectTimeout):
		_ = c.conn.CloseNow()
	}
}

// waitForCDP 轮询 http://127.0.0.1:{port}/json/version 取 webSocketDebuggerUrl。
// 50 次 × 100ms，单次 HTTP 300ms 超时；客户端显式不走代理。
func waitForCDP(ctx context.Context, port int) (string, error) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	client := &http.Client{
		Timeout:   cdpPollTimeout,
		Transport: &http.Transport{Proxy: nil},
	}
	for range cdpPollRounds {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		resp, err := client.Get(endpoint)
		if err == nil {
			var body jsontext.Value
			readErr := json.UnmarshalRead(resp.Body, &body)
			_ = resp.Body.Close()
			if readErr == nil {
				var version struct {
					WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
				}
				if json.Unmarshal(body, &version) == nil && version.WebSocketDebuggerURL != "" {
					return version.WebSocketDebuggerURL, nil
				}
			}
		}
		timer := time.NewTimer(cdpPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	return "", errors.New("浏览器调试端口启动失败")
}
