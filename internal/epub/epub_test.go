package epub

import (
	"archive/zip"
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"regexp"
	"strings"
	"testing"
)

// tinyPNG 生成 2×2 红绿蓝白 PNG。
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	img.SetRGBA(1, 0, color.RGBA{G: 255, A: 255})
	img.SetRGBA(0, 1, color.RGBA{B: 255, A: 255})
	img.SetRGBA(1, 1, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("生成测试 PNG：%v", err)
	}
	return buf.Bytes()
}

func sampleBook(t *testing.T) *Book {
	t.Helper()
	return &Book{
		Title:    "雨夜的故事",
		Author:   "作者名",
		Language: "zh-CN",
		UUID:     "3fa85f64-5717-4562-b3fc-2c963f66afa6",
		Chapters: []Chapter{
			{Title: "第一章", XHTMLBody: "<p>第一段</p>"},
			{Title: "第二章", XHTMLBody: "<h2>节</h2>"},
		},
		Cover: &CoverImage{Bytes: []byte{0xFF, 0xD8, 0xFF, 0xE0}, Ext: "jpg"},
		Images: []EmbeddedImage{
			{ID: "9001", Bytes: tinyPNG(t), Ext: "png"},
			{ID: "9002", Bytes: tinyPNG(t), Ext: "png"},
		},
	}
}

func openZip(t *testing.T, data []byte) *zip.Reader {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("EPUB 不是合法 zip：%v", err)
	}
	return zr
}

func readEntry(t *testing.T, zr *zip.Reader, name string) []byte {
	t.Helper()
	rc, err := zr.Open(name)
	if err != nil {
		t.Fatalf("读取条目 %s：%v", name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("读取条目内容 %s：%v", name, err)
	}
	return data
}

// TestEPUBAssemblyRoundtrip 保护容器结构不变量：条目顺序、mimetype 无压缩、
// 目录/正文条目齐全、OPF 引用全部可解析、nav / ncx 收录章节。
func TestEPUBAssemblyRoundtrip(t *testing.T) {
	data, err := sampleBook(t).Bytes()
	if err != nil {
		t.Fatalf("组装失败：%v", err)
	}
	zr := openZip(t, data)

	// 条目顺序：mimetype 必须首个且 Stored 无压缩。
	if got := zr.File[0].Name; got != "mimetype" {
		t.Fatalf("首条目为 %q，期望 mimetype", got)
	}
	if zr.File[0].Method != zip.Store {
		t.Errorf("mimetype 压缩方法为 %d，期望 Store", zr.File[0].Method)
	}
	if got := string(readEntry(t, zr, "mimetype")); got != "application/epub+zip" {
		t.Errorf("mimetype 内容为 %q", got)
	}

	// 条目顺序固定（与 Rust 组装器一致）。
	wantOrder := []string{
		"mimetype",
		"META-INF/container.xml",
		"OEBPS/content.opf",
		"OEBPS/nav.xhtml",
		"OEBPS/toc.ncx",
		"OEBPS/style.css",
		"OEBPS/cover.xhtml",
		"OEBPS/images/cover.jpg",
		"OEBPS/images/9001.png",
		"OEBPS/images/9002.png",
		"OEBPS/chapter_0001.xhtml",
		"OEBPS/chapter_0002.xhtml",
	}
	if len(zr.File) != len(wantOrder) {
		t.Fatalf("条目数 %d，期望 %d：%v", len(zr.File), len(wantOrder), entryNames(zr))
	}
	for i, name := range wantOrder {
		if zr.File[i].Name != name {
			t.Errorf("条目 %d 为 %q，期望 %q", i, zr.File[i].Name, name)
		}
	}

	// 章节与图片条目内容。
	ch1 := string(readEntry(t, zr, "OEBPS/chapter_0001.xhtml"))
	if !strings.Contains(ch1, "<p>第一段</p>") || !strings.Contains(ch1, "style.css") {
		t.Errorf("章节内容错误：%q", ch1)
	}
	coverBytes := readEntry(t, zr, "OEBPS/images/cover.jpg")
	if !bytes.Equal(coverBytes, []byte{0xFF, 0xD8, 0xFF, 0xE0}) {
		t.Errorf("封面字节未原样写入")
	}
	if got := readEntry(t, zr, "OEBPS/images/9001.png"); !bytes.Equal(got, tinyPNG(t)) {
		t.Errorf("内嵌图字节未原样写入")
	}

	// OPF 引用与实际条目一致：提取全部 href 属性逐一回查 zip。
	opf := string(readEntry(t, zr, "OEBPS/content.opf"))
	hrefRE := regexp.MustCompile(`href="([^"]+)"`)
	for _, m := range hrefRE.FindAllStringSubmatch(opf, -1) {
		path := "OEBPS/" + m[1]
		if _, err := zr.Open(path); err != nil {
			t.Errorf("OPF 引用 %q 在 zip 中不存在（应为 %s）", m[1], path)
		}
	}
	for _, want := range []string{
		"<dc:title>雨夜的故事</dc:title>",
		"<dc:creator>作者名</dc:creator>",
		"<dc:language>zh-CN</dc:language>",
		"urn:uuid:3fa85f64-5717-4562-b3fc-2c963f66afa6",
		`properties="cover-image"`,
		`properties="nav"`,
		`media-type="image/jpeg"`,
		`media-type="image/png"`,
		"dcterms:modified",
	} {
		if !strings.Contains(opf, want) {
			t.Errorf("OPF 缺少 %q", want)
		}
	}
	// spine：封面页在首。
	spineStart := strings.Index(opf, "<spine")
	if spineStart < 0 {
		t.Fatal("OPF 缺少 spine")
	}
	spine := opf[spineStart:]
	if coverPos, chPos := strings.Index(spine, "cover-page"), strings.Index(spine, "chapter-1"); coverPos < 0 || chPos < 0 || coverPos > chPos {
		t.Errorf("spine 顺序错误（cover=%d chapter1=%d）：%s", coverPos, chPos, spine)
	}

	// nav.xhtml 收录全部章节链接。
	nav := string(readEntry(t, zr, "OEBPS/nav.xhtml"))
	if !strings.Contains(nav, `href="chapter_0001.xhtml">第一章</a>`) || !strings.Contains(nav, `href="chapter_0002.xhtml">第二章</a>`) {
		t.Errorf("nav 目录不完整：%q", nav)
	}
	// toc.ncx 收录全部 navPoint。
	ncx := string(readEntry(t, zr, "OEBPS/toc.ncx"))
	if n := strings.Count(ncx, "<navPoint"); n != 2 {
		t.Errorf("ncx navPoint 数量为 %d，期望 2", n)
	}
}

func entryNames(zr *zip.Reader) []string {
	names := make([]string, len(zr.File))
	for i, f := range zr.File {
		names[i] = f.Name
	}
	return names
}

func TestEPUBWithoutCoverHasNoCoverPage(t *testing.T) {
	book := sampleBook(t)
	book.Cover = nil
	book.PlaceholderCover = nil
	data, err := book.Bytes()
	if err != nil {
		t.Fatalf("组装失败：%v", err)
	}
	zr := openZip(t, data)
	for _, name := range entryNames(zr) {
		if strings.Contains(name, "cover") {
			t.Errorf("无封面时不得出现 cover 条目：%q", name)
		}
	}
	opf := string(readEntry(t, zr, "OEBPS/content.opf"))
	if strings.Contains(opf, "cover-image") {
		t.Error("无封面时 OPF 不应声明 cover-image")
	}
	spineStart := strings.Index(opf, "<spine")
	if spineStart < 0 || !strings.Contains(opf[spineStart:], "chapter-1") {
		t.Errorf("spine 首项应为第一章：%q", opf[spineStart:])
	}
}

func TestEPUBPlaceholderCoverGeneratedWhenNoExplicitCover(t *testing.T) {
	book := sampleBook(t)
	book.Cover = nil
	book.PlaceholderCover = &PlaceholderCoverSpec{Title: "占位封面书", Author: "作者", SeedID: 1}
	data, err := book.Bytes()
	if err != nil {
		t.Fatalf("组装失败：%v", err)
	}
	zr := openZip(t, data)
	if _, err := zr.Open("OEBPS/cover.xhtml"); err != nil {
		t.Errorf("缺少 cover.xhtml：%v", err)
	}
	cover := readEntry(t, zr, "OEBPS/images/cover.png")
	if len(cover) < 8 || !bytes.Equal(cover[:8], []byte("\x89PNG\r\n\x1a\n")) {
		t.Errorf("占位封面不是 PNG：% x", cover[:min(len(cover), 8)])
	}
}

func TestEPUBDuplicateImageIDRejected(t *testing.T) {
	cases := []struct {
		name  string
		image EmbeddedImage
		stem  string
	}{
		{"重复 id", EmbeddedImage{ID: "9001", Bytes: tinyPNG(t), Ext: "png"}, "9001"},
		{"封面保留名", EmbeddedImage{ID: "cover", Bytes: tinyPNG(t), Ext: "png"}, "cover"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			book := sampleBook(t)
			book.Images = append(book.Images, tc.image)
			_, err := book.Bytes()
			var dup *DuplicateImageError
			if !errors.As(err, &dup) || dup.Stem != tc.stem {
				t.Fatalf("得到 %v，期望 DuplicateImageError(%q)", err, tc.stem)
			}
			if want := "内嵌图片 id 冲突: " + tc.stem; err.Error() != want {
				t.Errorf("错误文案为 %q，期望 %q", err.Error(), want)
			}
		})
	}
}

