package ipcerr

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"
)

// TestErrorSerializesToPayloadObject 保护线上编码：Err 值序列化后必须是
// {code, field, message} 对象（前端据此前缀与形状识别，契约 §4）。
func TestErrorSerializesToPayloadObject(t *testing.T) {
	err := New("output_dir_create_failed", Field("output_dir"), "无法创建输出目录: 权限不足")
	text := err.Error()
	if !strings.HasPrefix(text, "{") {
		t.Fatalf("结构化错误的文本必须以 { 开头，实际 %q", text)
	}
	var payload map[string]jsontext.Value
	if unmarshalErr := json.Unmarshal([]byte(text), &payload); unmarshalErr != nil {
		t.Fatalf("载荷不是合法 JSON: %v (%s)", unmarshalErr, text)
	}
	assertString(t, payload, "code", "output_dir_create_failed")
	assertString(t, payload, "field", "output_dir")
	assertString(t, payload, "message", "无法创建输出目录: 权限不足")

	// 整体性错误 field 为 nil：序列化后不得出现 field 键。
	overall := New("internal", nil, "设置表锁中毒")
	var overallPayload map[string]jsontext.Value
	if unmarshalErr := json.Unmarshal([]byte(overall.Error()), &overallPayload); unmarshalErr != nil {
		t.Fatalf("整体性错误载荷不是合法 JSON: %v", unmarshalErr)
	}
	if _, ok := overallPayload["field"]; ok {
		t.Fatalf("field 为 nil 时不应出现 field 键: %s", overall.Error())
	}
	assertString(t, overallPayload, "code", "internal")
	assertString(t, overallPayload, "message", "设置表锁中毒")
	if overall.Message != "设置表锁中毒" {
		t.Fatalf("Message 字段必须保留中文兜底文案，实际 %q", overall.Message)
	}
}

// TestNewFormatsMessage 保护 New 的格式化契约（无参数时按字面量）。
func TestNewFormatsMessage(t *testing.T) {
	withArgs := New("output_dir_invalid", Field("output_dir"), "输出目录包含非法字符: %s", "*?")
	if withArgs.Message != "输出目录包含非法字符: *?" {
		t.Fatalf("格式化文案错误: %q", withArgs.Message)
	}
	literal := New("novel_bg_color_invalid", Field("novel_bg_color"), "阅读背景色无效")
	if literal.Message != "阅读背景色无效" {
		t.Fatalf("无参数时不应格式化: %q", literal.Message)
	}
}

func assertString(t *testing.T, payload map[string]jsontext.Value, key, want string) {
	t.Helper()
	raw, ok := payload[key]
	if !ok {
		t.Fatalf("载荷缺少 %q 键: %v", key, payload)
	}
	var got string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("载荷 %q 不是字符串: %v", key, err)
	}
	if got != want {
		t.Fatalf("载荷 %q = %q，期望 %q", key, got, want)
	}
}
