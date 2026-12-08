package epub

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// 封面尺寸 1000×1414（1:1.414 书籍比例）。
const (
	coverWidth  = 1000
	coverHeight = 1414
)

// 印章（顶部「小说」细线框）。
const (
	sealSize = 36.0
	sealBoxW = 124
	sealBoxH = 64
)

// 标题：自动缩字号、最多 3 行、行高 1.4。
const (
	titleMaxSize    = 72.0
	titleMinSize    = 36.0
	titleSizeStep   = 8.0
	titleMaxLines   = 3
	titleLineHeight = 1.4
)

// 作者名基础字号与超宽时缩到的下限。
const (
	authorSize    = 28.0
	authorMinSize = 20.0
)

const (
	contentMargin    = 90.0
	sealCenterYRatio = 0.12
	titleTopRatio    = 0.35
	dividerGap       = 56.0
	authorGap        = 40.0
	dividerHalfW     = 200.0
)

var (
	// 白 50%（印章框与印章文字）；白 20% 分割线。
	sealColor    = color.RGBA{R: 255, G: 255, B: 255, A: 128}
	dividerColor = color.RGBA{R: 255, G: 255, B: 255, A: 51}
)

type coverTheme struct {
	bg   color.RGBA
	text color.RGBA
}

// bookThemes 移植前端 HistoryView.vue BOOK_THEMES 五色板（bg, text）。
var bookThemes = [...]coverTheme{
	// 藏青
	{bg: color.RGBA{R: 0x1e, G: 0x3a, B: 0x5f, A: 255}, text: color.RGBA{R: 0xf0, G: 0xf4, B: 0xf8, A: 255}},
	// 黛绿
	{bg: color.RGBA{R: 0x2d, G: 0x4a, B: 0x3e, A: 255}, text: color.RGBA{R: 0xf2, G: 0xf7, B: 0xf4, A: 255}},
	// 绯木
	{bg: color.RGBA{R: 0x52, G: 0x32, B: 0x32, A: 255}, text: color.RGBA{R: 0xfd, G: 0xf5, B: 0xf5, A: 255}},
	// 玄黑
	{bg: color.RGBA{R: 0x36, G: 0x36, B: 0x36, A: 255}, text: color.RGBA{R: 0xf5, G: 0xf5, B: 0xf5, A: 255}},
	// 琥珀
	{bg: color.RGBA{R: 0x4a, G: 0x3c, B: 0x28, A: 255}, text: color.RGBA{R: 0xfa, G: 0xf6, B: 0xed, A: 255}},
}

// themeForSeed 按 seed_id 绝对值取模取主题（对齐前端 Math.abs(id) % 5）。
func themeForSeed(seedID int64) coverTheme {
	u := uint64(seedID)
	if seedID < 0 {
		u = -u
	}
	return bookThemes[u%uint64(len(bookThemes))]
}

// SystemFontCandidates 返回当前平台的系统字体候选路径，按序取第一个可用；
// TTC 取 index 0，全部缺失时占位封面降级为纯底色 + 印章框。
func SystemFontCandidates() []string {
	switch runtime.GOOS {
	case "windows":
		base := `C:\Windows\Fonts`
		return []string{
			filepath.Join(base, "msyh.ttc"),
			filepath.Join(base, "simhei.ttf"),
			filepath.Join(base, "simsun.ttc"),
		}
	case "darwin":
		return []string{
			"/System/Library/Fonts/PingFang.ttc",
			"/Library/Fonts/Arial Unicode.ttf",
		}
	default:
		return []string{
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
		}
	}
}

// RenderPlaceholderCover 用系统字体候选绘制占位封面 PNG（1000×1414）。
func RenderPlaceholderCover(spec PlaceholderCoverSpec) []byte {
	return RenderPlaceholderCoverWithFonts(spec, SystemFontCandidates())
}

