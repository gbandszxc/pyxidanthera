// Package agent 实现通用 Agent 内核：资源嵌入、事件、存储、压缩与调度。
//
// 本文件负责内置资源的编译期嵌入、按 ID 白名单加载与内容版本哈希。行为逐条
// 照搬 Rust `src-tauri/src/agent/resources.rs`：运行时不读取源码树或用户目录；
// 资源 ID 是唯一入口，调用方不能传任意路径；`prompt:system` 只供宿主装配系统
// 提示词，不出现在 LoadResource 的允许集合里，避免模型工具自行改写系统提示。
package agent

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"
)

// embedded 是 `src-tauri/resources/agent/` 的逐字节副本。
//
// 路径相对包目录（internal/agent/resources.go），与 Rust 的 include_str! 等价；
// 发布物不依赖磁盘上的资源文件。
//
//go:embed resources/agent
var embedded embed.FS

var (
	// systemPrompt 是基础系统提示词（prompts/system.md）。
	systemPrompt = mustReadResource("resources/agent/prompts/system.md")
	// 四个内置角色契约，对应 agents/*.md。
	agentCoordinator = mustReadResource("resources/agent/agents/coordinator.md")
	agentTranslator  = mustReadResource("resources/agent/agents/translator.md")
	agentReviewer    = mustReadResource("resources/agent/agents/reviewer.md")
	agentScanner     = mustReadResource("resources/agent/agents/scanner.md")
	// 技能与领域参考资料。
	skillSmartTranslator = mustReadResource("resources/agent/skills/smart-translator/SKILL.md")
	refLiterature        = mustReadResource("resources/agent/skills/smart-translator/references/domain-literature.md")
	refACG               = mustReadResource("resources/agent/skills/smart-translator/references/domain-acg.md")
	refAcademic          = mustReadResource("resources/agent/skills/smart-translator/references/domain-academic.md")
	refNews              = mustReadResource("resources/agent/skills/smart-translator/references/domain-news.md")
	refTech              = mustReadResource("resources/agent/skills/smart-translator/references/domain-tech.md")
	refLegal             = mustReadResource("resources/agent/skills/smart-translator/references/domain-legal.md")
)

// mustReadResource 读取嵌入文件；缺失属于构建错误，直接 panic（同 include_str!）。
func mustReadResource(name string) string {
	data, err := fs.ReadFile(embedded, name)
	if err != nil {
		panic(fmt.Sprintf("内置资源缺失 %s: %v", name, err))
	}
	return string(data)
}

// Domain 是可加载的领域参考资料。
type Domain string

const (
	DomainLiterature Domain = "literature"
	DomainACG        Domain = "acg"
	DomainAcademic   Domain = "academic"
	DomainNews       Domain = "news"
	DomainTech       Domain = "tech"
	DomainLegal      Domain = "legal"
)

// AllDomains 按 Rust `Domain::ALL` 的顺序列出全部领域。
var AllDomains = [...]Domain{
	DomainLiterature,
	DomainACG,
	DomainAcademic,
	DomainNews,
	DomainTech,
	DomainLegal,
}

// parseDomain 解析 `domain-<name>` 或裸短名；未知返回 false。
func parseDomain(value string) (Domain, bool) {
	name := strings.TrimPrefix(value, "domain-")
	for _, domain := range AllDomains {
		if string(domain) == name {
			return domain, true
		}
	}
	return "", false
}

// ResourceID 是模型可请求的资源 ID。
//
// 解析只接受固定集合；`prompt:system` 与任何路径形态（`/`、`\`、`..`）都拒绝。
// kind 描述资源类别：skill / reference / role。
type ResourceID struct {
	kind   string
	domain Domain // 仅 reference 使用
	value  string // 规范 ID 字符串
}

// String 返回规范 ID 字符串（Rust `ResourceId::as_str`）。
func (id ResourceID) String() string { return id.value }

// ResourceError 是资源加载错误，文案与 Rust 逐字一致。
type ResourceError struct {
	// InvalidID 为真表示资源 ID 无效，否则表示宿主专属资源。
	InvalidID bool
	// Value 是导致错误的 ID 原文。
	Value string
}

// Error 实现 error 接口，文案与 Rust `thiserror` 一致。
func (e *ResourceError) Error() string {
	if e.InvalidID {
		return fmt.Sprintf("资源 ID 无效: %s", e.Value)
	}
	return fmt.Sprintf("资源 %s 只允许宿主读取，模型不可加载", e.Value)
}

