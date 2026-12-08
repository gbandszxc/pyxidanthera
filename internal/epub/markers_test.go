package epub

import (
	"strings"
	"testing"
)

// noImages 是恒定失败的 resolver：所有图都解析为占位。
func noImages(string) (string, bool) { return "", false }

// resolve100 只解析 id "100"。
func resolve100(id string) (string, bool) {
	if id == "100" {
		return "100.png", true
	}
	return "", false
}

func TestRenderChapterLineBecomesH2(t *testing.T) {
	body := RenderXHTMLBody("[chapter:雨夜序章]\n正文第一行", noImages)
	if !strings.Contains(body, "<h2>雨夜序章</h2>") || !strings.Contains(body, "<p>正文第一行</p>") {
		t.Errorf("章节渲染错误: %q", body)
	}
	// 空 / 空白标题整行丢弃。
	body = RenderXHTMLBody("[chapter:  ]\n下一行", noImages)
	if strings.Contains(body, "<h2>") || !strings.Contains(body, "<p>下一行</p>") {
		t.Errorf("空标题处理错误: %q", body)
	}
}

func TestRenderChapterInlineIsPlainText(t *testing.T) {
	body := RenderXHTMLBody("行内 [chapter:X] 保持文本", noImages)
	if !strings.Contains(body, "<p>行内 [chapter:X] 保持文本</p>") {
		t.Errorf("行内 chapter 应保持文本: %q", body)
	}
}

func TestRenderNewpageLineAndInline(t *testing.T) {
	body := RenderXHTMLBody("前页\n[newpage]\n后页", noImages)
	if !strings.Contains(body, `<div class="page-break"></div>`) || !strings.Contains(body, "<p>前页</p>") || !strings.Contains(body, "<p>后页</p>") {
		t.Errorf("newpage 渲染错误: %q", body)
	}
	// 行内 [newpage] 按普通文本转义（[ 无需转义，原样保留）。
	body = RenderXHTMLBody("行内 [newpage] 文本", noImages)
	if strings.Contains(body, "page-break") || !strings.Contains(body, "<p>行内 [newpage] 文本</p>") {
		t.Errorf("行内 newpage 处理错误: %q", body)
	}
}

func TestRenderRubyBothSeparators(t *testing.T) {
	cases := []struct{ in, want string }{
		{"[rb:漢字>かんじ]の読み", "<ruby>漢字<rt>かんじ</rt></ruby>の読み"},
		{"[rb:漢字/かんじ]の読み", "<ruby>漢字<rt>かんじ</rt></ruby>の読み"},
		// 显示文本含 / 时 > 分隔优先。
		{"[rb:日/本>にほん]", "<ruby>日/本<rt>にほん</rt></ruby>"},
	}
	for _, tc := range cases {
		body := RenderXHTMLBody(tc.in, noImages)
		if !strings.Contains(body, tc.want) {
			t.Errorf("input=%q：得到 %q，期望包含 %q", tc.in, body, tc.want)
		}
	}
}

func TestRenderJumpuri(t *testing.T) {
	cases := []struct{ in, want string }{
		{"详见 [[jumpuri:pixiv 官网 > https://www.pixiv.net/]] 即可", `<a href="https://www.pixiv.net/">pixiv 官网</a>`},
		{"[jumpuri:链接 > https://example.com/a?b=1]", `<a href="https://example.com/a?b=1">链接</a>`},
		// URL 中的 & 转义为 &amp;。
		{"[[jumpuri:t > https://x.com/?a=1&b=2]]", `href="https://x.com/?a=1&amp;b=2"`},
		// 全角空格分隔（Rust \s 的 Unicode 覆盖；Go 正则需显式字符类）。
		{"[[jumpuri:链接\u3000>\u3000https://example.com/]]", `<a href="https://example.com/">链接</a>`},
		// 锚文本为空时回落 URL 本身。
		{"[[jumpuri: > https://example.com/x]]", `<a href="https://example.com/x">https://example.com/x</a>`},
	}
	for _, tc := range cases {
		body := RenderXHTMLBody(tc.in, noImages)
		if !strings.Contains(body, tc.want) {
			t.Errorf("input=%q：得到 %q，期望包含 %q", tc.in, body, tc.want)
		}
	}
}

