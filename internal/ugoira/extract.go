package ugoira

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// maxFrameBytes 是单帧解压后的上限（8 MiB）：不信任 zip 声明的大小，
// 恶意/损坏 zip 不能借解压撑爆内存或磁盘。
const maxFrameBytes int64 = 8 << 20

// SanitizeFrameName 净化帧文件名：只接受单段文件名。拒绝空串、首尾空白、
// 含 `..`、路径分隔符、Windows 非法字符（`/ \ : * ? " < > |`）与控制字符。
// pixiv 帧名形如 `000000.jpg`，正常用例全部通过。
func SanitizeFrameName(name string) (string, bool) {
	if name == "" || strings.TrimSpace(name) != name {
		return "", false
	}
	if strings.Contains(name, "..") {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return "", false
		}
	}
	// 去掉分隔符与 `..` 后，仍可能是单独一个 `.`（Rust 的 Path::components 无项）。
	if name == "." {
		return "", false
	}
	return name, true
}

// extractFrames 把 zip 里的白名单帧写到 dir：
//   - 先清空 dir（旧 zip 的残留帧不能与新 meta 混用），再建目录；
//   - 只写出 wanted 里出现的文件名，且 zip 条目名必须本身是合法单段名
//     （`sub/x.jpg`、`../x.jpg` 一律跳过并警告）；
//   - wanted 里任何一个文件缺失 → Err（前端拿到中文错误，而不是一半帧的破图）；
//   - 单帧解压上限 8 MiB（io.LimitReader），超出即失败。
func extractFrames(zipBytes []byte, dir string, wanted []Frame) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("清理动图缓存目录失败: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建动图缓存目录失败: %w", err)
	}
	cleanDir := filepath.Clean(dir)

	archive, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fmt.Errorf("动图 zip 解包失败: %w", err)
	}
	allowed := make(map[string]struct{}, len(wanted))
	for _, frame := range wanted {
		allowed[frame.File] = struct{}{}
	}
	written := make(map[string]struct{}, len(allowed))

	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		name, ok := SanitizeFrameName(entry.Name)
		if !ok {
			// zip 条目名不可信，用 %q 记日志，避免控制字符污染终端。
			slog.Warn("动图 zip 跳过可疑条目（非单段文件名）", "entry", entry.Name)
			continue
		}
		if _, ok := allowed[name]; !ok {
			continue
		}
		target := filepath.Join(cleanDir, name)
		if filepath.Dir(target) != cleanDir {
			slog.Warn("动图 zip 跳过越界条目", "entry", entry.Name)
			continue
		}
		data, err := readEntry(entry)
		if err != nil {
			return fmt.Errorf("读取动图帧数据失败（%s）: %w", name, err)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return fmt.Errorf("写入动图帧失败（%s）: %w", name, err)
		}
		written[name] = struct{}{}
	}

	missing := make([]string, 0, len(wanted))
	for _, frame := range wanted {
		if _, ok := written[frame.File]; !ok {
			missing = append(missing, frame.File)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("动图 zip 缺少帧文件: %s", strings.Join(missing, ", "))
	}
	return nil
}

// readEntry 读取单个 zip 条目，超过 maxFrameBytes 立即失败（先于无限解压）。
func readEntry(entry *zip.File) ([]byte, error) {
	reader, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxFrameBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxFrameBytes {
		return nil, fmt.Errorf("帧数据超过 8 MiB 上限")
	}
	return data, nil
}