// parseResourceID 解析外部 ID。`prompt:system` 与自由路径一律拒绝。
//
// 语义逐条对齐 Rust `ResourceId::parse`：先 trim，再拒绝空 / 超长（>128）/
// 路径分隔符 / `..`；`prompt:system` 与 `system`（大小写不敏感）返回宿主专属
// 错误；其余按固定 ID 集合匹配。
func parseResourceID(value string) (ResourceID, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || len(trimmed) > 128 {
		return ResourceID{}, &ResourceError{InvalidID: true, Value: trimmed}
	}
	if strings.ContainsAny(trimmed, "/\\\x00") || strings.Contains(trimmed, "..") {
		return ResourceID{}, &ResourceError{InvalidID: true, Value: trimmed}
	}
	if strings.EqualFold(trimmed, "prompt:system") || strings.EqualFold(trimmed, "system") {
		return ResourceID{}, &ResourceError{Value: "prompt:system"}
	}
	switch trimmed {
	case "skill:smart-translator":
		return ResourceID{kind: "skill", value: trimmed}, nil
	case "role:coordinator":
		return ResourceID{kind: "role", value: trimmed}, nil
	case "role:translator":
		return ResourceID{kind: "role", value: trimmed}, nil
	case "role:reviewer":
		return ResourceID{kind: "role", value: trimmed}, nil
	case "role:scanner":
		return ResourceID{kind: "role", value: trimmed}, nil
	}
	if suffix, ok := strings.CutPrefix(trimmed, "reference:"); ok {
		domain, ok := parseDomain(suffix)
		if !ok {
			return ResourceID{}, &ResourceError{InvalidID: true, Value: trimmed}
		}
		return ResourceID{kind: "reference", domain: domain, value: trimmed}, nil
	}
	return ResourceID{}, &ResourceError{InvalidID: true, Value: trimmed}
}

// Content 返回资源正文（Rust `ResourceId::content`）。
func (id ResourceID) Content() string {
	switch id.kind {
	case "skill":
		return skillSmartTranslator
	case "reference":
		switch id.domain {
		case DomainLiterature:
			return refLiterature
		case DomainACG:
			return refACG
		case DomainAcademic:
			return refAcademic
		case DomainNews:
			return refNews
		case DomainTech:
			return refTech
		case DomainLegal:
			return refLegal
		}
	case "role":
		switch id.value {
		case "role:coordinator":
			return agentCoordinator
		case "role:translator":
			return agentTranslator
		case "role:reviewer":
			return agentReviewer
		case "role:scanner":
			return agentScanner
		}
	}
	// 构造出来的 ResourceID 只可能来自 parseResourceID，未知组合属于编程错误。
	panic(fmt.Sprintf("未映射的资源 ID %q", id.value))
}

// LoadResource 按字符串 ID 加载资源；语义等同 ParseResourceID + Content。
//
// 返回的错误是 *ResourceError，调用方可据此区分「无效 ID」与「宿主专属」。
func LoadResource(value string) (string, error) {
	id, err := parseResourceID(value)
	if err != nil {
		return "", err
	}
	return id.Content(), nil
}

// ParseResourceID 是 parseResourceID 的导出包装，供工具层预校验模型参数。
func ParseResourceID(value string) (ResourceID, error) {
	return parseResourceID(value)
}

// SystemPrompt 返回基础系统提示词；只供宿主读取，不进入工具可见的资源集合。
func SystemPrompt() string { return systemPrompt }

// RolePrompt 返回角色定义（等价于 `role:*` 资源）。
func RolePrompt(role Role) string {
	switch role {
	case RoleMain:
		return agentCoordinator
	case RoleTranslator:
		return agentTranslator
	case RoleReviewer:
		return agentReviewer
	case RoleScanner:
		return agentScanner
	default:
		return agentCoordinator
	}
}

// ResourceVersions 是资源内容版本：每组内容按文件名排序后拼接的 SHA-256（十六进制）。
//
// 写入 Job manifest 并在恢复时比对；字段名与 Rust `ResourceVersions` 一致。
type ResourceVersions struct {
	// Prompts 是 `prompts/` 组。
	Prompts string `json:"prompts"`
	// Agents 是 `agents/` 组。
	Agents string `json:"agents"`
	// Skill 是 `skills/smart-translator/` 组（SKILL 与 references）。
	Skill string `json:"skill"`
}

// CurrentResourceVersions 返回当前编译进二进制的资源版本。
func CurrentResourceVersions() ResourceVersions {
	return ResourceVersions{
		Prompts: sha256Hex(systemPrompt),
		Agents: sha256Hex(
			agentCoordinator,
			agentReviewer,
			agentScanner,
			agentTranslator,
		),
		Skill: sha256Hex(
			skillSmartTranslator,
			refAcademic,
			refACG,
			refLegal,
			refLiterature,
			refNews,
			refTech,
		),
	}
}

// sha256Hex 按给定顺序拼接后求 SHA-256，输出 64 位小写十六进制。
func sha256Hex(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}