// RenderPlaceholderCoverWithFonts 按候选路径绘制占位封面 PNG。布局：顶部 12%
// 处「小说」印章式细线框 → 中部标题（自动缩字号、最多 3 行）→ 白色半透明
// 分割线 → 作者名。字体候选全部不可用 → 只画底色与印章框（无文字、无分割线）。
func RenderPlaceholderCoverWithFonts(spec PlaceholderCoverSpec, fontCandidates []string) []byte {
	return renderPlaceholderCover(spec, loadFirstFont(fontCandidates))
}

// renderPlaceholderCover 是纯绘制入口，字体已加载；f 为 nil 时走无字降级路径。
func renderPlaceholderCover(spec PlaceholderCoverSpec, f *sfnt.Font) []byte {
	theme := themeForSeed(spec.SeedID)
	canvas := image.NewRGBA(image.Rect(0, 0, coverWidth, coverHeight))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(theme.bg), image.Point{}, draw.Src)

	// 印章框恒画，居中于顶部 12% 高度处。
	sealCX := int(math.Round(float64(coverWidth) / 2))
	sealCY := int(math.Round(float64(coverHeight) * sealCenterYRatio))
	bx0, by0 := sealCX-sealBoxW/2, sealCY-sealBoxH/2
	bx1, by1 := sealCX+sealBoxW/2, sealCY+sealBoxH/2
	strokeRect(canvas, bx0, by0, bx1, by1, sealColor)

	if f != nil {
		if sealFace := newFaceOrNil(f, sealSize); sealFace != nil {
			drawCenteredText(canvas, sealFace, "小说", float64(sealCX), float64(sealCY), sealColor)
		}

		availWidth := float64(coverWidth) - contentMargin*2.0

		// 标题：从 72px 逐档缩到 36px，取第一个 ≤3 行的字号；仍超则按 36px 硬截 3 行。
		titleSize := titleMaxSize
		titleFace := newFaceOrNil(f, titleSize)
		if titleFace != nil {
			lines := wrapTextByWidth(titleFace, spec.Title, availWidth)
			for len(lines) > titleMaxLines && titleSize > titleMinSize {
				titleSize = math.Max(titleSize-titleSizeStep, titleMinSize)
				nextFace := newFaceOrNil(f, titleSize)
				if nextFace == nil {
					break
				}
				titleFace = nextFace
				lines = wrapTextByWidth(titleFace, spec.Title, availWidth)
			}
			if len(lines) > titleMaxLines {
				lines = lines[:titleMaxLines]
			}

			titleTop := float64(coverHeight) * titleTopRatio
			lineH := titleSize * titleLineHeight
			for i, line := range lines {
				lineTop := titleTop + float64(i)*lineH
				left := (float64(coverWidth) - textWidth(titleFace, line)) / 2
				drawTextLine(canvas, titleFace, line, left, lineTop+baselineOffset(titleFace, lineH), theme.text)
			}

			// 分割线（白色 20%，1px，居中，位于标题块下方）。
			dividerY := int(math.Round(titleTop + float64(len(lines))*lineH + dividerGap))
			cx0 := int(math.Round((float64(coverWidth) - dividerHalfW*2.0) / 2))
			cx1 := cx0 + int(math.Round(dividerHalfW*2.0))
			fillRect(canvas, cx0, dividerY, cx1, dividerY, dividerColor)

			// 作者名（分割线下方；超宽自动缩字号到下限，仍超则画布裁切）。
			size := authorSize
			authorFace := newFaceOrNil(f, size)
			if authorFace != nil {
				for size > authorMinSize && textWidth(authorFace, spec.Author) > availWidth {
					size -= 4.0
					nextFace := newFaceOrNil(f, size)
					if nextFace == nil {
						break
					}
					authorFace = nextFace
				}
				authorTop := float64(dividerY) + authorGap
				drawCenteredText(canvas, authorFace, spec.Author, float64(coverWidth)/2, authorTop, theme.text)
			}
		}
	}

	var buf bytes.Buffer
	// 内存缓冲写入不会失败；PNG 编码 RGBA 无其它错误路径。
	_ = png.Encode(&buf, canvas)
	return buf.Bytes()
}

