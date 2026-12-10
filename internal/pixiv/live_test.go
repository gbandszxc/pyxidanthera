package pixiv

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/netproxy"
	"github.com/gbandszxc/pyxidanthera/internal/fingerprint"
)

// liveResult 是一次匿名探测的记录。
type liveResult struct {
	label       string
	status      int
	contentType string
	size        int
	errField    string
	markers     []string
	body        []byte
	err         error
	proto       string
}

var riskMarkers = []string{"captcha", "recaptcha", "challenge-platform", "cf-chl", "cloudflare", "attention required"}

func probeOnce(t *testing.T, label string, client *http.Client, rawURL string) liveResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Referer", Referer)
	req.Header.Set("Accept-Language", AcceptLanguage)
	res := liveResult{label: label}
	resp, err := client.Do(req)
	if err != nil {
		res.err = err
		return res
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	res.status = resp.StatusCode
	res.contentType = resp.Header.Get("Content-Type")
	res.size = len(body)
	res.proto = resp.Proto
	res.body = body
	if readErr != nil {
		res.err = readErr
	}
	lower := strings.ToLower(string(body))
	for _, marker := range riskMarkers {
		if strings.Contains(lower, marker) {
			res.markers = append(res.markers, marker)
		}
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		if v, ok := parsed["error"]; ok {
			res.errField = fmt.Sprintf("%v", v)
		} else {
			res.errField = "（无 error 键）"
		}
	} else {
		res.errField = "（非 JSON）"
	}
	return res
}

func logResult(t *testing.T, r liveResult) {
	t.Helper()
	if r.err != nil {
		t.Logf("%-22s ERROR %v", r.label, r.err)
		return
	}
	t.Logf("%-22s status=%d proto=%s content-type=%q size=%d json_error=%s markers=%v",
		r.label, r.status, r.proto, r.contentType, r.size, r.errField, r.markers)
}

// TestLivePixivAnonymous 是对照实验（默认跳过；PIXIV_LIVE_PIXIV=1 启用）：
// 同一请求分别用 Go 标准库与指纹客户端，观察 pixiv 匿名端点是否区别对待。
// 总请求数 4，相邻间隔 1.2s；不带任何 Cookie，只访问匿名可读端点。
func TestLivePixivAnonymous(t *testing.T) {
	if os.Getenv("PIXIV_LIVE_PIXIV") != "1" {
		t.Skip("设置 PIXIV_LIVE_PIXIV=1 才执行 pixiv 匿名对照实验")
	}

	fp, err := fingerprint.New()
	if err != nil {
		t.Fatalf("指纹客户端构造失败: %v", err)
	}
	plainTransport := netproxy.Transport().Clone()
	plain := &http.Client{
		Transport: plainTransport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	searchURL := "https://www.pixiv.net/ajax/search/artworks/miku?order=date_d&mode=all&type=illust&ai_type=0&p=1&lang=zh"
	searchStd := probeOnce(t, "stdlib/search", plain, searchURL)
	time.Sleep(1200 * time.Millisecond)
	searchFP := probeOnce(t, "fingerprint/search", fp, searchURL)
	logResult(t, searchStd)
	logResult(t, searchFP)

	illustID := extractSearchIllustID(searchStd.body)
	if illustID == 0 {
		illustID = extractSearchIllustID(searchFP.body)
	}
	if illustID == 0 {
		t.Log("未能从 search 响应提取 illust_id，跳过 /ajax/illust 对照")
		return
	}
	illustURL := fmt.Sprintf("https://www.pixiv.net/ajax/illust/%d", illustID)
	time.Sleep(1200 * time.Millisecond)
	illStd := probeOnce(t, "stdlib/illust", plain, illustURL)
	time.Sleep(1200 * time.Millisecond)
	illFP := probeOnce(t, "fingerprint/illust", fp, illustURL)
	logResult(t, illStd)
	logResult(t, illFP)

	switch {
	case illStd.status != 200 && illFP.status == 200:
		t.Log("判读: 标准库被拦而指纹客户端正常 → 指纹有效")
	case illStd.status == 200 && illFP.status == 200:
		t.Log("判读: 两者均正常 → 匿名端点无法区分指纹效果；需主会话安排带登录态的 live 测试")
	case illFP.status != 200:
		t.Logf("判读: 指纹客户端状态 %d（若为 403/429/验证码页则为 P0 发现，需主会话评估 profile 变体）", illFP.status)
	}
}

func extractSearchIllustID(body []byte) int64 {
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0
	}
	root := parsed
	if inner, ok := parsed["body"].(map[string]any); ok {
		root = inner
	}
	container, ok := root["illustManga"].(map[string]any)
	if !ok {
		return 0
	}
	contents, ok := container["data"].([]any)
	if !ok {
		return 0
	}
	for _, entry := range contents {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		switch v := m["id"].(type) {
		case float64:
			return int64(v)
		case string:
			if id, err := strconv.ParseInt(v, 10, 64); err == nil {
				return id
			}
		}
	}
	return 0
}
