// Package ipcerr 定义跨 IPC 的结构化错误载荷与构造辅助。
//
// 迁移自 Rust `src-tauri/src/ipc_error.rs`（ADR 0044）：`settings_save` / `sync_*`
// 等命令在业务失败时返回 `{code, field, message}` 对象，前端按 `field` 停靠字段
// 错误、按 `code` 取 i18n 文案。MyGo 的线上错误只有一条字符串（`err.Error()`），
// 因此 `Error.Error()` 直接返回载荷的 JSON 文本；前端封装层以「文本以 `{` 开头且
// 能解析出含 code/message 的对象」作为识别条件。
//
// 由此有一条硬约束：**普通错误的文本不得以 `{` 开头**，否则会被前端误判为结构化
// 错误。普通错误的文案照搬 Rust 的中文自由字符串即可。
package ipcerr

import (
	json "encoding/json/v2"
	"fmt"
)

// Error 是跨 IPC 传递的结构化错误，对应 Rust `SettingsError`
// （`{code, field, message}`，字段名大小写敏感）。
//
// `Field` 为 nil 时序列化结果不含 `field` 键（整体性错误由前端落 Snackbar 兜底）；
// Rust 侧用 `null` 表达同一语义。
type Error struct {
	// Code 是稳定错误码，前端 i18n 键 `settings.errors.<code>` 的依据。
	Code string `json:"code"`
	// Field 是触发错误的设置键名；nil 表示整体性错误。
	Field *string `json:"field,omitempty"`
	// Message 是中文兜底文案；不得包含凭据原文（脱敏口径见 ADR 0027）。
	Message string `json:"message"`
}

// 编译期确认 *Error 实现了 error。
var _ error = (*Error)(nil)

// Error 返回载荷的 JSON 文本，满足 error 接口。
//
// 线上只有这一条字符串能到达前端；返回 JSON 是前端还原结构化错误的前提。
func (e *Error) Error() string {
	b, err := json.Marshal(e)
	if err != nil {
		// 载荷仅含字符串，marshal 不会失败；兜底退回中文文案，避免返回空错误。
		return e.Message
	}
	return string(b)
}

// New 构造结构化错误；format/args 用于组装中文兜底文案（无参数时按字面量）。
func New(code string, field *string, format string, args ...any) *Error {
	message := format
	if len(args) > 0 {
		message = fmt.Sprintf(format, args...)
	}
	return &Error{Code: code, Field: field, Message: message}
}

// Field 返回字段名的指针，配合 New 简化调用点写法。
func Field(name string) *string { return new(name) }
