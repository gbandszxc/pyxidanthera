// Package epub 把结构化的书稿（元数据 + 章节 + 插图字节）编码为 EPUB 3.0
// 容器，并提供 txt / markdown / epub 导出器与系列整包拼接。不抓取、不读库：
// 调用方收集封面与内嵌图后填充 Book，再调用 Bytes / WriteFile。
//
// 容器条目顺序固定：mimetype（Stored 无压缩、必须首个）→ META-INF/container.xml
// → OEBPS/content.opf → nav.xhtml（EPUB3 目录）→ toc.ncx（EPUB2 兼容）→
// style.css → cover.xhtml（仅位图封面时）→ images/* → chapter_{n:04}.xhtml。
package epub

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Book 是一份待导出的书稿；章节 XHTMLBody 需已经 RenderXHTMLBody 渲染。
type Book struct {
	// Title 是书名（dc:title 与 nav / ncx 标题）。
	Title string
	// Author 是作者名；空白时省略 dc:creator。
	Author string
	// Language 是 BCP-47 标签，写入 dc:language 与各 XHTML 的 xml:lang。
	Language string
	// UUID 是书籍 UUID（dc:identifier / dtb:uid，不含 urn:uuid: 前缀）。
	UUID string
	// Chapters 有序；每章一个 XHTML 文件（单篇 1 章，系列每话 1 章）。
	Chapters []Chapter
	// Cover 是显式封面（pixiv 封面下载成功时），优先于占位封面。
	Cover *CoverImage
	// Images 是正文内嵌图片清单，渲染时经 ImageResolver 按 id 引用。
	Images []EmbeddedImage
	// PlaceholderCover 是无显式封面时的占位封面参数。
	PlaceholderCover *PlaceholderCoverSpec
}

// Chapter 是单章：Title 进 nav / ncx 目录，XHTMLBody 是不含 html 外壳的片段。
type Chapter struct {
	// Title 是目录标题（首尾空白写入前会被裁剪）。
	Title string
	// XHTMLBody 是已渲染的 body 片段，不含 html 外壳。
	XHTMLBody string
}

// CoverImage 是封面位图（pixiv 封面原字节或占位封面 PNG）。
type CoverImage struct {
	// Bytes 是封面原始字节，原样写入 zip。
	Bytes []byte
	// Ext 是不带点的扩展名（jpg / png / ...），决定条目文件名与 media-type。
	Ext string
}

// EmbeddedImage 是正文内嵌图片资源。ID 为标记中的原始 id，写入 zip 前会
// 清洗为安全文件名字符。
type EmbeddedImage struct {
	// ID 是标记中的原始 id（如 12345、12345-2）。
	ID string
	// Bytes 是图片原始字节，原样写入 zip。
	Bytes []byte
	// Ext 是不带点的扩展名，决定条目文件名与 media-type。
	Ext string
}

// PlaceholderCoverSpec 是占位封面绘制参数；SeedID 为主题取模种子
// （novel_id 或 series_id，与前端 HistoryView 的 BOOK_THEMES 同口径）。
type PlaceholderCoverSpec struct {
	// Title 是封面标题（自动缩字号、最多 3 行）。
	Title string
	// Author 是封面作者名（超宽时缩字号）。
	Author string
	// SeedID 决定五色板主题（绝对值取模）。
	SeedID int64
}

// ImageResolver 把标记 id（如 12345、12345-2）映射为 OEBPS/images/ 下的条目
// 文件名（如 12345.png）；ok=false 渲染为占位。
type ImageResolver func(id string) (fileName string, ok bool)

// DuplicateImageError 表示清洗后的图片 id 重复，或与封面保留名 cover 冲突
// （调用方 bug，尽早失败）。
type DuplicateImageError struct {
	// Stem 是清洗后冲突的条目词干。
	Stem string
}

func (e *DuplicateImageError) Error() string {
	return "内嵌图片 id 冲突: " + e.Stem
}

