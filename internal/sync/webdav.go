// webdav.go 迁移自 Rust `sync/webdav.rs`：WebDAV 最小客户端（MKCOL 建目录 +
// PUT 上传 + GET 下载 + HEAD 备份探测）。
//
// 独立 HTTP 客户端，**不使用指纹伪装**（Rust 的 wreq 也显式关掉了 emulation）：
//   - 总超时 30s，重定向不跟随
//   - 默认跟随系统代理（MyGo netproxy，含 PAC）；连接 / 超时类错误用直连重试一次
//   - Basic Auth 由 username + password 构造；两者都不进 URL、不进日志
//
// MKCOL 显式 ContentLength=0，避免 chunked 编码（部分 WebDAV 服务会拒绝）。
// 下载上限 8 MiB；GET 先看 Content-Length，再流式读取兜底。

package sync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"

	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// RequestTimeout 是单次请求总超时。
const RequestTimeout = 30 * time.Second

// DownloadLimitBytes 是下载响应体上限 = 8 MiB。
const DownloadLimitBytes int64 = 8 * 1024 * 1024

// userAgent 是同步客户端 UA（无浏览器指纹伪装）。
const userAgent = "pyxidanthera-sync/1"

// webDavEndpoint 是已校验的远端端点：目录地址 + 固定文件名 + Basic Auth 凭据。
type webDavEndpoint struct {
	// baseURL 是目录地址（已去尾斜杠）。
	baseURL string
	// fileURL 是 `${baseURL}/pyxidanthera-sync.bin`。
	fileURL string
	// username 为空表示匿名，不发 Authorization。
	username string
	// password 仅用于 Basic Auth，绝不进 URL / 日志。
	password string
}

// newWebDavEndpoint 构造端点；地址非法 → `sync_url_invalid`。
func newWebDavEndpoint(baseURL, username, password string) (webDavEndpoint, *ipcerr.Error) {
	base, err := normalizeBaseURL(baseURL)
	if err != nil {
		return webDavEndpoint{}, err
	}
	return webDavEndpoint{
		baseURL:  base,
		fileURL:  base + "/" + RemoteFileName,
		username: username,
		password: password,
	}, nil
}

// normalizeBaseURL 校验并归一化 WebDAV 目录地址（去尾斜杠；只允许 http/https，
// 无查询 / 片段 / 内嵌凭据）。
func normalizeBaseURL(raw string) (string, *ipcerr.Error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", errURLInvalid()
	}
	valid := parsed.Hostname() != "" &&
		parsed.User == nil &&
		parsed.RawQuery == "" && !parsed.ForceQuery &&
		!strings.Contains(trimmed, "#")
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		valid = false
	}
	if !valid {
		return "", errURLInvalid()
	}
	// 与 Rust 一致：返回原始（trim 后）字符串，不做 URL 规范化重写。
	return trimmed, nil
}

// newRequest 构造带 UA 与 Basic Auth 的请求；凭据只进 Authorization 头。
func (e *webDavEndpoint) newRequest(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if e.username != "" {
		req.SetBasicAuth(e.username, e.password)
	}
	return req, nil
}

// buildClient 构造同步专用客户端；direct=true 时强制直连（代理重试用）。
func buildClient(direct bool) (*http.Client, error) {
	transport := netproxy.Transport().Clone()
	if direct {
		transport.Proxy = nil
	}
	return &http.Client{
		Transport: transport,
		Timeout:   RequestTimeout,
		// 与 Rust 一致：不跟随重定向（WebDAV 的 301/302 由状态映射表定性）。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// webdavClient 持有客户端工厂，测试可注入代理失败 / 直连成功的假工厂。
type webdavClient struct {
	newClient func(direct bool) (*http.Client, error)
}

// newWebdavClient 返回使用系统代理 + 直连回退的默认客户端。
func newWebdavClient() *webdavClient {
	return &webdavClient{newClient: buildClient}
}

// client 构造客户端；失败按内部错误返回（不泄漏配置）。
func (w *webdavClient) client(direct bool) (*http.Client, *ipcerr.Error) {
	client, err := w.newClient(direct)
	if err != nil {
		return nil, errInternal("创建同步 HTTP 客户端失败")
	}
	return client, nil
}

// mapSendError 把网络层错误映射为 `sync_network_error`（文案不含 URL / 凭据）。
func mapSendError(err error) *ipcerr.Error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errNetwork("连接 WebDAV 服务超时")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errNetwork("连接 WebDAV 服务超时")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return errNetwork("无法连接 WebDAV 服务")
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return errNetwork("无法连接 WebDAV 服务")
	}
	return errNetwork("WebDAV 请求失败")
}

