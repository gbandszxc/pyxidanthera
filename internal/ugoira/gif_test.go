package ugoira

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	gifRed  = color.RGBA{R: 255, A: 255}
	gifBlue = color.RGBA{B: 255, A: 255}
)

// pngFrame 生成 2×3 纯色 PNG（与 Rust 单测同尺寸）。
func pngFrame(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 3))
	for y := range 3 {
		for x := range 2 {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

func decodeAnimation(t *testing.T, data []byte) *gif.GIF {
	t.Helper()
	animation, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("解码 GIF 失败: %v", err)
	}
	return animation
}

func assertPixel(t *testing.T, frame *image.Paletted, want color.RGBA) {
	t.Helper()
	gotR, gotG, gotB, _ := frame.At(0, 0).RGBA()
	wantR, wantG, wantB, _ := want.RGBA()
	if gotR != wantR || gotG != wantG || gotB != wantB {
		t.Errorf("像素 = (%d,%d,%d)，期望 (%d,%d,%d)", gotR, gotG, gotB, wantR, wantG, wantB)
	}
}

func TestEncodeGIFFromZipUsesFrameOrderDelaysAndDisposal(t *testing.T) {
	zipBytes := buildZip(t,
		zipEntry{"red.png", pngFrame(t, gifRed)},
		zipEntry{"blue.png", pngFrame(t, gifBlue)},
	)
	frames := []Frame{
		{File: "blue.png", Delay: 46},
		{File: "red.png", Delay: 120},
	}
	data, err := EncodeGIFFromZip(zipBytes, frames)
	if err != nil {
		t.Fatalf("编码 GIF 失败: %v", err)
	}
	if !bytes.HasPrefix(data, []byte("GIF89a")) {
		t.Fatalf("GIF 头 = %q", data[:6])
	}
	animation := decodeAnimation(t, data)
	if animation.Config.Width != 2 || animation.Config.Height != 3 {
		t.Fatalf("尺寸 = %dx%d，期望 2x3", animation.Config.Width, animation.Config.Height)
	}
	if len(animation.Image) != 2 {
		t.Fatalf("帧数 = %d，期望 2", len(animation.Image))
	}
	assertPixel(t, animation.Image[0], gifBlue)
	assertPixel(t, animation.Image[1], gifRed)
	if animation.Delay[0] != 5 || animation.Delay[1] != 12 {
		t.Errorf("delay = %v，期望 [5 12]", animation.Delay)
	}
	for i, disposal := range animation.Disposal {
		if disposal != gif.DisposalBackground {
			t.Errorf("第 %d 帧 disposal = %d，期望 %d", i, disposal, gif.DisposalBackground)
		}
	}
	if animation.LoopCount != 0 {
		t.Errorf("循环次数 = %d，期望 0（无限）", animation.LoopCount)
	}
}

func TestEncodeGIFReadsCachedFrames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "blue.png"), pngFrame(t, gifBlue), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "red.png"), pngFrame(t, gifRed), 0o644); err != nil {
		t.Fatal(err)
	}
	frames := &Frames{
		ArtworkID: 7,
		Dir:       dir,
		Items: []Frame{
			{File: "blue.png", Delay: 46},
			{File: "red.png", Delay: 120},
		},
	}
	data, err := EncodeGIF(frames)
	if err != nil {
		t.Fatalf("编码 GIF 失败: %v", err)
	}
	animation := decodeAnimation(t, data)
	assertPixel(t, animation.Image[0], gifBlue)
	assertPixel(t, animation.Image[1], gifRed)
	if animation.Delay[0] != 5 || animation.Delay[1] != 12 {
		t.Errorf("delay = %v", animation.Delay)
	}
}

func TestGIFDelayClamp(t *testing.T) {
	png := pngFrame(t, gifRed)
	frames := []Frame{
		{File: "a.png", Delay: 2},      // (2+5)/10 = 0 → clamp 1
		{File: "b.png", Delay: 655360}, // 65541 → clamp 65535
	}
	zipBytes := buildZip(t, zipEntry{"a.png", png}, zipEntry{"b.png", png})
	data, err := EncodeGIFFromZip(zipBytes, frames)
	if err != nil {
		t.Fatalf("编码 GIF 失败: %v", err)
	}
	animation := decodeAnimation(t, data)
	if animation.Delay[0] != 1 || animation.Delay[1] != 65535 {
		t.Errorf("delay = %v，期望 [1 65535]", animation.Delay)
	}
}

func TestEncodeGIFFromZipRejectsBadInput(t *testing.T) {
	red := pngFrame(t, gifRed)
	zipBytes := buildZip(t, zipEntry{"red.png", red})

	if data, err := EncodeGIFFromZip(zipBytes, nil); err == nil || data != nil {
		t.Fatalf("空帧表应报错，实际 %v", err)
	}
	for _, tc := range []struct {
		frames []Frame
		buffer []byte
		want   string
	}{
		{[]Frame{{File: "missing.png"}}, zipBytes, "缺少帧"},
		{[]Frame{{File: "../red.png"}}, zipBytes, "无效的帧文件名"},
	} {
		_, err := EncodeGIFFromZip(tc.buffer, tc.frames)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("错误 = %v，期望包含 %q", err, tc.want)
		}
	}
	// 尺寸不一致：第二帧换成 3×3。
	wide := image.NewRGBA(image.Rect(0, 0, 3, 3))
	for y := range 3 {
		for x := range 3 {
			wide.SetRGBA(x, y, gifBlue)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, wide); err != nil {
		t.Fatal(err)
	}
	zipBytes = buildZip(t, zipEntry{"red.png", red}, zipEntry{"wide.png", buf.Bytes()})
	_, err := EncodeGIFFromZip(zipBytes, []Frame{{File: "red.png", Delay: 10}, {File: "wide.png", Delay: 10}})
	if err == nil || !strings.Contains(err.Error(), "尺寸与首帧不同") {
		t.Errorf("尺寸不一致错误 = %v", err)
	}
}

func TestGIFWidthOverflow(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 70000, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wide.png"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := EncodeGIF(&Frames{Dir: dir, Items: []Frame{{File: "wide.png", Delay: 10}}})
	if err == nil || !strings.Contains(err.Error(), "超出 GIF 上限") {
		t.Errorf("宽度溢出错误 = %v", err)
	}
}
