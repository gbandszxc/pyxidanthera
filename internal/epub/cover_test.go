package epub

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

func decodeCover(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("占位封面不是合法 PNG：%v", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != coverWidth || bounds.Dy() != coverHeight {
		t.Fatalf("封面尺寸为 %dx%d，期望 %dx%d", bounds.Dx(), bounds.Dy(), coverWidth, coverHeight)
	}
	return img
}

func pixel(img image.Image, x, y int) color.RGBA {
	return color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
}

func sameRGB(a, b color.RGBA) bool {
	return a.R == b.R && a.G == b.G && a.B == b.B
}

func coverSpec() PlaceholderCoverSpec {
	return PlaceholderCoverSpec{
		Title:  "很长很长的小说标题必须自动缩小字号来适应画布宽度限制",
		Author: "作者名",
		SeedID: -3, // |−3| % 5 = 3 → 玄黑
	}
}

// TestPlaceholderCoverPNGDimensions 保护 1000×1414 与 PNG 可解码（系统候选
// 存在时走有字路径，否则走无字路径；两条路径都必须产出合法 PNG）。
func TestPlaceholderCoverPNGDimensions(t *testing.T) {
	data := RenderPlaceholderCover(coverSpec())
	decodeCover(t, data)
}

// TestPlaceholderCoverWithoutFontIsPlainWithSealBox 保护无字体降级：只有底色
// 与印章框，标题区不得出现文字或分割线。
func TestPlaceholderCoverWithoutFontIsPlainWithSealBox(t *testing.T) {
	data := RenderPlaceholderCoverWithFonts(coverSpec(), []string{"Z:/__definitely_missing_font__.ttc"})
	img := decodeCover(t, data)
	theme := themeForSeed(-3)

	// 底色 = seed -3 → 主题 3（玄黑 #363636）。
	if got := pixel(img, 500, 700); !sameRGB(got, theme.bg) {
		t.Errorf("标题区中心像素为 %v，期望底色 %v", got, theme.bg)
	}

	// 标题区（避开印章与分割线）不得出现文字像素。
	nonBg := 0
	for y := 500; y < 800; y += 7 {
		for x := 250; x < 750; x += 7 {
			if got := pixel(img, x, y); !sameRGB(got, theme.bg) {
				nonBg++
			}
		}
	}
	if nonBg != 0 {
		t.Errorf("无字体路径标题区出现 %d 个非底色像素", nonBg)
	}

	// 印章框仍存在（左侧框线 x = 500 - 124/2 = 438，中线 y = 170）。
	if got := pixel(img, 438, 170); sameRGB(got, theme.bg) {
		t.Errorf("印章框线应覆盖底色，得到 %v", got)
	}
}

// TestPlaceholderCoverWithFontPaintsTitle 用内嵌 Go Regular 字体确定性验证
// 有字路径（不依赖本机系统字体），标题区必须出现文字像素。
func TestPlaceholderCoverWithFontPaintsTitle(t *testing.T) {
	f, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		t.Fatalf("解析测试字体：%v", err)
	}
	spec := PlaceholderCoverSpec{Title: "Cover Title Sample", Author: "Author", SeedID: -3}
	img := decodeCover(t, renderPlaceholderCover(spec, f))
	theme := themeForSeed(-3)

	ink := 0
	for y := 500; y < 640; y += 3 {
		for x := 250; x < 750; x += 3 {
			if got := pixel(img, x, y); !sameRGB(got, theme.bg) {
				ink++
			}
		}
	}
	if ink == 0 {
		t.Error("有字体路径标题区未绘制任何文字像素")
	}
}
