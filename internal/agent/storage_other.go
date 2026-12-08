//go:build !windows

package agent

import "io/fs"

// isReparse 判断路径是否为符号链接（Unix 语义）。
func isReparse(_ string, info fs.FileInfo) bool {
	return info != nil && info.Mode()&fs.ModeSymlink != 0
}
