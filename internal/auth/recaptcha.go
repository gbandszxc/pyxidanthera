// recaptcha.go 是关注人机验证 token 铸造桥（ADR 0055）。
//
// pixiv 对部分账号的关注接口强制要求 reCAPTCHA Enterprise score token，token
// 只能在 pixiv 页面 JS 上下文里铸出。本文件用隐藏的 www.pixiv.net 窗口 +
// PreloadScript 注入 site key，经 `pixivtool-recaptcha://done|error` 导航
// 拦截回收 token，窗口用完即销毁。
//
// 与 Rust 的差异：Rust 用持久目录 `config/recaptcha-webview-profile` 积累风控
// 信誉；MyGo 下改为每次一个干净的 Ephemeral Session（行为等价、不复用目录）。
//
// 日志纪律：token 与含 token 的导航 URL 一律不写日志。
package auth

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

// 铸造窗口参数（对齐 Rust）。
const (
	mintWindowTitle  = "pixiv 人机验证"
	mintWindowWidth  = 420
	mintWindowHeight = 300
	mintPageURL      = "https://www.pixiv.net/"
	mintScheme       = "pixivtool-recaptcha"
	mintSiteKeyMark  = "__PIXIVTOOL_RECAPTCHA_SITE_KEY__"
)

// 铸造总超时（页面加载 + enterprise.js 下载 + execute）。
var mintTimeout = 40 * time.Second

//go:embed recaptcha-mint.js
var mintJSTemplate string

// mintOutcome 是导航回收结果；failed 时 errMsg 为用户可读原因。
type mintOutcome struct {
	Token  string
	ErrMsg string
	Failed bool
}

// parseMintResultURL 识别 `pixivtool-recaptcha://done?t=…` /
// `pixivtool-recaptcha://error?m=…`，其余 URL 返回 false（放行导航）。
func parseMintResultURL(raw string) (mintOutcome, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != mintScheme {
		return mintOutcome{}, false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "done":
		token, ok := queryValue(parsed, "t")
		if !ok || token == "" {
			return mintOutcome{}, false
		}
		return mintOutcome{Token: token}, true
	case "error":
		message, ok := queryValue(parsed, "m")
		if !ok {
			message = "未知原因"
		}
		return mintOutcome{ErrMsg: message, Failed: true}, true
	default:
		return mintOutcome{}, false
	}
}

// queryValue 返回第一个同名参数值；ok=false 表示参数缺失（区别于空值）。
func queryValue(parsed *url.URL, key string) (string, bool) {
	values := parsed.Query()
	list, ok := values[key]
	if !ok || len(list) == 0 {
		return "", false
	}
	return list[0], true
}

// jsStringLiteral 把 site key 转成 JS 字符串字面量内容（纵深防御转义）。
func jsStringLiteral(value string) string {
	var out strings.Builder
	out.Grow(len(value) + 2)
	for _, ch := range value {
		switch ch {
		case '\\':
			out.WriteString(`\\`)
		case '\'', '"':
			out.WriteByte('\\')
			out.WriteRune(ch)
		case '<':
			out.WriteString(`\x3c`)
		case '>':
			out.WriteString(`\x3e`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		default:
			if ch < 0x20 {
				fmt.Fprintf(&out, `\u{%04x}`, ch)
			} else {
				out.WriteRune(ch)
			}
		}
	}
	return out.String()
}

// mintFollowToken 铸一枚关注用 reCAPTCHA score token（单飞串行；窗口用完即销毁）。
func mintFollowToken(ctx context.Context, service *Service, siteKey string) (string, error) {
	if siteKey == "" {
		return "", errors.New("无法从 pixiv 页面解析 recaptcha site key")
	}
	if service == nil || service.opener == nil {
		return "", errUnassembled
	}

	// 单飞：铸造窗口全局唯一，并发关注请求串行排队。
	service.mintMu.Lock()
	defer service.mintMu.Unlock()

	script := strings.ReplaceAll(mintJSTemplate, mintSiteKeyMark, jsStringLiteral(siteKey))
	// 可见但不抢焦点的小窗（对齐 Rust `.focused(false).center()` 与 ADR 0055：
	// 隐藏窗在 macOS 上 JS 执行不确定，脚本靠 setTimeout 轮询会超时）。
	handle, err := service.opener.Open(ctx, windowSpec{
		Title:         mintWindowTitle,
		URL:           mintPageURL,
		Width:         mintWindowWidth,
		Height:        mintWindowHeight,
		DisableFocus:  true,
		PreloadScript: script,
	})
	if err != nil {
		return "", fmt.Errorf("创建人机验证窗口失败: %w", err)
	}
	// finally：铸完即销毁（窗口可能已被用户关闭，Destroy 是幂等的）。
	defer handle.Destroy()

	results := make(chan mintOutcome, 1)
	closed := make(chan struct{}, 1)
	handle.OnClosed(func() {
		select {
		case closed <- struct{}{}:
		default:
		}
	})
	handle.OnWillNavigate(func(raw string) bool {
		// 导航 URL 可能含 token：只解析回传，不写日志。
		if outcome, ok := parseMintResultURL(raw); ok {
			select {
			case results <- outcome:
			default:
			}
			// 拦截自定义 scheme 导航（未知 scheme 会落错误页），页面保持原状。
			return false
		}
		return allowPixivNavigation(raw)
	})

	timer := time.NewTimer(mintTimeout)
	defer timer.Stop()
	select {
	case outcome := <-results:
		if outcome.Failed {
			slog.Warn("recaptcha token 铸造失败", "message", outcome.ErrMsg)
			return "", errors.New(outcome.ErrMsg)
		}
		slog.Info("recaptcha token 铸造成功")
		return outcome.Token, nil
	case <-closed:
		return "", errors.New("人机验证窗口已关闭")
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		seconds := int(mintTimeout / time.Second)
		slog.Warn("recaptcha token 铸造超时", "seconds", seconds)
		return "", fmt.Errorf("人机验证获取超时（%ds）", seconds)
	}
}