// Bytes 组装为 EPUB 字节缓冲（zip 容器）。
func (b *Book) Bytes() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// writeEntry 统一「开条目 + 写内容」，减少重复样板与遗漏包装。
	writeEntry := func(name string, method uint16, data []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	// (1) mimetype：EPUB 规范要求首个条目且不压缩。
	if err := writeEntry("mimetype", zip.Store, []byte("application/epub+zip")); err != nil {
		return nil, zipWriteError(err)
	}

	cover := b.resolvedCover()

	// (2) 容器声明 → (3)~(6) OPF / nav / ncx / css。
	if err := writeEntry("META-INF/container.xml", zip.Deflate, []byte(containerXML)); err != nil {
		return nil, zipWriteError(err)
	}
	coverExt := ""
	if cover != nil {
		coverExt = cover.ext
	}
	if err := writeEntry("OEBPS/content.opf", zip.Deflate, []byte(b.contentOPF(coverExt))); err != nil {
		return nil, zipWriteError(err)
	}
	if err := writeEntry("OEBPS/nav.xhtml", zip.Deflate, []byte(b.navXHTML())); err != nil {
		return nil, zipWriteError(err)
	}
	if err := writeEntry("OEBPS/toc.ncx", zip.Deflate, []byte(b.tocNCX())); err != nil {
		return nil, zipWriteError(err)
	}
	if err := writeEntry("OEBPS/style.css", zip.Deflate, []byte(styleCSS)); err != nil {
		return nil, zipWriteError(err)
	}

	// (7) 封面：cover.xhtml + 封面图（无任何封面时不生成，spine 亦不含）。
	if cover != nil {
		href := "images/cover." + cover.ext
		if err := writeEntry("OEBPS/cover.xhtml", zip.Deflate, []byte(b.coverXHTML(href))); err != nil {
			return nil, zipWriteError(err)
		}
		if err := writeEntry("OEBPS/"+href, zip.Deflate, cover.data); err != nil {
			return nil, zipWriteError(err)
		}
	}

	// (8) 内嵌图片（清洗 id + 冲突检查；条目名与渲染器 images/... 引用一致）。
	stems, err := b.imageEntryStems()
	if err != nil {
		return nil, err
	}
	for i, img := range b.Images {
		name := "OEBPS/images/" + stems[i] + "." + img.Ext
		if err := writeEntry(name, zip.Deflate, img.Bytes); err != nil {
			return nil, zipWriteError(err)
		}
	}

	// (9) 章节正文。
	for i, ch := range b.Chapters {
		name := fmt.Sprintf("OEBPS/chapter_%04d.xhtml", i+1)
		if err := writeEntry(name, zip.Deflate, []byte(b.chapterXHTML(ch))); err != nil {
			return nil, zipWriteError(err)
		}
	}

	if err := zw.Close(); err != nil {
		return nil, zipWriteError(err)
	}
	return buf.Bytes(), nil
}

// WriteFile 组装并原子写入指定路径（同目录临时文件 + rename）。
func (b *Book) WriteFile(path string) error {
	data, err := b.Bytes()
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("EPUB 文件写入失败: %w", err)
	}
	return nil
}

func zipWriteError(err error) error {
	return fmt.Errorf("EPUB zip 写入失败: %w", err)
}

// resolvedCover 解析封面位图：显式封面优先，否则按占位参数绘制 PNG。
func (b *Book) resolvedCover() *resolvedCover {
	if b.Cover != nil {
		return &resolvedCover{data: b.Cover.Bytes, ext: b.Cover.Ext}
	}
	if b.PlaceholderCover != nil {
		return &resolvedCover{data: RenderPlaceholderCover(*b.PlaceholderCover), ext: "png"}
	}
	return nil
}

type resolvedCover struct {
	data []byte
	ext  string
}