// checkMKCOLStatus 判定 MKCOL 状态码：认证失败 / 明确的失败状态 / 可继续。
func checkMKCOLStatus(status int) (int, *ipcerr.Error) {
	switch status {
	// 已存在、已创建、无内容、重定向、不支持 MKCOL、父目录缺失：都继续往下
	// 走，最终由 PUT 的成功与否定性（409 会在 PUT 报错）。
	case 200, 201, 204, 301, 302, 405, 409:
		return status, nil
	case 401, 403:
		return 0, errAuthFailed()
	default:
		return 0, errHTTPStatus(status)
	}
}

// checkPUTStatus 判定 PUT 状态码。
func checkPUTStatus(status int) (int, *ipcerr.Error) {
	switch status {
	case 200, 201, 204:
		return status, nil
	case 401, 403:
		return 0, errAuthFailed()
	default:
		return 0, errHTTPStatus(status)
	}
}

// checkGETStatus 判定 GET 状态码。
func checkGETStatus(status int) *ipcerr.Error {
	if status >= 200 && status < 300 {
		return nil
	}
	switch status {
	case 404:
		return errNotFound()
	case 401, 403:
		return errAuthFailed()
	default:
		return errHTTPStatus(status)
	}
}

// lastModified 从响应头提取 `Last-Modified` 原文（HTTP 日期，前端可用 Date 解析）。
func lastModified(resp *http.Response) *string {
	values := resp.Header.Values("Last-Modified")
	if len(values) == 0 {
		return nil
	}
	value := values[0]
	return &value
}

// mkcolOnce 建目录（单次尝试）。
func (w *webdavClient) mkcolOnce(ctx context.Context, client *http.Client, endpoint webDavEndpoint) (uint16, *ipcerr.Error) {
	req, err := endpoint.newRequest(ctx, "MKCOL", endpoint.baseURL, nil)
	if err != nil {
		return 0, errInternal("创建同步请求失败")
	}
	// 必须显式给空 body 且长度为 0：否则部分 WebDAV 服务收到 chunked 会拒绝。
	// Go 的 Transport 对非 GET/HEAD 的自定义方法只在 Body 非 nil 且
	// TransferEncoding 为 identity 时才写 Content-Length: 0，因此显式设置
	// NoBody + identity（线上不会出现 Transfer-Encoding 头）。
	req.Body = http.NoBody
	req.ContentLength = 0
	req.TransferEncoding = []string{"identity"}
	resp, err := client.Do(req)
	if err != nil {
		return 0, mapSendError(err)
	}
	defer resp.Body.Close()
	status, e := checkMKCOLStatus(resp.StatusCode)
	return uint16(status), e
}

// putOnce 上传（单次尝试）。
func (w *webdavClient) putOnce(ctx context.Context, client *http.Client, endpoint webDavEndpoint, payload []byte) (uint16, *ipcerr.Error) {
	req, err := endpoint.newRequest(ctx, http.MethodPut, endpoint.fileURL, bytes.NewReader(payload))
	if err != nil {
		return 0, errInternal("创建同步请求失败")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, mapSendError(err)
	}
	defer resp.Body.Close()
	status, e := checkPUTStatus(resp.StatusCode)
	return uint16(status), e
}

