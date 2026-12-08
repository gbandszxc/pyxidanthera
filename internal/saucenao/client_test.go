package saucenao

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPercentEncodeRFC3986Unreserved(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc-_.~123", "abc-_.~123"},
		{"https://example.com/a.jpg?a=1&b=2", "https%3A%2F%2Fexample.com%2Fa.jpg%3Fa%3D1%26b%3D2"},
		{"图", "%E5%9B%BE"},
		{"a b", "a%20b"},
	}
	for _, tc := range cases {
		if got := percentEncode(tc.in); got != tc.want {
			t.Errorf("percentEncode(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeErrorTextStripsQuery(t *testing.T) {
	raw := "error sending request for url (https://saucenao.com/search.php?api_key=SECRET)"
	if got, want := sanitizeErrorText(raw), "error sending request for url (https://saucenao.com/search.php"; got != want {
		t.Errorf("sanitize = %q，期望 %q", got, want)
	}
	if strings.Contains(sanitizeErrorText(raw), "SECRET") {
		t.Error("脱敏文本仍含凭据")
	}
	if got := sanitizeErrorText("operation timed out   "); got != "operation timed out" {
		t.Errorf("无 query 文本 = %q", got)
	}
}

func TestBoundaryUniqueAndShape(t *testing.T) {
	seen := make(map[string]struct{}, 64)
	for range 64 {
		boundary, err := newBoundary()
		if err != nil {
			t.Fatalf("newBoundary: %v", err)
		}
		if !strings.HasPrefix(boundary, "pixivtool") {
			t.Errorf("boundary = %q，缺少前缀", boundary)
		}
		if len(boundary) != len("pixivtool")+32 || len(boundary) > 70 {
			t.Errorf("boundary 长度 = %d（RFC 2046 上限 70）", len(boundary))
		}
		for _, char := range boundary[len("pixivtool"):] {
			if !strings.ContainsRune("0123456789abcdef", char) {
				t.Errorf("boundary = %q，含非小写十六进制字符 %q", boundary, char)
			}
		}
		if _, duplicate := seen[boundary]; duplicate {
			t.Errorf("boundary 重复: %q", boundary)
		}
		seen[boundary] = struct{}{}
	}
}

func TestMultipartBodyShape(t *testing.T) {
	body := buildMultipartBody("upload.png", "image/png", []byte("PNGDATA"), "b1")
	text := string(body)
	if !strings.HasPrefix(text, "--b1\r\n") {
		t.Errorf("开头不是 boundary 分隔行: %q", text)
	}
	if !strings.Contains(text, `Content-Disposition: form-data; name="file"; filename="upload.png"`) {
		t.Errorf("缺少 file 字段头: %q", text)
	}
	if !strings.Contains(text, "Content-Type: image/png") {
		t.Errorf("缺少图片 Content-Type: %q", text)
	}
	if !strings.Contains(text, "PNGDATA") {
		t.Errorf("缺少文件字节: %q", text)
	}
	if !strings.HasSuffix(text, "\r\n--b1--\r\n") {
		t.Errorf("结尾不是结束分隔行: %q", text)
	}
}

func TestPrecheckFileRules(t *testing.T) {
	dir := t.TempDir()

	valid := filepath.Join(dir, "a.PNG")
	if err := os.WriteFile(valid, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ext, err := precheckFile(valid); err != nil || ext != "png" {
		t.Errorf("precheck(valid) = %q/%v，期望 png", ext, err)
	}

	if _, err := precheckFile(filepath.Join(dir, "missing.png")); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("缺失文件错误 = %v", err)
	}
	if _, err := precheckFile(dir); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("目录应按不存在处理，错误 = %v", err)
	}

	txt := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(txt, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := precheckFile(txt); err == nil || !strings.Contains(err.Error(), "不支持的图片格式") {
		t.Errorf("非白名单扩展名错误 = %v", err)
	}

	noExt := filepath.Join(dir, "c")
	if err := os.WriteFile(noExt, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := precheckFile(noExt); err == nil || !strings.Contains(err.Error(), "<无扩展名>") {
		t.Errorf("无扩展名错误 = %v", err)
	}

	big := filepath.Join(dir, "d.png")
	file, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(MaxFileBytes + 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()
	if _, err := precheckFile(big); err == nil || !strings.Contains(err.Error(), "10MB") {
		t.Errorf("超限错误 = %v", err)
	}
}

func TestExtensionOfHiddenAndCase(t *testing.T) {
	cases := []struct{ path, want string }{
		{"photo.JPEG", "jpeg"},
		{".png", ""},
		{".hidden.png", "png"},
		{"noext", ""},
		{"archive.tar.gif", "gif"},
		{filepath.Join("dir", "pic.webp"), "webp"},
	}
	for _, tc := range cases {
		if got := extensionOf(tc.path); got != tc.want {
			t.Errorf("extensionOf(%q) = %q，期望 %q", tc.path, got, tc.want)
		}
	}
}

func TestHistoryLabelRules(t *testing.T) {
	if got := historyLabel("file", filepath.Join("dir", "Some Image.PNG")); got != "Some Image.PNG" {
		t.Errorf("file 标签 = %q", got)
	}
	if got := historyLabel("file", "single.jpg"); got != "single.jpg" {
		t.Errorf("单段路径标签 = %q", got)
	}
	if got := historyLabel("file", "/"); got != "/" {
		t.Errorf("根路径应回退原路径，得到 %q", got)
	}
	url := "https://example.com/a.jpg?x=1"
	if got := historyLabel("url", url); got != url {
		t.Errorf("url 标签 = %q，期望原样 %q", got, url)
	}
}