// imageEntryStems 返回内嵌图片条目名（不含扩展名）：清洗非法字符 + 查重 +
// 封面保留名检查。
func (b *Book) imageEntryStems() ([]string, error) {
	seen := make(map[string]struct{}, len(b.Images))
	stems := make([]string, len(b.Images))
	for i, img := range b.Images {
		stem := sanitizeImageID(img.ID)
		if stem == "cover" {
			return nil, &DuplicateImageError{Stem: stem}
		}
		if _, ok := seen[stem]; ok {
			return nil, &DuplicateImageError{Stem: stem}
		}
		seen[stem] = struct{}{}
		stems[i] = stem
	}
	return stems, nil
}

// contentOPF 生成 OEBPS/content.opf（EPUB 3.0 包描述）。
func (b *Book) contentOPF(coverExt string) string {
	var manifest strings.Builder
	if coverExt != "" {
		fmt.Fprintf(&manifest, "    <item id=\"cover-image\" href=\"images/cover.%s\" media-type=\"%s\" properties=\"cover-image\"/>\n", coverExt, imageMediaType(coverExt))
		manifest.WriteString("    <item id=\"cover-page\" href=\"cover.xhtml\" media-type=\"application/xhtml+xml\"/>\n")
	}
	manifest.WriteString("    <item id=\"nav\" href=\"nav.xhtml\" media-type=\"application/xhtml+xml\" properties=\"nav\"/>\n")
	manifest.WriteString("    <item id=\"ncx\" href=\"toc.ncx\" media-type=\"application/x-dtbncx+xml\"/>\n")
	manifest.WriteString("    <item id=\"css\" href=\"style.css\" media-type=\"text/css\"/>\n")
	for _, img := range b.Images {
		stem := sanitizeImageID(img.ID)
		fmt.Fprintf(&manifest, "    <item id=\"img-%s\" href=\"images/%s.%s\" media-type=\"%s\"/>\n", stem, stem, img.Ext, imageMediaType(img.Ext))
	}
	for i := range b.Chapters {
		n := i + 1
		fmt.Fprintf(&manifest, "    <item id=\"chapter-%d\" href=\"chapter_%04d.xhtml\" media-type=\"application/xhtml+xml\"/>\n", n, n)
	}

	var spine strings.Builder
	if coverExt != "" {
		spine.WriteString("    <itemref idref=\"cover-page\"/>\n")
	}
	for i := range b.Chapters {
		fmt.Fprintf(&spine, "    <itemref idref=\"chapter-%d\"/>\n", i+1)
	}

	creator := ""
	if strings.TrimSpace(b.Author) != "" {
		creator = "    <dc:creator>" + escapeXML(b.Author) + "</dc:creator>\n"
	}
	modified := time.Now().UTC().Format("2006-01-02T15:04:05") + "Z"

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="book-id">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:identifier id="book-id">urn:uuid:%s</dc:identifier>
    <dc:title>%s</dc:title>
%s    <dc:language>%s</dc:language>
    <meta property="dcterms:modified">%s</meta>
  </metadata>
  <manifest>
%s  </manifest>
  <spine toc="ncx">
%s  </spine>
</package>
`, escapeXML(b.UUID), escapeXML(b.Title), creator, escapeXML(b.Language), modified, manifest.String(), spine.String())
}

// navXHTML 生成 OEBPS/nav.xhtml（EPUB 3 目录）。
func (b *Book) navXHTML() string {
	var items strings.Builder
	for i, ch := range b.Chapters {
		fmt.Fprintf(&items, "      <li><a href=\"chapter_%04d.xhtml\">%s</a></li>\n", i+1, escapeXML(strings.TrimSpace(ch.Title)))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" xml:lang="%s" lang="%s">
  <head>
    <title>%s</title>
    <meta charset="utf-8"/>
  </head>
  <body>
    <nav epub:type="toc" id="toc">
      <h1>%s</h1>
      <ol>
%s      </ol>
    </nav>
  </body>
</html>
`, escapeXML(b.Language), escapeXML(b.Language), escapeXML(b.Title), escapeXML(b.Title), items.String())
}

