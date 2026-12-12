package textutil

import (
	"testing"
	"unicode/utf8"
)

// 独立以完整码点序列作参照，包括空串、零/负长度、增补平面和组合字符。
func FuzzWindows(f *testing.F) {
	for _, n := range []int{-1, 0, 2, 5, 10} {
		f.Add("一二三四五", n)
	}
	f.Add("a𠀋e\u0301界", 2)
	f.Fuzz(func(t *testing.T, s string, n int) {
		if !utf8.ValidString(s) {
			t.Skip()
		}
		runes := []rune(s)
		size := min(len(runes), max(0, n))
		if Head(s, n) != string(runes[:size]) || Tail(s, n) != string(runes[len(runes)-size:]) {
			t.Fatalf("长度 %d 的窗口切断或遗漏了字符", n)
		}
	})
}
