package llm

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
)

// Format 是模型接口协议；取值与设置项 translation_api_format 一致。
type Format string

const (
	// FormatChatCompletions 是 OpenAI 兼容的 Chat Completions（默认）。
	FormatChatCompletions Format = "chat_completions"
	// FormatResponses 是 OpenAI Responses。
	FormatResponses Format = "responses"
	// FormatAnthropic 是 Anthropic Messages。
	FormatAnthropic Format = "anthropic"
)

// ResolveFormat 把设置值映射为协议；空串按默认处理（兼容旧配置与旧前端草稿）。
func ResolveFormat(value string) (Format, error) {
	switch strings.TrimSpace(value) {
	case "", string(FormatChatCompletions):
		return FormatChatCompletions, nil
	case string(FormatResponses):
		return FormatResponses, nil
	case string(FormatAnthropic):
		return FormatAnthropic, nil
	default:
		return "", fmt.Errorf("翻译接口协议无效，请在设置中选择")
	}
}

// EndpointSuffix 返回该协议在端点路径上的后缀。
func (f Format) EndpointSuffix() string {
	switch f {
	case FormatChatCompletions:
		return "/chat/completions"
	case FormatResponses:
		return "/responses"
	case FormatAnthropic:
		return "/messages"
	default:
		return ""
	}
}

// Role 是一条消息的角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ToolCall 是一次工具调用。Arguments 是模型给出的 JSON 文本（原样保留，
// 不在此解析），因为 Chat/Responses 都以字符串承载工具参数。
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Tool 是暴露给模型的工具定义；Parameters 是 JSON Schema（对象）。
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// ToolChoiceMode 是工具选择模式。
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceNone     ToolChoiceMode = "none"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceFunction ToolChoiceMode = "function"
)

// ToolChoice 是工具选择；Function 模式要求 Name 非空。
type ToolChoice struct {
	Mode ToolChoiceMode
	Name string
}

// Message 是一条协议无关的对话消息。
//
// 角色为 assistant 时可带 ToolCalls；角色为 tool 时 ToolCallID 必填。
// Reasoning 与 Signature 仅用于把模型上一轮的思考块回放给需要签名的协议
// （Anthropic）；Chat 是否回放由 Request.ReasoningField 控制。
type Message struct {
	Role       Role
	Text       string
	Reasoning  string
	Signature  string
	ToolCalls  []ToolCall
	ToolCallID string
	Name       string
	// ToolError 标记该工具结果是否以错误收场（Anthropic 的 is_error）。
	ToolError bool
	// ProviderItems 是这条 assistant 消息要原样回放的 provider 原生项：
	// Responses 为 output items（reasoning 项必须位于对应 function_call
	// 之前；function_call 项按 call_id 与 ToolCalls 去重），Anthropic 为
	// service 的 content blocks（thinking 带签名即可原样回传，text /
	// tool_use 同序写入，不再由本结构重建）；Chat 忽略该字段。
	ProviderItems []jsontext.Value
}

// Reasoning 是协议无关的思考配置。
//
// Effort 为空等价于默认档 medium；none/minimal 等值由各协议映射。
// Summary 只在 Responses 生效：nil 表示 Effort 非 none 时默认请求摘要，
// 显式 false 表示不请求。BudgetTokens 只在 Anthropic 生效，0 表示按
// Effort 推导（low 2048 / medium 4096 / 其余 8192）并按输出上限夹取。
type Reasoning struct {
	Effort       string
	Summary      *bool
	BudgetTokens int
}

// Request 是一次协议无关的生成请求。
type Request struct {
	Model       string
	System      string
	Messages    []Message
	Tools       []Tool
	ToolChoice  *ToolChoice
	Temperature *float64
	TopP        *float64
	// MaxTokens 是本次请求的输出上限；字段名由协议决定（Chat
	// max_completion_tokens、Responses max_output_tokens、Anthropic max_tokens）。
	MaxTokens *uint64
	Reasoning *Reasoning
	// AdditionalParams 是用户高级 JSON（已由 NormalizeExtra 归一化或原样），
	// 逐字段深合并进请求体；同名扩展字段由用户值覆盖应用默认值。应用保留字段
	// （model、messages/system/input/instructions、stream、store）始终由编码器写入。
	AdditionalParams map[string]any
	// Store 只在 Chat/Responses 生效；nil 表示不下发该字段。
	Store *bool
	// ReasoningField 只在 Chat 生效：assistant 消息的思考文本回放字段名
	//（DeepSeek 系为 reasoning_content）；空表示不回放。
	ReasoningField string
}

