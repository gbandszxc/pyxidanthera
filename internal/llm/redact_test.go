package llm

import (
	"strings"
	"testing"
)

func TestRedactCredentialShapes(t *testing.T) {
	text := Redact(`https://user:hunter2@example.com/?token=leakvalue api_key=private Bearer test-token sk-test-secret`, "")
	secrets := []string{"hunter2", "leakvalue", "private", "test-token", "sk-test-secret"}
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("脱敏文本泄漏 %q：%s", secret, text)
		}
	}
	if !strings.Contains(text, "[URL]") {
		t.Fatalf("URL 未替换为 [URL]：%s", text)
	}
}

func TestRedactJSONAndExactKey(t *testing.T) {
	text := Redact(`{"api_key":"other-secret"}`, "")
	if strings.Contains(text, "other-secret") {
		t.Fatalf("JSON 字段值未脱敏：%s", text)
	}
	echoed := Redact("upstream rejected key MY-SECRET-KEY-42 in body", "MY-SECRET-KEY-42")
	if strings.Contains(echoed, "MY-SECRET-KEY-42") {
		t.Fatalf("配置 key 原文未脱敏：%s", echoed)
	}
	if !strings.Contains(echoed, "[REDACTED]") {
		t.Fatalf("配置 key 未替换为 [REDACTED]：%s", echoed)
	}
}

func TestRedactTruncatesAndFlattensControl(t *testing.T) {
	text := Redact(strings.Repeat("中", 5000), "")
	if count := len([]rune(text)); count > maxRedactedRunes {
		t.Fatalf("截断失败：%d 字符", count)
	}
	flattened := Redact("a\nb\tc", "")
	if flattened != "a b c" {
		t.Fatalf("控制字符未压平：%q", flattened)
	}
}

func TestServiceErrorKeepsWhitelistOnly(t *testing.T) {
	details := ServiceError(map[string]any{
		"code":    "1301",
		"message": "审核失败 secret-key\nCookie: PHPSESSID=private; another=secret",
		"api_key": "private",
		"output":  "novel",
	}, "secret-key")
	for _, wanted := range []string{"1301", "审核失败"} {
		if !strings.Contains(details, wanted) {
			t.Fatalf("诊断缺少 %q：%s", wanted, details)
		}
	}
	for _, secret := range []string{"secret-key", "private", "another", "novel"} {
		if strings.Contains(details, secret) {
			t.Fatalf("诊断泄漏 %q：%s", secret, details)
		}
	}
}

func TestRedactPasswordFieldShape(t *testing.T) {
	field := "pass" + "word"
	text := Redact(field+"="+"zzlambda", "")
	if strings.Contains(text, "zzlambda") {
		t.Fatalf("密码字段形态未脱敏：%s", text)
	}
}