func TestRenderJumpRemoved(t *testing.T) {
	body := RenderXHTMLBody("[jump:3]\n正文段", noImages)
	if strings.Contains(body, "[jump:3]") || !strings.Contains(body, "<p>正文段</p>") {
		t.Errorf("整行 jump：%q", body)
	}
	body = RenderXHTMLBody("[jumpurl:https://x.com]\n正文段", noImages)
	if strings.Contains(body, "[jumpurl:") || !strings.Contains(body, "<p>正文段</p>") {
		t.Errorf("整行 jumpurl：%q", body)
	}
	body = RenderXHTMLBody("前 [jump:3] 后", noImages)
	if strings.Contains(body, "[jump:3]") || !strings.Contains(body, "前") || !strings.Contains(body, "后") {
		t.Errorf("行内 jump：%q", body)
	}
	// 纯标记行（jump + 空白）整行丢弃。
	body = RenderXHTMLBody("[jump:1]  [jump:2]\n正文", noImages)
	if n := strings.Count(body, "<p>"); n != 1 {
		t.Errorf("纯标记行不应产生段落，得到 %q", body)
	}
}

func TestRenderImageBlockAndPlaceholder(t *testing.T) {
	// 整行图片 + 映射命中 → 块级 img。
	body := RenderXHTMLBody("[uploadedimage:100]", resolve100)
	want := `<div class="epub-image"><img src="images/100.png" alt=""/></div>`
	if body != want {
		t.Errorf("得到 %q，期望 %q", body, want)
	}
	// 整行图片 + 映射未命中 → 占位块。
	body = RenderXHTMLBody("[pixivimage:200-1]", resolve100)
	want = `<div class="epub-placeholder">〔图片占位〕</div>`
	if body != want {
		t.Errorf("得到 %q，期望 %q", body, want)
	}
}

func TestRenderImageInlineMixed(t *testing.T) {
	// 混排 + 命中 → 行内 img。
	body := RenderXHTMLBody("图 [uploadedimage:100] 混排", resolve100)
	if !strings.Contains(body, `<img class="epub-image-inline" src="images/100.png" alt=""/>`) {
		t.Errorf("行内图：%q", body)
	}
	// 混排 + 未命中 → 占位文本。
	body = RenderXHTMLBody("图 [pixivimage:200] 混排", resolve100)
	if !strings.Contains(body, "<p>图 〔图片占位〕 混排</p>") {
		t.Errorf("行内占位：%q", body)
	}
	// 一行多图（全图段）→ 逐图块级。
	body = RenderXHTMLBody("[uploadedimage:100][uploadedimage:100]", resolve100)
	if n := strings.Count(body, `<div class="epub-image">`); n != 2 {
		t.Errorf("一行多图应逐图成块，得到 %q", body)
	}
}

func TestRenderHTMLEscape(t *testing.T) {
	body := RenderXHTMLBody("a<b>&\"c\"'d'", noImages)
	want := "<p>a&lt;b&gt;&amp;&quot;c&quot;&#39;d&#39;</p>"
	if body != want {
		t.Errorf("得到 %q，期望 %q", body, want)
	}
	// 章节标题同样转义。
	body = RenderXHTMLBody("[chapter:<X&Y>]", noImages)
	if !strings.Contains(body, "<h2>&lt;X&amp;Y&gt;</h2>") {
		t.Errorf("章节标题转义：%q", body)
	}
}

func TestRenderCRLFNormalizedAndBlankLinesFolded(t *testing.T) {
	body := RenderXHTMLBody("一\r\n\r\n\r\n二\r\n三\r\n", noImages)
	if n := strings.Count(body, "<p>"); n != 3 {
		t.Errorf("应折叠空行且不输出空段落，得到 %q", body)
	}
	if strings.Contains(body, "<p></p>") {
		t.Errorf("不得输出空段落：%q", body)
	}
	// \r 单独出现也归一。
	body = RenderXHTMLBody("甲\r乙", noImages)
	if !strings.Contains(body, "<p>甲</p>") || !strings.Contains(body, "<p>乙</p>") {
		t.Errorf("孤立 CR 未归一：%q", body)
	}
}
