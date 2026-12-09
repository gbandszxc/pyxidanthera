package llm

import (
	"regexp"
	"strings"
)

// chatCapField 决定 Chat Completions 的输出上限字段名，逐条对齐 Rig 0.45：
//
//   - 基础编码写 `max_tokens`（`openai/wire/chat.rs:320` 的 set_fields）；
//   - `Rewrite::OutputCapRename` 仅在方言 `output_cap ==
//     OutputCap::OpenAiReasoningFamilies` 时注册（`openai/wire/chat.rs:747`，
//     该方言见 `openai/wire/dialects.rs:31-39`：官方 OpenAI）；
//   - 重写条件为 `!model.contains('/') && reasons(facts, model) == Some(true)`
//     （`completion/options/merge.rs:872-890`），即模型名不带 `vendor/` 前缀
//     且按目录/命名规则判定为 reasoning 模型时改写成 `max_completion_tokens`；
//   - `reasons` 先查内置目录（`openai/options.rs:24-37`，`ModelFacts::default`
//     回答自 `Catalog::builtin`，含 `-20YY` 快照后缀剥离），目录未列时按名字
//     规则：GPT 主版本 ≥5 或 `o<digit>`（`openai/options.rs:100-124`）。
//
// 项目唯一的 Chat 请求路径是 Agent（ADR 0035 整篇翻译），因此必须按此规则
// 下发，否则只认 `max_tokens` 的兼容网关会整篇 400。
func chatCapField(model string) string {
	if strings.Contains(model, "/") {
		return "max_tokens"
	}
	if chatModelReasons(model) {
		return "max_completion_tokens"
	}
	return "max_tokens"
}

// chatCatalogOverrides 是内置目录里与命名规则不一致的 OpenAI 行（其余 73 行
// 全部一致；逐行核对 rig-core-0.45.0/src/catalog/models.json 的 openai.models
// 与 openai/options.rs:100-124 的命名规则得到）。目录按此优先于命名规则。
var chatCatalogOverrides = map[string]bool{
	"gpt-5.3-chat-latest":      false,
	"gpt-daybreak-blue-latest": true,
	"gpt-daybreak-red-latest":  true,
	"gpt-realtime-2.1":         true,
}

// chatSnapshotSuffix 匹配 `-20YY` 起的快照后缀；目录按剥离后的基名命中
// （Catalog::get_vendor → lookup::snapshot_bases）。
var chatSnapshotSuffix = regexp.MustCompile(`-(20[0-9]{2})(?:$|[-.])`)

// chatModelReasons 按内置目录优先、命名规则兜底判定模型是否 reasoning。
func chatModelReasons(model string) bool {
	name := model
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
		name = name[slash+1:]
	}
	for candidate := name; ; {
		if reasons, present := chatCatalogOverrides[candidate]; present {
			return reasons
		}
		cut := -1
		for _, match := range chatSnapshotSuffix.FindAllStringIndex(candidate, -1) {
			cut = match[0]
		}
		if cut <= 0 {
			break
		}
		candidate = candidate[:cut]
	}
	return chatNamedReasoning(name)
}

// chatNamedReasoning 是 Rig 的命名规则：单数字 GPT 主版本 ≥5，或 `o` 加一位
// 数字且其后为结尾、数字或连字符（openai/options.rs:100-124）。
func chatNamedReasoning(name string) bool {
	if rest, ok := strings.CutPrefix(name, "gpt-"); ok {
		major := rest
		if end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
			major = rest[:end]
		}
		if len(major) == 1 && major >= "5" && major <= "9" {
			return true
		}
	}
	if len(name) >= 2 && name[0] == 'o' && name[1] >= '0' && name[1] <= '9' {
		return len(name) == 2 || name[2] == '-' || name[2] >= '0' && name[2] <= '9'
	}
	return false
}
