package imgproxy

import (
	"net/url"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

func TestPercentDecodeRules(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"https%3A%2F%2Fi.pximg.net%2Fa%2Fb.jpg", "https://i.pximg.net/a/b.jpg", true},
		{"https://i.pximg.net/a.jpg", "https://i.pximg.net/a.jpg", true},
		{"%ZZ", "", false},
		{"%2", "", false},
		{"abc%", "", false},
		{"a%20b", "a b", true},
		{"%2F", "/", true},
	}
	for _, tc := range cases {
		got, ok := percentDecode(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("percentDecode(%q) = (%q, %v)，期望 (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestWhitelistAcceptsPximgSubdomains(t *testing.T) {
	for _, raw := range []string{
		"https://i.pximg.net/img-master/img/2024/01/01/00/00/00/1_p0.jpg",
		"https://s.pximg.net/common/images/limit_unknown_360.png",
		"https://embed.pximg.net/a.zip",
		"https://I.PXIMG.NET/a.jpg",     // host 大小写不敏感
		"https://i.pximg.net:443/a.jpg", // 剥端口
	} {
		if !pixiv.IsAllowedPximgURL(raw) {
			t.Errorf("应放行 %q", raw)
		}
	}
}

func TestWhitelistRejectsEverythingElse(t *testing.T) {
	for _, raw := range []string{
		"http://i.pximg.net/a.jpg",                     // 非 https
		"https://pximg.net/a.jpg",                      // 裸域不放行
		"https://i.pximg.net.evil.com/a.jpg",           // 后缀伪装
		"https://evil.com/i.pximg.net/a.jpg",           // 路径伪装
		"https://i.pximg.net@evil.com/a.jpg",           // at 符号诱导
		"https://user@i.pximg.net/a.jpg",               // URL 内凭据
		"https://i.pximg.net:8443/a.jpg",               // 非标准端口
		"https://i%2epximg.net/a.jpg",                  // authority 编码分歧
		"https://i.pximg.net\\@evil.com/a.jpg",         // 反斜杠歧义
		"ftp://i.pximg.net/a.jpg",                      // 其他 scheme
		"https://i.pximg.net/a b.jpg",                  // 空白
		"",                                             // 空
		"https://i.pximg.net/a\x01.jpg",                // 控制字符
		"https://i.pximg.net/\u00e9.jpg",               // 非 ASCII
		"https://pximg.net.evil.com/i.pximg.net/a.jpg", // 双重伪装
	} {
		if pixiv.IsAllowedPximgURL(raw) {
			t.Errorf("应拒绝 %q", raw)
		}
	}
}

func TestPathToPximgURLHandlesEncodedAndRaw(t *testing.T) {
	for _, host := range []string{"i.pximg.net", "a.b.pximg.net", "I.PXIMG.NET:443", "pximg.net", "i.pximg.net.example"} {
		for _, tail := range []string{"/a.jpg", "/img/2026/11/1_p0.png", "/x.jpg?a=1&b=2"} {
			want := "https://" + host + tail
			encoded := url.QueryEscape(want)
			for depth, path := range []string{want, encoded, url.QueryEscape(encoded)} {
				got, ok := pathToPximgURL("/" + path)
				allowed := depth < 2 && host != "pximg.net" && host != "i.pximg.net.example"
				if ok != allowed || ok && got != want {
					t.Fatalf("主机 %s，编码 %d 次，返回 %q %v", host, depth, got, ok)
				}
			}
		}
	}
	cases := []struct {
		path string
		want string
		ok   bool
	}{
		{"/https%3A%2F%2Fi.pximg.net%2Fimg%2Fa.jpg", "https://i.pximg.net/img/a.jpg", true},
		{"/https://i.pximg.net/img/a.jpg", "https://i.pximg.net/img/a.jpg", true},
		{"/https%3A%2F%2Fevil.example.com%2Fa.jpg", "", false},
		{"/", "", false},
		{"", "", false},
		// 双重编码只解一层：解出仍带 `%` 的 authority 必须拒绝。
		{"/https%253A%252F%252Fi.pximg.net%252Fa.jpg", "", false},
	}
	for _, tc := range cases {
		got, ok := pathToPximgURL(tc.path)
		if ok != tc.ok || got != tc.want {
			t.Errorf("pathToPximgURL(%q) = (%q, %v)，期望 (%q, %v)", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}

func TestURLExtensionRules(t *testing.T) {
	cases := map[string]string{
		"https://i.pximg.net/a/b_c_50.jpg":    "jpg",
		"https://i.pximg.net/a/b.JPG":         "jpg",
		"https://i.pximg.net/a/ugoira.zip":    "zip",
		"https://i.pximg.net/a/b.webp?x=1":    "webp",
		"https://i.pximg.net/a/noext":         "jpg",
		"https://i.pximg.net/a/":              "jpg",
		"https://i.pximg.net/a/b.longextname": "jpg",
	}
	for raw, want := range cases {
		if got := urlExtension(raw); got != want {
			t.Errorf("urlExtension(%q) = %q，期望 %q", raw, got, want)
		}
	}
}

func TestCacheKeyIsHexPlusExtension(t *testing.T) {
	key := cacheKey("https://i.pximg.net/a/b.jpg")
	if len(key) != 64+1+3 {
		t.Errorf("键长度 = %d，期望 68", len(key))
	}
	if ext := key[65:]; ext != "jpg" {
		t.Errorf("扩展名 = %q，期望 jpg", ext)
	}
	if key != cacheKey("https://i.pximg.net/a/b.jpg") {
		t.Error("同 URL 的缓存键应稳定")
	}
	if key == cacheKey("https://i.pximg.net/a/b.png") {
		t.Error("URL 扩展名变化应改变缓存键")
	}
	if got := cacheKey("https://i.pximg.net/a.zip"); got[65:] != "zip" {
		t.Errorf("zip 键扩展名 = %q", got[65:])
	}
}

func TestMIMETable(t *testing.T) {
	cases := map[string]string{
		"abc.jpg":   "image/jpeg",
		"abc.jpeg":  "image/jpeg",
		"abc.png":   "image/png",
		"abc.webp":  "image/webp",
		"abc.gif":   "image/gif",
		"abc.bmp":   "image/bmp",
		"abc.avif":  "image/avif",
		"abc.zip":   "application/zip",
		"abc.weird": "application/octet-stream",
	}
	for name, want := range cases {
		if got := mimeForFilename(name); got != want {
			t.Errorf("mimeForFilename(%q) = %q，期望 %q", name, got, want)
		}
	}
}

func TestMaxCacheBytesClampsToSettingsRange(t *testing.T) {
	if got := MaxCacheBytes(512); got != 512<<20 {
		t.Errorf("MaxCacheBytes(512) = %d", got)
	}
	if got := MaxCacheBytes(0); got != config.ImageCacheMinMiB<<20 {
		t.Errorf("MaxCacheBytes(0) = %d，期望下限", got)
	}
	if got := MaxCacheBytes(999999); got != config.ImageCacheMaxMiB<<20 {
		t.Errorf("MaxCacheBytes(999999) = %d，期望上限", got)
	}
}
