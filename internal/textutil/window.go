// Package textutil 提供按 Unicode 字符截取的 UTF-8 文本窗口。
// 截短时复制窗口，防止长期存活的摘要或预览持有整篇文本的底层存储。
package textutil

import (
	"strings"
	"unicode/utf8"
)

// Head 返回开头至多 n 个字符。
func Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) > n {
		for i := range s {
			if n == 0 {
				return strings.Clone(s[:i])
			}
			n--
		}
	}
	return s
}

// Tail 返回末尾至多 n 个字符。
func Tail(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := len(s)
	for i > 0 && n > 0 {
		_, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
		n--
	}
	if i == 0 {
		return s
	}
	return strings.Clone(s[i:])
}