// TestSanitizeImageID 保护 zip 条目名清洗口径（与 crawler 的 epub_image_stem 同源）。
func TestSanitizeImageID(t *testing.T) {
	cases := []struct{ in, want string }{
		{"9001", "9001"},
		{"9001-2", "9001-2"},
		{"a b/c", "a_b_c"},
		{"", "_"},
		{"封面", "__"},
	}
	for _, tc := range cases {
		if got := sanitizeImageID(tc.in); got != tc.want {
			t.Errorf("sanitizeImageID(%q)=%q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestEPUBImageIDSanitizedConsistently 保证 zip 条目名与 OPF 引用使用同一清洗结果。
func TestEPUBImageIDSanitizedConsistently(t *testing.T) {
	book := sampleBook(t)
	book.Cover = nil
	book.Images = []EmbeddedImage{{ID: "a b/c", Bytes: tinyPNG(t), Ext: "png"}}
	data, err := book.Bytes()
	if err != nil {
		t.Fatalf("组装失败：%v", err)
	}
	zr := openZip(t, data)
	if _, err := zr.Open("OEBPS/images/a_b_c.png"); err != nil {
		t.Fatalf("清洗后的条目不存在：%v", err)
	}
	opf := string(readEntry(t, zr, "OEBPS/content.opf"))
	if !strings.Contains(opf, `href="images/a_b_c.png"`) {
		t.Errorf("OPF 未引用清洗后的条目名：%q", opf)
	}
}
