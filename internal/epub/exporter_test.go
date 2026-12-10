package epub

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/filename"
)

func TestRenderMarkdownChapterNewpageJumpPlaceholder(t *testing.T) {
	content := "[chapter:第一话]\n正文A\n[newpage]\n正文B\n[jump:123]\n[pixivimage:99]\n结尾"
	got := RenderMarkdown(content)
	want := "\n## 第一话\n\n正文A\n\n---\n\n正文B\n<!-- 图片占位 -->\n\n结尾"
	if got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
}

func TestRenderMarkdownStripsBeforeMatch(t *testing.T) {
	// 行首空白仍按标记处理（strip 后判断）。
	got := RenderMarkdown("   [chapter:X]\n  [newpage]  \n\t[jump:9]")
	want := "\n## X\n\n\n---\n"
	if got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
}

func TestRenderMarkdownChapterRequiresClosingBracket(t *testing.T) {
	// 不以 ] 结尾的 [chapter: 行按普通文本处理（Python 盲取切片，Rust 更严格）。
	if got := RenderMarkdown("[chapter:abc"); got != "[chapter:abc" {
		t.Errorf("得到 %q", got)
	}
}

func TestRenderMarkdownRubyConversion(t *testing.T) {
	cases := []struct{ in, want string }{
		{"漢字に[rb:漢字>かんじ]ルビ", "漢字に漢字(かんじ)ルビ"},
		{"[rb:戦>いく]もの", "戦(いく)もの"},
		{"[rb:青>あお]と[rb:赤>あか]", "青(あお)と赤(あか)"},
		// 不完整的 rb 标记保持原样。
		{"a[rb:x", "a[rb:x"},
		{"a[rb:x>]b", "a[rb:x>]b"},
	}
	for _, tc := range cases {
		if got := RenderMarkdown(tc.in); got != tc.want {
			t.Errorf("input=%q：得到 %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestRenderMarkdownMixedMultiline(t *testing.T) {
	content := "[chapter:序]\n[rb:導入>どうにゅう]しました\n\n[newpage]\n[jump:1]\n[uploadedimage:7]\n尾巴"
	want := "\n## 序\n\n導入(どうにゅう)しました\n\n\n---\n\n<!-- 图片占位 -->\n\n尾巴"
	if got := RenderMarkdown(content); got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
}

func TestSeriesTxtBundle(t *testing.T) {
	// 乱序输入（contentOrder 乱）→ 输出按 order 升序、标题分隔行正确。
	episodes := []SeriesEpisode{
		{Order: 3, Title: "终章", Content: "第三话正文[jump:1]"},
		{Order: 1, Title: "开端", Content: "第一话正文"},
		{Order: 5, Title: "番外", Content: "跳号话正文"},
	}
	want := "\n\n==============================\n第1话 开端\n==============================\n\n第一话正文" +
		"\n\n==============================\n第3话 终章\n==============================\n\n第三话正文[jump:1]" +
		"\n\n==============================\n第5话 番外\n==============================\n\n跳号话正文"
	if got := RenderSeriesTxt(episodes); got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
	// 空整包 → 空串。
	if got := RenderSeriesTxt(nil); got != "" {
		t.Errorf("空整包应输出空串，得到 %q", got)
	}
}

func TestSeriesMarkdownBundle(t *testing.T) {
	episodes := []SeriesEpisode{
		{Order: 2, Title: "後篇", Content: "漢字に[rb:漢字>かんじ]ルビ"},
		{Order: 1, Title: "前篇", Content: "[chapter:序]\n第一段"},
	}
	want := "# 测试系列\n\n## 目录\n\n" +
		"- [第1话 前篇](#第1话-前篇)\n- [第2话 後篇](#第2话-後篇)\n\n" +
		"## 第1话 前篇\n\n\n## 序\n\n第一段\n\n" +
		"## 第2话 後篇\n\n漢字に漢字(かんじ)ルビ\n\n"
	if got := RenderSeriesMarkdown("测试系列", episodes); got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
}

func TestMDSlugAnchor(t *testing.T) {
	cases := []struct{ heading, want string }{
		{"第1话 雨夜", "第1话-雨夜"},
		{"序 章: Rem", "序-章-rem"},
		{"  ", ""},
	}
	for _, tc := range cases {
		if got := mdAnchor(tc.heading); got != tc.want {
			t.Errorf("mdAnchor(%q)=%q，期望 %q", tc.heading, got, tc.want)
		}
	}
}

func TestSeriesChaptersSortedAndRendered(t *testing.T) {
	episodes := []SeriesEpisode{
		{Order: 2, Title: "後篇", Content: "[chapter:序]\n正文"},
		{Order: 1, Title: "前篇", Content: "[rb:a>b]"},
	}
	chapters := SeriesChapters(episodes, nil)
	if len(chapters) != 2 {
		t.Fatalf("章节数 %d", len(chapters))
	}
	if chapters[0].Title != "第1话 前篇" || !strings.Contains(chapters[0].XHTMLBody, "<ruby>a<rt>b</rt></ruby>") {
		t.Errorf("第 1 章错误：%+v", chapters[0])
	}
	if chapters[1].Title != "第2话 後篇" || !strings.Contains(chapters[1].XHTMLBody, "<h2>序</h2>") {
		t.Errorf("第 2 章错误：%+v", chapters[1])
	}
}

func TestTxtExportTemplateNamingAndFallback(t *testing.T) {
	dir := t.TempDir()
	meta := filename.ExportMeta{NovelID: 12345, Title: "标题", PageCount: 1}

	// None 模板（空串）→ 现行命名。
	path, err := TxtExporter{}.Export("内容", meta, dir, "")
	if err != nil {
		t.Fatalf("txt 导出：%v", err)
	}
	if want := filepath.Join(dir, "标题_12345.txt"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}
	if got := readFile(t, path); got != "内容" {
		t.Errorf("内容为 %q", got)
	}

	// 自定义模板 → 模板文件名落盘。
	meta.UserName = "作者"
	meta.UserID = 7
	path, err = TxtExporter{}.Export("内容", meta, dir, "{user}_{nid}")
	if err != nil {
		t.Fatalf("模板导出：%v", err)
	}
	if want := filepath.Join(dir, "作者_12345.txt"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}

	// 渲染为空 → 回落现行命名。
	path, err = TxtExporter{}.Export("内容", meta, dir, "___")
	if err != nil {
		t.Fatalf("回落导出：%v", err)
	}
	if want := filepath.Join(dir, "标题_12345.txt"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}
}

func TestTxtExportCreatesDirAndWritesUTF8(t *testing.T) {
	sub := filepath.Join(t.TempDir(), "deep", "nested")
	meta := filename.ExportMeta{NovelID: 12345, Title: "标题", PageCount: 1}
	path, err := TxtExporter{}.Export("中文内容", meta, sub, "")
	if err != nil {
		t.Fatalf("导出：%v", err)
	}
	if want := filepath.Join(sub, "标题_12345.txt"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}
	if got := readFile(t, path); got != "中文内容" {
		t.Errorf("内容为 %q", got)
	}
}

func TestMarkdownExportUsesRenderedContent(t *testing.T) {
	dir := t.TempDir()
	meta := filename.ExportMeta{NovelID: 12345, Title: "M", PageCount: 2, SeriesOrder: new(int64(1))}
	path, err := MarkdownExporter{}.Export("[chapter:T]\n[rb:a>b]", meta, dir, "")
	if err != nil {
		t.Fatalf("导出：%v", err)
	}
	if want := filepath.Join(dir, "01_M.md"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}
	if got := readFile(t, path); got != "\n## T\n\na(b)" {
		t.Errorf("内容为 %q", got)
	}
}

func minimalBook() *Book {
	return &Book{
		Title:    "EPUB 测试书",
		Language: "und",
		UUID:     "22222222-3333-4444-5555-666666666666",
		Chapters: []Chapter{{Title: "正文", XHTMLBody: "<p>段落</p>"}},
	}
}

func TestEPUBExporterWritesZipAndRespectsNaming(t *testing.T) {
	dir := t.TempDir()
	meta := filename.ExportMeta{NovelID: 12345, Title: "标题", PageCount: 1}
	path, err := EpubExporter{Book: minimalBook()}.Export("正文由 book 携带，content 忽略", meta, dir, "")
	if err != nil {
		t.Fatalf("EPUB 导出：%v", err)
	}
	if want := filepath.Join(dir, "标题_12345.epub"); path != want {
		t.Errorf("路径为 %q，期望 %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s：%v", path, err)
	}
	if len(data) < 2 || string(data[:2]) != "PK" {
		t.Fatalf("产物不是 zip（EPUB 容器）：% x", data[:min(len(data), 2)])
	}
	if _, err := openZipBytes(data); err != nil {
		t.Errorf("EPUB 产物无法回读：%v", err)
	}
}

func TestCreateExportersFiltersUnknownAndKeepsOrder(t *testing.T) {
	formats := []string{"epub", "markdown", "txt", "txt", "unknown"}
	// 无 book → epub 静默跳过，未知格式跳过，重复保留。
	out := CreateExporters(formats, nil)
	if len(out) != 3 {
		t.Fatalf("导出器数量 %d，期望 3", len(out))
	}
	if _, ok := out[0].(MarkdownExporter); !ok {
		t.Errorf("第 0 个应为 MarkdownExporter，得到 %T", out[0])
	}
	for i := 1; i < 3; i++ {
		if _, ok := out[i].(TxtExporter); !ok {
			t.Errorf("第 %d 个应为 TxtExporter，得到 %T", i, out[i])
		}
	}
	// 空输入 → 空。
	if got := CreateExporters(nil, nil); len(got) != 0 {
		t.Errorf("空格式应返回空列表，得到 %d", len(got))
	}

	// 有 book → epub 参与，顺序跟随输入。
	book := minimalBook()
	out = CreateExporters([]string{"txt", "epub"}, book)
	if len(out) != 2 {
		t.Fatalf("导出器数量 %d，期望 2", len(out))
	}
	ep, ok := out[1].(EpubExporter)
	if !ok {
		t.Fatalf("第 1 个应为 EpubExporter，得到 %T", out[1])
	}
	if ep.Book != book {
		t.Error("EpubExporter 应携带传入的书稿")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s：%v", path, err)
	}
	return string(data)
}

func openZipBytes(data []byte) (*zip.Reader, error) {
	return zip.NewReader(bytes.NewReader(data), int64(len(data)))
}
