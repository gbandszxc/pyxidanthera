package fingerprint

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/netproxy"
)

// TestLivePeetFingerprint 是实机指纹反射器（默认跳过；PIXIV_LIVE_FP=1 启用）。
// 只访问 tls.peet.ws，不触碰 pixiv。输出三段指纹原文供与 wreq Chrome147 对照。
func TestLivePeetFingerprint(t *testing.T) {
	if os.Getenv("PIXIV_LIVE_FP") != "1" {
		t.Skip("设置 PIXIV_LIVE_FP=1 才执行实机指纹反射")
	}

	u, _ := url.Parse("https://tls.peet.ws/api/all")
	if p, err := netproxy.Proxy(&http.Request{URL: u}); err != nil {
		t.Logf("系统代理解析: err=%v", err)
	} else if p != nil {
		t.Logf("系统代理: scheme=%s host=%s（已隐去凭据）", p.Scheme, p.Host)
	} else {
		t.Logf("系统代理: 无（直连）")
	}

	client, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求反射器失败: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取反射器响应失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("反射器状态 = %d, body=%.200s", resp.StatusCode, raw)
	}

	var peet map[string]any
	if err := json.Unmarshal(raw, &peet); err != nil {
		t.Fatalf("解析反射器 JSON 失败: %v", err)
	}
	tlsSection, _ := peet["tls"].(map[string]any)
	h2Section, _ := peet["http2"].(map[string]any)
	ja3Hash, _ := tlsSection["ja3_hash"].(string)
	ja4, _ := tlsSection["ja4"].(string)
	akamai, _ := h2Section["akamai_fingerprint"].(string)

	t.Logf("响应体大小: %d 字节", len(raw))
	t.Logf("tls.ja3_hash: %s", ja3Hash)
	t.Logf("tls.ja4: %s", ja4)
	t.Logf("http2.akamai_fingerprint: %s", akamai)
	if frames, ok := h2Section["sent_frames"]; ok {
		if raw, err := json.Marshal(frames); err == nil {
			var parsed []map[string]any
			if json.Unmarshal(raw, &parsed) == nil {
				for i, frame := range parsed {
					if frame["frame_type"] == "HEADERS" {
						headers, _ := frame["headers"].([]any)
						t.Logf("HEADERS[%d] stream_id=%v priority=%v flags=%v header_count=%d",
							i, frame["stream_id"], frame["priority"], frame["flags"], len(headers))
						for _, h := range headers {
							name, _, _ := strings.Cut(fmt.Sprint(h), ":")
							t.Logf("  header %s", name)
						}
					}
				}
			}
		}
	}
	t.Logf("wreq-util Chrome147 期望: SETTINGS=1:65536;2:0;3:1000;4:6291456;5:16384;6:262144;8:1;9:1 连接窗口=15728640 pseudo=m,a,s,p")

	if !strings.Contains(akamai, "4:6291456") {
		t.Errorf("akamai 指纹缺少 initial_window_size 6291456: %s", akamai)
	}
	if !strings.Contains(akamai, "|15728640|") {
		t.Errorf("akamai 指纹缺少连接窗口 15728640: %s", akamai)
	}
	if !strings.Contains(akamai, "m,a,s,p") {
		t.Errorf("akamai 指纹 pseudo 顺序不是 m,a,s,p: %s", akamai)
	}
	if !strings.Contains(akamai, "9:1") || !strings.Contains(akamai, "8:1") {
		t.Errorf("akamai 指纹缺少 SETTINGS 8/9: %s", akamai)
	}
}
