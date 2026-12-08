package sync

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestURLValidationAndFilePath(t *testing.T) {
	endpoint, err := newWebDavEndpoint(
		" https://dav.example.com/remote.php/dav/files/u/ ",
		"alice",
		"pw",
	)
	if err != nil {
		t.Fatalf("合法地址构造失败: %v", err)
	}
	if endpoint.baseURL != "https://dav.example.com/remote.php/dav/files/u" {
		t.Fatalf("baseURL = %q", endpoint.baseURL)
	}
	wantFile := "https://dav.example.com/remote.php/dav/files/u/" + RemoteFileName
	if endpoint.fileURL != wantFile {
		t.Fatalf("fileURL = %q, want %q", endpoint.fileURL, wantFile)
	}

	for _, bad := range []string{
		"",
		"ftp://dav.example.com/x",
		"dav.example.com/x",
		"https://dav.example.com/x?a=1",
		"https://dav.example.com/x#frag",
		"https://user:pw@dav.example.com/x",
		"https://dav.example.com/x?",
	} {
		if _, err := newWebDavEndpoint(bad, "u", "p"); err == nil || err.Code != CodeURLInvalid {
			t.Fatalf("%q 应返回 sync_url_invalid，实际 %v", bad, err)
		}
	}
	// 大写协议按 url 解析语义仍然合法。
	if _, err := newWebDavEndpoint("HTTPS://dav.example.com/dav", "", ""); err != nil {
		t.Fatalf("大写 HTTPS 不应失败: %v", err)
	}
}

func TestStatusMapping(t *testing.T) {
	// MKCOL：已存在 / 不支持 / 重定向 / 父目录缺失都可继续
	for _, status := range []int{200, 201, 204, 301, 302, 405, 409} {
		if got, err := checkMKCOLStatus(status); err != nil || got != status {
			t.Fatalf("MKCOL %d = %d, %v", status, got, err)
		}
	}
	for _, status := range []int{401, 403} {
		if _, err := checkMKCOLStatus(status); err == nil || err.Code != CodeAuthFailed {
			t.Fatalf("MKCOL %d 错误 = %v", status, err)
		}
	}
	if _, err := checkMKCOLStatus(500); err == nil || err.Code != CodeHTTPError || !strings.Contains(err.Message, "500") {
		t.Fatalf("MKCOL 500 错误 = %v", err)
	}

	// PUT
	for _, status := range []int{200, 201, 204} {
		if got, err := checkPUTStatus(status); err != nil || got != status {
			t.Fatalf("PUT %d = %d, %v", status, got, err)
		}
	}
	if _, err := checkPUTStatus(403); err == nil || err.Code != CodeAuthFailed {
		t.Fatalf("PUT 403 错误 = %v", err)
	}
	if _, err := checkPUTStatus(507); err == nil || err.Code != CodeHTTPError {
		t.Fatalf("PUT 507 错误 = %v", err)
	}

	// GET
	if err := checkGETStatus(200); err != nil {
		t.Fatalf("GET 200 = %v", err)
	}
	for status, code := range map[int]string{
		404: CodeNotFound,
		401: CodeAuthFailed,
		403: CodeAuthFailed,
		503: CodeHTTPError,
	} {
		if err := checkGETStatus(status); err == nil || err.Code != code {
			t.Fatalf("GET %d 错误 = %v", status, err)
		}
	}
}

