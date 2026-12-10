package epub

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/gbandszxc/pyxidanthera/internal/filename"
)

// rbRE 匹配行内注音 [rb:base>ruby]（对齐 Python 正则 [rb:([^>]+)>([^\]]+)]）。
var rbRE = regexp.MustCompile(`\[rb:([^>]+)>([^\]]+)\]`)

// RenderMarkdown 把 pixiv 小说标记转换为 Markdown（行级转换，基于 strip 后的
// 行首判断）：
//   - 行首 [chapter:X] 且整行以 ] 结尾 → "\n## X\n"
//   - 整行 [newpage] → "\n---\n"
//   - [jump: 开头行 → 删除
//   - [pixivimage: / [uploadedimage: 开头行 → "<!-- 图片占位 -->\n"
//   - 行内 [rb:A>B] → A(B)（Rust 版修正了 Python 版作用在原始行、未生效的 bug）
//
// 注意：与 Rust 一致，本函数不归一 CRLF；普通行原样输出（行尾 \r 保留）。
func RenderMarkdown(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		stripped := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(stripped, "[chapter:") && strings.HasSuffix(stripped, "]"):
			title := stripped[len("[chapter:") : len(stripped)-1]
			out = append(out, "\n## "+title+"\n")
		case stripped == "[newpage]":
			out = append(out, "\n---\n")
		case strings.HasPrefix(stripped, "[jump:"):
			// 跳转标记：整行删除。
		case strings.HasPrefix(stripped, "[pixivimage:") || strings.HasPrefix(stripped, "[uploadedimage:"):
			out = append(out, "<!-- 图片占位 -->\n")
		default:
			out = append(out, rbRE.ReplaceAllString(line, "${1}(${2})"))
		}
	}
	return strings.Join(out, "\n")
}

// SeriesEpisode 是系列整包的一话（txt 正文原样、md / epub 按各自口径转换）。
type SeriesEpisode struct {
	// Order 是系列话序（contentOrder）。
	Order int64
	// Title 是各话标题（不含「第 N 话」前缀）。
	Title string
	// Content 是小说原文（标记保留）。
	Content string
}

// sortedEpisodes 按 contentOrder 升序返回副本（容忍跳号，防御乱序输入，
// 不进 caller 的切片）。
func sortedEpisodes(episodes []SeriesEpisode) []SeriesEpisode {
	sorted := make([]SeriesEpisode, len(episodes))
	copy(sorted, episodes)
	slices.SortStableFunc(sorted, func(a, b SeriesEpisode) int { return cmp.Compare(a.Order, b.Order) })
	return sorted
}

// RenderSeriesTxt 拼接系列整包 txt：每话「标题分隔行 + 正文原样（标记保留）」。
func RenderSeriesTxt(episodes []SeriesEpisode) string {
	var out strings.Builder
	for _, ep := range sortedEpisodes(episodes) {
		fmt.Fprintf(&out, "\n\n==============================\n第%d话 %s\n==============================\n\n", ep.Order, ep.Title)
		out.WriteString(ep.Content)
	}
	return out.String()
}

// mdAnchor 生成 GitHub 风格标题锚点：小写化、空白 → '-'，删除标点，保留
// 字母数字与 '-'。
func mdAnchor(heading string) string {
	var out strings.Builder
	for _, c := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case unicode.IsSpace(c):
			out.WriteByte('-')
		case unicode.IsLetter(c) || unicode.IsNumber(c) || c == '-':
			out.WriteRune(c)
		}
	}
	return out.String()
}

// RenderSeriesMarkdown 拼接系列整包 markdown：`# 系列标题` + 目录（锚点链接
// 列表）+ 每话 `## 第{order}话 {title}` + 正文按 RenderMarkdown 口径转换。
func RenderSeriesMarkdown(seriesTitle string, episodes []SeriesEpisode) string {
	sorted := sortedEpisodes(episodes)
	var out strings.Builder
	out.WriteString("# ")
	out.WriteString(seriesTitle)
	out.WriteString("\n\n## 目录\n\n")
	for _, ep := range sorted {
		heading := fmt.Sprintf("第%d话 %s", ep.Order, ep.Title)
		out.WriteString("- [")
		out.WriteString(heading)
		out.WriteString("](#")
		out.WriteString(mdAnchor(heading))
		out.WriteString(")\n")
	}
	out.WriteString("\n")
	for _, ep := range sorted {
		fmt.Fprintf(&out, "## 第%d话 %s\n\n", ep.Order, ep.Title)
		out.WriteString(RenderMarkdown(ep.Content))
		out.WriteString("\n\n")
	}
	return out.String()
}

