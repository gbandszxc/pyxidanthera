package epub

import (
	"regexp"
	"strings"
)

// ImagePlaceholderText 是图片不可解析时的占位文案（与前端契约一致）。
const ImagePlaceholderText = "〔图片占位〕"

// unicodeWhitespaceClass 对齐 Rust 正则 \s（Unicode White_Space）；Go 的 \s 只
// 覆盖 ASCII，故显式列出，避免全角空格分隔的链接标记匹配失败。
const unicodeWhitespaceClass = `[\x{0009}-\x{000D}\x{0020}\x{0085}\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}]`

// inlineRE 行内标记合并正则，一次扫描，顺序即优先级（对齐前端 NovelContent.vue
// 的 INLINE_RE）：
//  1. 注音 [rb:显示>注音]（容忍旧格式 / 分隔）；
//  2. 图片 [uploadedimage:id] / [pixivimage:id] / [pixivimage:id-N]；
//  3. 链接 [[jumpuri:文字 > URL]]（双层方括号，容忍单层旧式）；
//  4. 跳转 [jump:N] / [jumpurl:...]（匹配后直接丢弃）。
var inlineRE = regexp.MustCompile(
	`\[rb:(?P<rb_inner>[^>\]]+>[^\]]+|[^/\]]+/[^\]]+)\]` +
		`|\[(?:pixivimage|uploadedimage):(?P<img_id>[^\]]*)\]` +
		`|\[\[?jumpuri:(?P<j_label>[^>\]]*?)` + unicodeWhitespaceClass + `*>` + unicodeWhitespaceClass + `*(?P<j_url>[^\]]+?)` + unicodeWhitespaceClass + `*\]\]?` +
		`|\[(?:jump|jumpurl):[^\]]*\]`,
)

// chapterLineRE 匹配整行章节标题 [chapter:X]。
var chapterLineRE = regexp.MustCompile(`^\[chapter:(.*)\]$`)

// jumpLineRE 匹配整行跳转标记 [jump:N] / [jumpurl:...]。
var jumpLineRE = regexp.MustCompile(`^\[(?:jump|jumpurl):[^\]]*\]$`)

type segmentKind uint8

const (
	segText segmentKind = iota
	segRuby
	segImage
	segLink
)

// segment 是行内片段；fileOK 为 false 表示图片 id 不可解析。
type segment struct {
	kind   segmentKind
	text   string
	ruby   string
	file   string
	fileOK bool
	url    string
}

// RenderXHTMLBody 把 pixiv 小说原文渲染为 XHTML body 片段（不含 html 外壳，
// 组装器包壳）。resolve 把标记 id 映射为 OEBPS/images/ 下的条目文件名；
// resolve 为 nil 时所有图片渲染为占位。
//
// 转换口径：整行 [chapter:X] → h2；整行 [newpage] → 分页 div；[rb:A>B]
// （容忍 A/B 旧分隔）→ ruby；[[jumpuri:文字 > URL]] → a；[jump:*] /
// [jumpurl:*] 删除；整行图片标记 → 块级 img 或占位块；混排段落内联 img 或
// 占位文本；其余逐行 p，空行折叠为段距；全部文本经 HTML 实体转义。
func RenderXHTMLBody(content string, resolve ImageResolver) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	out := make([]string, 0, 16)

	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			// 连续空行折叠为段距：不输出任何空块。
			continue
		}
		if m := chapterLineRE.FindStringSubmatch(line); m != nil {
			title := strings.TrimSpace(m[1])
			if title != "" {
				out = append(out, "<h2>"+escapeXML(title)+"</h2>")
			}
			continue
		}
		if line == "[newpage]" {
			out = append(out, `<div class="page-break"></div>`)
			continue
		}
		if jumpLineRE.MatchString(line) {
			continue
		}

		segs := parseInline(line, resolve)
		if len(segs) == 0 {
			continue
		}
		onlyImages := true
		for _, s := range segs {
			if s.kind != segImage {
				onlyImages = false
				break
			}
		}
		if onlyImages {
			// 整行只有图片标记 → 每图一个块级 div。
			for _, s := range segs {
				out = append(out, renderImageBlock(s))
			}
			continue
		}
		inner := renderSegments(segs)
		// 纯标记行剔除标记后可能只剩空白 → 不输出空段。
		if strings.TrimSpace(inner) != "" {
			out = append(out, "<p>"+inner+"</p>")
		}
	}
	return strings.Join(out, "\n")
}