// 本地 TCP mock：校验 MKCOL 空 body 与 Content-Length: 0、PUT/GET 方法行、
// Basic Auth 头；不访问外网。
func TestWireFormatMKCOLPutGET(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	defer listener.Close()

	type captured struct {
		head string
		body []byte
	}
	requests := make(chan captured, 3)
	serverErr := make(chan error, 1)
	getBody := []byte("04\x01\x02\x03\x04remote")

	go func() {
		for range 3 {
			conn, err := listener.Accept()
			if err != nil {
				serverErr <- err
				return
			}
			reader := bufio.NewReader(conn)
			head, body, err := readRawRequest(reader)
			if err != nil {
				_ = conn.Close()
				serverErr <- err
				return
			}
			var response string
			if strings.HasPrefix(head, "GET ") {
				response = "HTTP/1.1 200 OK\r\nContent-Length: 12\r\nConnection: close\r\n\r\n" + string(getBody)
			} else {
				response = "HTTP/1.1 201 Created\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
			}
			_, _ = conn.Write([]byte(response))
			_ = conn.Close()
			requests <- captured{head: head, body: body}
		}
	}()

	endpoint, endpointErr := newWebDavEndpoint("http://"+listener.Addr().String()+"/dav", "alice", "s3cret")
	if endpointErr != nil {
		t.Fatalf("端点构造失败: %v", endpointErr)
	}
	client, clientErr := buildClient(true)
	if clientErr != nil {
		t.Fatalf("客户端构造失败: %v", clientErr)
	}
	dav := newWebdavClient()

	if status, e := dav.mkcolOnce(context.Background(), client, endpoint); e != nil || status != 201 {
		t.Fatalf("MKCOL = %d, %v", status, e)
	}
	payload := []byte("encrypted-package-bytes")
	if status, e := dav.putOnce(context.Background(), client, endpoint, payload); e != nil || status != 201 {
		t.Fatalf("PUT = %d, %v", status, e)
	}
	downloaded, e := dav.getOnce(context.Background(), client, endpoint)
	if e != nil || string(downloaded) != string(getBody) {
		t.Fatalf("GET = %q, %v", downloaded, e)
	}

	for i := range 3 {
		captured := <-requests
		switch i {
		case 0:
			// ① MKCOL 目录：空 body + Content-Length: 0，绝不能是 chunked
			if !strings.HasPrefix(captured.head, "MKCOL /dav HTTP/1.1\r\n") {
				t.Fatalf("MKCOL 方法行 = %q", captured.head)
			}
			lower := strings.ToLower(captured.head)
			if !strings.Contains(lower, "content-length: 0") {
				t.Fatalf("MKCOL 缺少 Content-Length: 0: %q", captured.head)
			}
			if strings.Contains(lower, "transfer-encoding") || len(captured.body) != 0 {
				t.Fatalf("MKCOL 不应有 chunked / body: %q", captured.head)
			}
		case 1:
			// ② PUT 方法行 + 包体
			wantLine := "PUT /dav/" + RemoteFileName + " HTTP/1.1\r\n"
			if !strings.HasPrefix(captured.head, wantLine) {
				t.Fatalf("PUT 方法行 = %q", captured.head)
			}
			if string(captured.body) != string(payload) {
				t.Fatalf("PUT body = %q", captured.body)
			}
			lower := strings.ToLower(captured.head)
			if !strings.Contains(lower, "content-length: "+strconv.Itoa(len(payload))) {
				t.Fatalf("PUT Content-Length 缺失: %q", captured.head)
			}
			if strings.Contains(lower, "transfer-encoding") {
				t.Fatalf("PUT 不应 chunked: %q", captured.head)
			}
		case 2:
			// ③ GET 方法行
			wantLine := "GET /dav/" + RemoteFileName + " HTTP/1.1\r\n"
			if !strings.HasPrefix(captured.head, wantLine) {
				t.Fatalf("GET 方法行 = %q", captured.head)
			}
		}
		// 三个请求都带 Basic Auth，且头部不出现明文密码
		expected := strings.ToLower("authorization: basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cret")))
		lower := strings.ToLower(captured.head)
		if !strings.Contains(lower, expected) {
			t.Fatalf("缺少 Basic Auth: %q", captured.head)
		}
		if strings.Contains(lower, "s3cret") {
			t.Fatalf("凭据原文出现在请求头: %q", captured.head)
		}
	}

	select {
	case err := <-serverErr:
		t.Fatalf("mock 服务错误: %v", err)
	default:
	}
}

// readRawRequest 读一个 HTTP/1.1 请求（头部 + 按 Content-Length 读满 body）。
func readRawRequest(reader *bufio.Reader) (string, []byte, error) {
	var builder strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		builder.WriteString(line)
		if line == "\r\n" {
			break
		}
	}
	head := builder.String()
	contentLength := 0
	for _, line := range strings.Split(head, "\r\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "content-length") {
			continue
		}
		length, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return "", nil, err
		}
		contentLength = length
	}
	body := make([]byte, contentLength)
	if contentLength > 0 {
		if _, err := io.ReadFull(reader, body); err != nil {
			return "", nil, err
		}
	}
	return head, body, nil
}

