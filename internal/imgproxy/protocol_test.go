package imgproxy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func serveHandler(handler http.Handler, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func TestAvatarHandlerServesCacheFile(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "cache", "avatar.jpg"), []byte("AVATAR"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 缓存目录之外的同名文件绝不能被读到。
	if err := os.WriteFile(filepath.Join(dataDir, "secret.jpg"), []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(WithDataDir(dataDir))
	handler := p.AvatarHandler()

	response := serveHandler(handler, "http://pixiv-avatar.localhost/avatar.jpg")
	if response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q，期望 no-store", got)
	}
	if !bytes.Equal(response.Body.Bytes(), []byte("AVATAR")) {
		t.Errorf("响应体 = %q", response.Body.String())
	}

	// 路径穿越：只取最后一段，不能读到 cache/ 之外的文件。
	for _, target := range []string{
		"http://pixiv-avatar.localhost/../secret.jpg",
		"http://pixiv-avatar.localhost/%2e%2e%2Fsecret.jpg",
		"http://pixiv-avatar.localhost/",
		"http://pixiv-avatar.localhost/missing.jpg",
	} {
		if response := serveHandler(handler, target); response.Code != http.StatusNotFound {
			t.Errorf("%s 状态码 = %d，期望 404", target, response.Code)
		}
	}
}

func TestLocalImageRegistrationFollowsFileIdentity(t *testing.T) {
	dir := t.TempDir()
	proxy := New(WithDataDir(dir))
	handler := proxy.DownloadHandler()
	for _, name := range []string{"普通", "空 格", "x%2Fy", "x#+&"} {
		for _, ext := range []string{".jpg", ".JPEG", ".pNg", ".webp", ".GIF"} {
			path := filepath.Join(dir, name+ext)
			target := "http://pixiv-download.localhost/" + url.PathEscape(path)
			check := func(want int, body string) {
				t.Helper()
				got := serveHandler(handler, target)
				if got.Code != want || got.Body.String() != body || got.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("登记状态错误 %q，期望 %d，收到 %d", name+ext, want, got.Code)
				}
			}
			if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
				t.Fatal(err)
			}
			check(http.StatusNotFound, "")
			proxy.AllowLocalImage(path)
			check(http.StatusOK, "first")
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("second"), 0o600); err != nil {
				t.Fatal(err)
			}
			check(http.StatusNotFound, "")
			proxy.AllowLocalImage(path)
			check(http.StatusOK, "second")
		}
	}
}

func TestDownloadHandlerServesLocalImage(t *testing.T) {
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "封面%25.jpg")
	if err := os.WriteFile(imagePath, []byte("LOCAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	p := New(WithDataDir(dir))
	handler := p.DownloadHandler()
	target := "http://pixiv-download.localhost/" + url.PathEscape(absolute)
	if response := serveHandler(handler, target); response.Code != http.StatusNotFound {
		t.Fatalf("未登记的图片状态码 = %d，期望 404", response.Code)
	}
	p.AllowLocalImage(absolute)

	response := serveHandler(handler, target)
	if response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if !bytes.Equal(response.Body.Bytes(), []byte("LOCAL")) {
		t.Errorf("响应体 = %q", response.Body.String())
	}

	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("TEXT"), 0o644); err != nil {
		t.Fatal(err)
	}
	textTarget := "http://pixiv-download.localhost" + (&url.URL{Path: "/" + filepath.Join(dir, "note.txt")}).EscapedPath()
	if response := serveHandler(handler, textTarget); response.Code != http.StatusForbidden {
		t.Errorf("非图片扩展名状态码 = %d，期望 403", response.Code)
	}
	if response := serveHandler(handler, "http://pixiv-download.localhost/missing.jpg"); response.Code != http.StatusNotFound {
		t.Errorf("缺失文件状态码 = %d，期望 404", response.Code)
	}
	if err := os.Rename(imagePath, filepath.Join(dir, "previous.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePath, []byte("REPLACED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if response := serveHandler(handler, target); response.Code != http.StatusNotFound {
		t.Errorf("替换后的图片应重新登记，状态码 = %d", response.Code)
	}
}