// parseInline 单次扫描：rb → image → jumpuri → jump（丢弃），其余文本原样。
func parseInline(line string, resolve ImageResolver) []segment {
	var segs []segment
	var plain strings.Builder
	last := 0
	for _, m := range inlineRE.FindAllStringSubmatchIndex(line, -1) {
		start, end := m[0], m[1]
		if start > last {
			plain.WriteString(line[last:start])
		}
		last = end
		// 标记前的累积文本先落为一个文本段，保持「文本 / 标记」交替顺序。
		if plain.Len() > 0 {
			segs = append(segs, segment{kind: segText, text: plain.String()})
			plain.Reset()
		}
		switch {
		case m[2] >= 0: // rb_inner
			inner := line[m[2]:m[3]]
			var text, ruby string
			if base, rt, ok := strings.Cut(inner, ">"); ok {
				text, ruby = base, rt
			} else if base, rt, ok := strings.Cut(inner, "/"); ok {
				text, ruby = base, rt
			} else {
				text, ruby = inner, ""
			}
			segs = append(segs, segment{kind: segRuby, text: text, ruby: ruby})
		case m[4] >= 0: // img_id
			id := strings.TrimSpace(line[m[4]:m[5]])
			fileName, ok := "", false
			if resolve != nil {
				fileName, ok = resolve(id)
			}
			segs = append(segs, segment{kind: segImage, file: fileName, fileOK: ok})
		case m[8] >= 0: // j_url（j_label 允许为空）
			label := strings.TrimSpace(line[m[6]:m[7]])
			url := strings.TrimSpace(line[m[8]:m[9]])
			text := label
			if text == "" {
				text = url
			}
			segs = append(segs, segment{kind: segLink, text: text, url: url})
		}
		// jump 分支：无命名捕获，直接丢弃（不产生任何段）。
	}
	if last < len(line) {
		plain.WriteString(line[last:])
	}
	if plain.Len() > 0 {
		segs = append(segs, segment{kind: segText, text: plain.String()})
	}
	return segs
}

// renderImageBlock 渲染整行图片：解析成功 → 居中图；失败 → 占位块。
func renderImageBlock(seg segment) string {
	if seg.fileOK {
		return `<div class="epub-image"><img src="images/` + escapeXML(seg.file) + `" alt=""/></div>`
	}
	return `<div class="epub-placeholder">` + ImagePlaceholderText + `</div>`
}

// renderSegments 渲染段落级片段（全部经实体转义）。
func renderSegments(segs []segment) string {
	var out strings.Builder
	for _, seg := range segs {
		switch seg.kind {
		case segText:
			out.WriteString(escapeXML(seg.text))
		case segRuby:
			out.WriteString("<ruby>")
			out.WriteString(escapeXML(seg.text))
			out.WriteString("<rt>")
			out.WriteString(escapeXML(seg.ruby))
			out.WriteString("</rt></ruby>")
		case segImage:
			if seg.fileOK {
				out.WriteString(`<img class="epub-image-inline" src="images/`)
				out.WriteString(escapeXML(seg.file))
				out.WriteString(`" alt=""/>`)
			} else {
				// 混排段落里解析失败的图：不占块，退化为占位文本。
				out.WriteString(ImagePlaceholderText)
			}
		case segLink:
			out.WriteString(`<a href="`)
			out.WriteString(escapeXML(seg.url))
			out.WriteString(`">`)
			out.WriteString(escapeXML(seg.text))
			out.WriteString(`</a>`)
		}
	}
	return out.String()
}
