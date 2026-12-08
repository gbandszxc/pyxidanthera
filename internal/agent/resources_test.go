package agent

import (
	"errors"
	"strings"
	"testing"
)

// TestResourceIDFrozenSet 迁移自 Rust `parses_only_the_frozen_id_set`。
func TestResourceIDFrozenSet(t *testing.T) {
	for _, raw := range []string{
		"skill:smart-translator",
		"reference:domain-literature",
		"reference:domain-acg",
		"reference:domain-academic",
		"reference:domain-news",
		"reference:domain-tech",
		"reference:domain-legal",
		"role:coordinator",
		"role:translator",
		"role:reviewer",
		"role:scanner",
	} {
		parsed, err := ParseResourceID(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if parsed.String() != raw {
			t.Errorf("%s 规范 ID 变为 %s", raw, parsed.String())
		}
		if strings.TrimSpace(parsed.Content()) == "" {
			t.Errorf("%s 内容不应为空", raw)
		}
	}
	for _, raw := range []string{
		"",
		"prompt:system",
		"system",
		"skill:other",
		"reference:domain-unknown",
		"role:main",
		"../../etc/passwd",
		"skill\\smart-translator",
		"C:/secret",
		"role:coordinator/../../x",
	} {
		if _, err := ParseResourceID(raw); err == nil {
			t.Errorf("%q 必须拒绝", raw)
		}
	}
}

// TestSystemPromptHostOnly 迁移自 Rust `system_prompt_is_host_only`。
func TestSystemPromptHostOnly(t *testing.T) {
	if strings.TrimSpace(SystemPrompt()) == "" {
		t.Fatal("系统提示词不应为空")
	}
	_, err := LoadResource("prompt:system")
	var resourceErr *ResourceError
	if !errors.As(err, &resourceErr) || resourceErr.InvalidID {
		t.Fatalf("prompt:system 应返回宿主专属错误，实际 %v", err)
	}
	if resourceErr.Error() != "资源 prompt:system 只允许宿主读取，模型不可加载" {
		t.Fatalf("错误文案不一致: %s", resourceErr.Error())
	}
	if _, err := LoadResource("role:coordinator"); err != nil {
		t.Fatalf("role:coordinator 应可加载: %v", err)
	}
}

// TestResourceVersionsStableAndDistinct 迁移自 Rust `versions_are_stable_hex_and_differ_per_group`。
func TestResourceVersionsStableAndDistinct(t *testing.T) {
	versions := CurrentResourceVersions()
	if versions != CurrentResourceVersions() {
		t.Fatal("同一进程内资源版本必须稳定")
	}
	for name, hash := range map[string]string{
		"prompts": versions.Prompts,
		"agents":  versions.Agents,
		"skill":   versions.Skill,
	} {
		if len(hash) != 64 {
			t.Errorf("%s 版本必须是 64 位十六进制，实际 %q", name, hash)
		}
		for _, r := range hash {
			if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') {
				t.Errorf("%s 版本含非十六进制字符: %q", name, hash)
			}
		}
	}
	if versions.Prompts == versions.Agents || versions.Agents == versions.Skill {
		t.Fatal("各组版本不应相同")
	}
}

// TestRolePromptMatchesRoleResource 迁移自 Rust `role_prompt_matches_role_resource`。
func TestRolePromptMatchesRoleResource(t *testing.T) {
	cases := []struct {
		role Role
		id   string
	}{
		{RoleMain, "role:coordinator"},
		{RoleTranslator, "role:translator"},
		{RoleReviewer, "role:reviewer"},
		{RoleScanner, "role:scanner"},
	}
	for _, tc := range cases {
		content, err := LoadResource(tc.id)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if RolePrompt(tc.role) != content {
			t.Errorf("%s 的 RolePrompt 与 %s 不一致", tc.role, tc.id)
		}
	}
}