// 下载超过 8 MiB 上限：按 Content-Length 提前拒绝，不读 body。
func TestDownloadRejectsOversizedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(DownloadLimitBytes+1, 10))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	endpoint, endpointErr := newWebDavEndpoint(server.URL+"/dav", "", "")
	if endpointErr != nil {
		t.Fatalf("端点构造失败: %v", endpointErr)
	}
	client, clientErr := buildClient(true)
	if clientErr != nil {
		t.Fatalf("客户端构造失败: %v", clientErr)
	}
	dav := newWebdavClient()
	_, err := dav.getOnce(context.Background(), client, endpoint)
	mustCode(t, err, CodeOversize)
}

// 备份探测：HEAD 200 带 Last-Modified → 有备份；404 → 无备份；
// HEAD 405（不支持）→ 回退 GET 取响应头。
func TestProbeBackupStates(t *testing.T) {
	const lastModifiedLine = "Tue, 03 Nov 2026 10:00:00 GMT"

	t.Run("HEAD 200", func(t *testing.T) {
		var mu sync.Mutex
		var method string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			method = r.Method
			mu.Unlock()
			w.Header().Set("Last-Modified", lastModifiedLine)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		endpoint, _ := newWebDavEndpoint(server.URL+"/dav", "", "")
		dav := newWebdavClient()
		found, err := dav.ProbeBackup(context.Background(), endpoint)
		mu.Lock()
		observed := method
		mu.Unlock()
		if err != nil || found == nil || *found != lastModifiedLine || observed != http.MethodHead {
			t.Fatalf("探测 = %v, %v, method=%s", found, err, observed)
		}
	})

	t.Run("HEAD 404", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()
		endpoint, _ := newWebDavEndpoint(server.URL+"/dav", "", "")
		dav := newWebdavClient()
		found, err := dav.ProbeBackup(context.Background(), endpoint)
		if err != nil || found != nil {
			t.Fatalf("探测 = %v, %v", found, err)
		}
	})

	t.Run("HEAD 405 回退 GET", func(t *testing.T) {
		var mu sync.Mutex
		var methods []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			methods = append(methods, r.Method)
			mu.Unlock()
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Last-Modified", lastModifiedLine)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		endpoint, _ := newWebDavEndpoint(server.URL+"/dav", "", "")
		dav := newWebdavClient()
		found, err := dav.ProbeBackup(context.Background(), endpoint)
		if err != nil || found == nil || *found != lastModifiedLine {
			t.Fatalf("探测 = %v, %v", found, err)
		}
		mu.Lock()
		observed := append([]string(nil), methods...)
		mu.Unlock()
		if len(observed) != 2 || observed[0] != http.MethodHead || observed[1] != http.MethodGet {
			t.Fatalf("方法序列 = %v", observed)
		}
	})

	t.Run("HEAD 401 不回退", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()
		endpoint, _ := newWebDavEndpoint(server.URL+"/dav", "", "")
		dav := newWebdavClient()
		found, err := dav.ProbeBackup(context.Background(), endpoint)
		mustCode(t, err, CodeAuthFailed)
		if found != nil || calls.Load() != 1 {
			t.Fatalf("found=%v calls=%d", found, calls.Load())
		}
	})
}

// 代理链路失败（网络层错误）→ 直连重试一次，且只写一次数据。
func TestUploadFallsBackToDirectOnProxyFailure(t *testing.T) {
	var mkcolCount, putCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "MKCOL" && r.URL.Path == "/dav":
			mkcolCount.Add(1)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && r.URL.Path == "/dav/"+RemoteFileName:
			putCount.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	direct, directErr := buildClient(true)
	if directErr != nil {
		t.Fatalf("直连客户端构造失败: %v", directErr)
	}
	proxyFailure := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("proxy unreachable")}
	})
	dav := &webdavClient{newClient: func(isDirect bool) (*http.Client, error) {
		if isDirect {
			return direct, nil
		}
		return &http.Client{Transport: proxyFailure, Timeout: RequestTimeout}, nil
	}}

	endpoint, _ := newWebDavEndpoint(server.URL+"/dav", "", "")
	if status, err := dav.Upload(context.Background(), endpoint, []byte("pkg")); err != nil || status != http.StatusCreated {
		t.Fatalf("上传 = %d, %v", status, err)
	}
	if mkcolCount.Load() != 1 || putCount.Load() != 1 {
		t.Fatalf("mkcol=%d put=%d，直连应只建目录并写一次", mkcolCount.Load(), putCount.Load())
	}
}

// roundTripFunc 把函数适配成 http.RoundTripper。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// ensure ipcerr 导入在断言失败时给出可读类型（编译期保证）。