// SeriesChapters 按 contentOrder 升序把各话正文渲染为 EPUB 章节（标题
// 「第{order}话 {title}」，即 nav / ncx 目录项）。
func SeriesChapters(episodes []SeriesEpisode, resolve ImageResolver) []Chapter {
	sorted := sortedEpisodes(episodes)
	chapters := make([]Chapter, len(sorted))
	for i, ep := range sorted {
		chapters[i] = Chapter{
			Title:     fmt.Sprintf("第%d话 %s", ep.Order, ep.Title),
			XHTMLBody: RenderXHTMLBody(ep.Content, resolve),
		}
	}
	return chapters
}

// Exporter 是单一格式的导出器：写盘并返回生成路径。
type Exporter interface {
	// Export 把内容按模板命名写入 targetDir，返回实际路径；模板渲染为空时
	// 回落现行命名。
	Export(content string, meta filename.ExportMeta, targetDir, template string) (string, error)
}

// TxtExporter 输出纯文本（多页由调用方以空行拼接）。
type TxtExporter struct{}

// Export 写 txt 并返回路径；模板渲染为空时回落现行命名。
func (TxtExporter) Export(content string, meta filename.ExportMeta, targetDir, template string) (string, error) {
	return writeExport(content, meta, "txt", targetDir, template)
}

// MarkdownExporter 输出 Markdown（正文先经 RenderMarkdown 转换）。
type MarkdownExporter struct{}

// Export 写 md 并返回路径；模板渲染为空时回落现行命名。
func (MarkdownExporter) Export(content string, meta filename.ExportMeta, targetDir, template string) (string, error) {
	return writeExport(RenderMarkdown(content), meta, "md", targetDir, template)
}

// EpubExporter 输出 EPUB：Book 由调用方收集封面 / 内嵌图 / 章节后构建，
// 这里只负责组装 zip 与写盘；content 参数被忽略（正文已在章节 body 内）。
type EpubExporter struct {
	Book *Book
}

// Export 组装并写盘，返回生成路径；模板渲染为空时回落现行命名。
func (e EpubExporter) Export(_ string, meta filename.ExportMeta, targetDir, template string) (string, error) {
	if e.Book == nil {
		return "", errors.New("EPUB 书稿为空")
	}
	name := filename.MakeBundleFilename(meta, "epub", template)
	path := filepath.Join(targetDir, name)
	if err := e.Book.WriteFile(path); err != nil {
		return "", err
	}
	return path, nil
}

// writeExport 写单文件：目标目录不存在则创建，UTF-8 输出。
func writeExport(content string, meta filename.ExportMeta, ext, targetDir, template string) (string, error) {
	name := filename.MakeBundleFilename(meta, ext, template)
	path := filepath.Join(targetDir, name)
	if err := writeFileAtomic(path, []byte(content)); err != nil {
		return "", fmt.Errorf("写入导出文件: %w", err)
	}
	return path, nil
}

// CreateExporters 按格式列表选择导出器（"txt" / "markdown" / "epub"；未知格式
// 忽略，顺序跟随输入，重复保留；空输入 → 空列表，由调用方决定是否回退默认
// 格式）。book 为 nil 时忽略 "epub"（EPUB 需要调用方先构建书稿）。
func CreateExporters(formats []string, book *Book) []Exporter {
	var out []Exporter
	for _, f := range formats {
		switch f {
		case "txt":
			out = append(out, TxtExporter{})
		case "markdown":
			out = append(out, MarkdownExporter{})
		case "epub":
			if book != nil {
				out = append(out, EpubExporter{Book: book})
			}
		}
	}
	return out
}