// getOnce 下载（单次尝试，带 8 MiB 上限）。
func (w *webdavClient) getOnce(ctx context.Context, client *http.Client, endpoint webDavEndpoint) ([]byte, *ipcerr.Error) {
	req, err := endpoint.newRequest(ctx, http.MethodGet, endpoint.fileURL, nil)
	if err != nil {
		return nil, errInternal("创建同步请求失败")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, mapSendError(err)
	}
	defer resp.Body.Close()
	if e := checkGETStatus(resp.StatusCode); e != nil {
		return nil, e
	}
	if resp.ContentLength > DownloadLimitBytes {
		return nil, errOversize(DownloadLimitBytes)
	}
	// 流式读取并逐块计长：即使服务端谎报 / 省略 Content-Length，也不会把
	// 超大响应整个读进内存（超限立刻中止）。
	out := make([]byte, 0, initialReadCapacity(resp.ContentLength))
	limited := io.LimitReader(resp.Body, DownloadLimitBytes+1)
	chunk := make([]byte, 32*1024)
	for {
		n, readErr := limited.Read(chunk)
		if n > 0 {
			out = append(out, chunk[:n]...)
			if int64(len(out)) > DownloadLimitBytes {
				return nil, errOversize(DownloadLimitBytes)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, mapSendError(readErr)
		}
	}
	return out, nil
}

// initialReadCapacity 按 Content-Length 预分配（未知长度不预分配）。
func initialReadCapacity(contentLength int64) int {
	if contentLength <= 0 || contentLength > DownloadLimitBytes {
		return 0
	}
	return int(contentLength)
}

// headOnce 探测（单次尝试）：2xx → 备份时间，404 → 无备份，其余按状态码定性。
func (w *webdavClient) headOnce(ctx context.Context, client *http.Client, endpoint webDavEndpoint) (*string, *ipcerr.Error) {
	req, err := endpoint.newRequest(ctx, http.MethodHead, endpoint.fileURL, nil)
	if err != nil {
		return nil, errInternal("创建同步请求失败")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, mapSendError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return lastModified(resp), nil
	}
	switch resp.StatusCode {
	case 404:
		return nil, nil
	case 401, 403:
		return nil, errAuthFailed()
	default:
		return nil, errHTTPStatus(resp.StatusCode)
	}
}

// getHeadersOnce 是 HEAD 兜底（只取响应头，不读 body——丢弃响应即中断传输）：
// 极少数 WebDAV 服务不支持 HEAD（405 / 501）时用。
func (w *webdavClient) getHeadersOnce(ctx context.Context, client *http.Client, endpoint webDavEndpoint) (*string, *ipcerr.Error) {
	req, err := endpoint.newRequest(ctx, http.MethodGet, endpoint.fileURL, nil)
	if err != nil {
		return nil, errInternal("创建同步请求失败")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, mapSendError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return lastModified(resp), nil
	}
	switch resp.StatusCode {
	case 404:
		return nil, nil
	case 401, 403:
		return nil, errAuthFailed()
	default:
		return nil, errHTTPStatus(resp.StatusCode)
	}
}

// probeWith 探测远端是否有同步包（单客户端尝试）：HEAD 优先，
// HTTP 层报错回退 GET 取头。
func (w *webdavClient) probeWith(ctx context.Context, client *http.Client, endpoint webDavEndpoint) (*string, *ipcerr.Error) {
	backupTime, err := w.headOnce(ctx, client, endpoint)
	if err != nil && err.Code == CodeHTTPError {
		return w.getHeadersOnce(ctx, client, endpoint)
	}
	return backupTime, err
}

// TestConnection 建目录（已存在也算通），返回实际 MKCOL 状态码。
func (w *webdavClient) TestConnection(ctx context.Context, endpoint webDavEndpoint) (uint16, *ipcerr.Error) {
	client, e := w.client(false)
	if e != nil {
		return 0, e
	}
	status, e := w.mkcolOnce(ctx, client, endpoint)
	if e != nil && e.Code == CodeNetworkError {
		direct, directErr := w.client(true)
		if directErr != nil {
			return 0, directErr
		}
		return w.mkcolOnce(ctx, direct, endpoint)
	}
	return status, e
}

// ProbeBackup 探测远端是否有同步包：2xx → 备份时间，404 → 无备份，
// 其余错误（认证 / 状态码 / 网络）原样上抛。
func (w *webdavClient) ProbeBackup(ctx context.Context, endpoint webDavEndpoint) (*string, *ipcerr.Error) {
	client, e := w.client(false)
	if e != nil {
		return nil, e
	}
	backupTime, e := w.probeWith(ctx, client, endpoint)
	if e != nil && e.Code == CodeNetworkError {
		direct, directErr := w.client(true)
		if directErr != nil {
			return nil, directErr
		}
		return w.probeWith(ctx, direct, endpoint)
	}
	return backupTime, e
}

// Upload 先 MKCOL 再 PUT，返回 PUT 的状态码。
func (w *webdavClient) Upload(ctx context.Context, endpoint webDavEndpoint, payload []byte) (uint16, *ipcerr.Error) {
	client, e := w.client(false)
	if e != nil {
		return 0, e
	}
	if _, e = w.mkcolOnce(ctx, client, endpoint); e != nil {
		if e.Code != CodeNetworkError {
			// MKCOL 失败（认证 / HTTP 状态）直接返回，不写数据。
			return 0, e
		}
		// 代理链路失败：直连重试一次（仅一次，避免重复写）。
		direct, directErr := w.client(true)
		if directErr != nil {
			return 0, directErr
		}
		if _, e = w.mkcolOnce(ctx, direct, endpoint); e != nil {
			return 0, e
		}
		return w.putOnce(ctx, direct, endpoint, payload)
	}
	status, e := w.putOnce(ctx, client, endpoint, payload)
	if e != nil && e.Code == CodeNetworkError {
		direct, directErr := w.client(true)
		if directErr != nil {
			return 0, directErr
		}
		return w.putOnce(ctx, direct, endpoint, payload)
	}
	return status, e
}

// Download 下载远端包（读取上限 8 MiB）。
func (w *webdavClient) Download(ctx context.Context, endpoint webDavEndpoint) ([]byte, *ipcerr.Error) {
	client, e := w.client(false)
	if e != nil {
		return nil, e
	}
	payload, e := w.getOnce(ctx, client, endpoint)
	if e != nil && e.Code == CodeNetworkError {
		direct, directErr := w.client(true)
		if directErr != nil {
			return nil, directErr
		}
		return w.getOnce(ctx, direct, endpoint)
	}
	return payload, e
}