// loadFirstFont 按候选路径顺序加载第一个可用字体（TTC 取 index 0，失败继续）。
func loadFirstFont(candidates []string) *sfnt.Font {
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if coll, err := sfnt.ParseCollection(data); err == nil && coll.NumFonts() > 0 {
			if f, err := coll.Font(0); err == nil {
				return f
			}
			continue
		}
		if f, err := sfnt.Parse(data); err == nil {
			return f
		}
	}
	return nil
}

// newFaceOrNil 创建指定像素字号的面；字体不可用时返回 nil，由调用方跳过绘制。
func newFaceOrNil(f *sfnt.Font, size float64) font.Face {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil
	}
	return face
}

// faceMetrics 返回字体升降部（像素，descent 为正值）。
func faceMetrics(f font.Face) (ascent, descent float64) {
	m := f.Metrics()
	return float64(m.Ascent) / 64, float64(m.Descent) / 64
}

// textWidth 返回文本像素宽（含 kerning）。
func textWidth(f font.Face, text string) float64 {
	return float64(font.MeasureString(f, text)) / 64
}

// wrapTextByWidth 贪心逐字符折行（CJK 按字符断行即可）；返回行数可能超过
// maxLines，截断由调用方决定。
func wrapTextByWidth(f font.Face, text string, maxWidth float64) []string {
	lines := make([]string, 0, 3)
	var cur strings.Builder
	curWidth := 0.0
	prev := rune(-1)
	for _, r := range text {
		adv, _ := f.GlyphAdvance(r)
		advance := float64(adv) / 64
		// 换行判断先于 kern 累计：新行首字不携带上一行末字的 kern。
		if cur.Len() > 0 && curWidth+advance > maxWidth {
			lines = append(lines, cur.String())
			cur.Reset()
			curWidth = 0.0
			prev = -1
		}
		if prev >= 0 {
			advance += float64(f.Kern(prev, r)) / 64
		}
		cur.WriteRune(r)
		curWidth += advance
		prev = r
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}
	return lines
}

// baselineOffset 返回指定行框高度内基线距行顶的偏移（按升降部垂直居中）。
func baselineOffset(f font.Face, lineHeight float64) float64 {
	ascent, descent := faceMetrics(f)
	return (lineHeight-(ascent+descent))/2.0 + ascent
}

// drawTextLine 以 left 为起点、baseline 为基线画一行文字。
func drawTextLine(dst *image.RGBA, f font.Face, text string, left, baseline float64, c color.RGBA) {
	if text == "" {
		return
	}
	d := font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(c),
		Face: f,
		Dot:  fixedPoint(left, baseline),
	}
	d.DrawString(text)
}

// drawCenteredText 水平居中画一行文字，垂直以字形中轴对齐 centerY。
func drawCenteredText(dst *image.RGBA, f font.Face, text string, centerX, centerY float64, c color.RGBA) {
	left := centerX - textWidth(f, text)/2
	ascent, descent := faceMetrics(f)
	drawTextLine(dst, f, text, left, centerY+(ascent+descent)/2, c)
}

// fillRect 以包含边界的方式填充矩形（对齐 Rust 的 hline / vline 端点）。
func fillRect(dst *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	if x0 > x1 {
		x0, x1 = x1, x0
	}
	if y0 > y1 {
		y0, y1 = y1, y0
	}
	draw.Draw(dst, image.Rect(x0, y0, x1+1, y1+1), image.NewUniform(c), image.Point{}, draw.Over)
}

// strokeRect 画 1px 矩形描边（四边含端点，角落两次混合，与 Rust 一致）。
func strokeRect(dst *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	fillRect(dst, x0, y0, x1, y0, c)
	fillRect(dst, x0, y1, x1, y1, c)
	fillRect(dst, x0, y0, x0, y1, c)
	fillRect(dst, x1, y0, x1, y1, c)
}

// fixedPoint 把像素坐标转换为 fixed.Int26_6 点（四舍五入到 1/64 像素）。
func fixedPoint(x, y float64) fixed.Point26_6 {
	return fixed.Point26_6{
		X: fixed.Int26_6(math.Round(x * 64)),
		Y: fixed.Int26_6(math.Round(y * 64)),
	}
}
