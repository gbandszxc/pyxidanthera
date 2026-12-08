package ugoira

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"

	"github.com/soniakeys/quant/median"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// EncodeGIF 把本地缓存帧编码为无限循环 GIF。
//
// 与 Rust `write_gif` 的差异：Rust 从原图 zip 解码（1920×1080），这里读取
// Fetch 缓存的预览帧（600×600）；需要原图尺寸时用 EncodeGIFFromZip。
func EncodeGIF(frames *Frames) ([]byte, error) {
	if frames == nil || len(frames.Items) == 0 {
		return nil, errors.New("动图没有可导出的帧")
	}
	images := make([]image.Image, 0, len(frames.Items))
	for _, item := range frames.Items {
		name, ok := SanitizeFrameName(item.File)
		if !ok {
			return nil, errors.New("动图包含无效的帧文件名")
		}
		data, err := os.ReadFile(filepath.Join(frames.Dir, name))
		if err != nil {
			return nil, fmt.Errorf("读取动图帧 %s 失败: %w", name, err)
		}
		img, err := decodeFrame(data)
		if err != nil {
			return nil, fmt.Errorf("解码动图帧 %s 失败: %w", name, err)
		}
		images = append(images, img)
	}
	return encodeGIF(frames.Items, images)
}

// EncodeGIFFromZip 按 Pixiv 帧表把原始尺寸 zip 转为 GIF（与 Rust 导出一致）。
func EncodeGIFFromZip(zipBytes []byte, frames []Frame) ([]byte, error) {
	if len(frames) == 0 {
		return nil, errors.New("动图没有可导出的帧")
	}
	archive, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("读取动图 ZIP 失败: %w", err)
	}
	images := make([]image.Image, 0, len(frames))
	for _, item := range frames {
		name, ok := SanitizeFrameName(item.File)
		if !ok {
			return nil, errors.New("动图包含无效的帧文件名")
		}
		entry := findZipEntry(archive, name)
		if entry == nil {
			return nil, fmt.Errorf("动图 ZIP 缺少帧 %s", name)
		}
		if entry.FileInfo().IsDir() {
			return nil, fmt.Errorf("动图 ZIP 条目 %s 不是帧文件", name)
		}
		data, readErr := readEntry(entry)
		if readErr != nil {
			return nil, fmt.Errorf("读取动图 ZIP 条目 %s 失败: %w", name, readErr)
		}
		img, err := decodeFrame(data)
		if err != nil {
			return nil, fmt.Errorf("解码动图帧 %s 失败: %w", name, err)
		}
		images = append(images, img)
	}
	return encodeGIF(frames, images)
}

// findZipEntry 按条目原文名精确查找（同名条目取最后一条，与 zip.Reader.Open
// 的查找语义一致）；名字已过 SanitizeFrameName，不存在路径穿越面。
func findZipEntry(archive *zip.Reader, name string) *zip.File {
	var found *zip.File
	for _, entry := range archive.File {
		if entry.Name == name {
			found = entry
		}
	}
	return found
}

// decodeFrame 解码一帧（PNG/JPEG/GIF/BMP/TIFF/WebP；AVIF 无纯 Go 解码器，不支持）。
func decodeFrame(data []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// encodeGIF 按帧序写出 GIF：每帧独立调色板（median cut 256 色）、
// `DisposalBackground`、无限循环、delay `(ms+5)/10` clamp 1..65535。
func encodeGIF(items []Frame, images []image.Image) ([]byte, error) {
	bounds := images[0].Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width > math.MaxUint16 {
		return nil, errors.New("动图宽度超出 GIF 上限")
	}
	if height > math.MaxUint16 {
		return nil, errors.New("动图高度超出 GIF 上限")
	}

	paletted := make([]*image.Paletted, 0, len(images))
	delays := make([]int, 0, len(images))
	disposals := make([]byte, 0, len(images))
	for i, img := range images {
		if img.Bounds().Dx() != width || img.Bounds().Dy() != height {
			return nil, fmt.Errorf("动图帧 %s 的尺寸与首帧不同", items[i].File)
		}
		paletted = append(paletted, median.Quantizer(256).Paletted(img))
		delay := (items[i].Delay + 5) / 10
		delay = min(max(delay, 1), math.MaxUint16)
		delays = append(delays, int(delay))
		disposals = append(disposals, gif.DisposalBackground)
	}

	animation := &gif.GIF{
		Image:     paletted,
		Delay:     delays,
		Disposal:  disposals,
		LoopCount: 0, // 0 = 无限循环
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, animation); err != nil {
		return nil, fmt.Errorf("完成 GIF 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}