// tocNCX 生成 OEBPS/toc.ncx（EPUB 2 兼容目录，旧阅读器用）。
func (b *Book) tocNCX() string {
	var points strings.Builder
	for i, ch := range b.Chapters {
		n := i + 1
		fmt.Fprintf(&points, `    <navPoint id="np-%d" playOrder="%d">
      <navLabel><text>%s</text></navLabel>
      <content src="chapter_%04d.xhtml"/>
    </navPoint>
`, n, n, escapeXML(strings.TrimSpace(ch.Title)), n)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">
  <head>
    <meta name="dtb:uid" content="urn:uuid:%s"/>
    <meta name="dtb:depth" content="1"/>
    <meta name="dtb:totalPageCount" content="0"/>
    <meta name="dtb:maxPageNumber" content="0"/>
  </head>
  <docTitle><text>%s</text></docTitle>
  <navMap>
%s  </navMap>
</ncx>
`, escapeXML(b.UUID), escapeXML(b.Title), points.String())
}

// coverXHTML 生成 OEBPS/cover.xhtml（全屏封面页；仅位图封面时生成）。
func (b *Book) coverXHTML(coverHref string) string {
	title := escapeXML(b.Title)
	lang := escapeXML(b.Language)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xml:lang="%s" lang="%s">
  <head>
    <title>%s</title>
    <meta charset="utf-8"/>
    <link rel="stylesheet" type="text/css" href="style.css"/>
  </head>
  <body class="cover-page">
    <div class="cover-wrap"><img src="%s" alt="%s"/></div>
  </body>
</html>
`, lang, lang, title, coverHref, title)
}

// chapterXHTML 包壳章节：head 引 style.css，body 嵌渲染好的片段。
func (b *Book) chapterXHTML(ch Chapter) string {
	title := escapeXML(strings.TrimSpace(ch.Title))
	lang := escapeXML(b.Language)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xml:lang="%s" lang="%s">
  <head>
    <title>%s</title>
    <meta charset="utf-8"/>
    <link rel="stylesheet" type="text/css" href="style.css"/>
  </head>
  <body>
%s
  </body>
</html>
`, lang, lang, title, ch.XHTMLBody)
}

// containerXML 指向 OPF（固定模板）。
const containerXML = `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`

// styleCSS 是导出产物内嵌样式，独立于前端 token 体系。
const styleCSS = `body { margin: 0 6%; line-height: 1.8; }
p { margin: 0 0 1em; }
h2 { font-size: 1.15em; font-weight: 700; line-height: 1.5; margin: 1.6em 0 0.8em; }
ruby rt { font-size: 0.55em; }
.page-break { page-break-before: always; break-before: page; }
.epub-image { margin: 1.5em 0; text-align: center; }
.epub-image img { max-width: 100%; height: auto; }
.epub-image-inline { max-height: 1.6em; vertical-align: middle; margin: 0 0.25em; }
.epub-placeholder { margin: 1.5em auto; padding: 1em 1.5em; border: 1px dashed #999; color: #666; font-size: 0.9em; text-align: center; }
.cover-page { margin: 0; text-align: center; }
.cover-page img { max-width: 100%; height: auto; }
`

// imageMediaType 把扩展名映射为图片 media-type。
func imageMediaType(ext string) string {
	switch strings.ToLower(ext) {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "svg":
		return "image/svg+xml"
	default:
		return "application/octet-stream"
	}
}

// sanitizeImageID 把图片 id 清洗为 zip 条目安全字符：ASCII 字母数字、- 与 _
// 之外全部替换为 _；空串回落 "_"。
func sanitizeImageID(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for _, c := range id {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// xmlEscaper 完成 XML / HTML 实体转义（文本与属性通用）。strings.Replacer 单遍
// 替换，& 不会被二次转义。
var xmlEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&#39;",
)

// escapeXML 转义 XML / HTML 文本与属性值。
func escapeXML(s string) string {
	return xmlEscaper.Replace(s)
}

// writeFileAtomic 在同目录写临时文件后 rename 提交，避免半截产物。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pixiv-tool-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// Windows 仅支持只读位；尽力对齐 Unix 0644，失败不阻断导出。
	_ = tmp.Chmod(0o644)
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = ""
	return nil
}