// Usage 是单次模型调用的 token 用量。total 统一按输入+输出计算，不取服务的
// total 字段（ADR 0030）。
type Usage struct {
	Input  uint64 `json:"input"`
	Output uint64 `json:"output"`
	Total  uint64 `json:"total"`
}

// WithTotal 归一化 Total。
func (u Usage) WithTotal() Usage {
	u.Total = satAdd(u.Input, u.Output)
	return u
}

// Add 跨请求累计用量。
func (u *Usage) Add(other Usage) {
	u.Input = satAdd(u.Input, other.Input)
	u.Output = satAdd(u.Output, other.Output)
	u.Total = satAdd(u.Input, u.Output)
}

// mergeMax 按字段取最大合并：Anthropic 的输入在 message_start、输出在
// message_delta 分帧到达且逐帧递增，取最大即最终值；OpenAI 系整帧下发。
func (u *Usage) mergeMax(other Usage) {
	if other.Input > u.Input {
		u.Input = other.Input
	}
	if other.Output > u.Output {
		u.Output = other.Output
	}
	u.Total = satAdd(u.Input, u.Output)
}

func satAdd(a, b uint64) uint64 {
	sum := a + b
	if sum < a {
		return ^uint64(0)
	}
	return sum
}

// EventKind 是协议无关流事件的类型。
type EventKind string

const (
	// EventTextDelta 是正文增量（译文 / 生成文本）。
	EventTextDelta EventKind = "text_delta"
	// EventReasoningDelta 是思考增量（不混入正文）。
	EventReasoningDelta EventKind = "reasoning_delta"
	// EventReasoningSignature 是思考块签名（Anthropic 回放思考块时需要）。
	EventReasoningSignature EventKind = "reasoning_signature"
	// EventToolCallStart 表示一个工具调用开始；之后同一 Index 的增量都属于它。
	EventToolCallStart EventKind = "tool_call_start"
	// EventToolCallDelta 是工具参数的 JSON 文本分片，按 Index 追加。
	EventToolCallDelta EventKind = "tool_call_delta"
	// EventToolCallStop 表示工具调用参数已经完整；Args 是累积后的完整 JSON。
	EventToolCallStop EventKind = "tool_call_stop"
	// EventUsage 是流内用量；流结束前最多出现一次（已做字段级最大合并）。
	EventUsage EventKind = "usage"
	// EventDone 是协议完成信号与归一的结束原因，总在最后出现。
	EventDone EventKind = "done"
)

// Event 是协议无关的流事件；字段按 Kind 取用。
type Event struct {
	Kind EventKind
	// Text 用于 TextDelta/ReasoningDelta/ReasoningSignature。
	Text string
	// Index 是协议无关的工具调用序号：按流内首次出现顺序从 0 递增
	//（协议内的 Chat tool_calls.index / Anthropic content block index /
	// Responses output_index 已归一为此序号）。
	Index int
	// ToolID/ToolName 用于 ToolCallStart 与 ToolCallStop。
	ToolID   string
	ToolName string
	// ArgsDelta 用于 ToolCallDelta；Args 用于 ToolCallStop 的累积完整参数。
	ArgsDelta string
	Args      string
	// Usage 用于 Usage 事件。
	Usage Usage
	// StopReason 用于 Done 事件。
	StopReason StopReason
}

// StopReason 是归一后的结束原因。
type StopReason string

const (
	// StopEnd 是正常结束（stop / end_turn / stop_sequence / completed）。
	StopEnd StopReason = "stop"
	// StopToolUse 表示模型要求执行工具。
	StopToolUse StopReason = "tool_use"
	// StopLength 表示输出达到 token 上限被截断。
	StopLength StopReason = "length"
	// StopContentFilter 表示内容过滤拒绝。
	StopContentFilter StopReason = "content_filter"
	// StopOther 是未归类的结束原因。
	StopOther StopReason = "other"
)

// Response 是一次非流式生成的结果。
type Response struct {
	Text       string
	Reasoning  string
	ToolCalls  []ToolCall
	Usage      *Usage
	StopReason StopReason
	// OutputItems 是模型本轮原始输出项，按输出顺序保存：Responses 为
	// output items（reasoning / function_call / message），Anthropic 为
	// content blocks（thinking / redacted_thinking / text / tool_use）。
	// 下一轮把其中需要回放的项放入 Message.ProviderItems 即可原样回放。
	OutputItems []jsontext.Value
}
