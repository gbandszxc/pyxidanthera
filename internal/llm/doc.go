// Package llm 实现三种模型接口协议的 wire 层：OpenAI Chat Completions、
// OpenAI Responses 与 Anthropic Messages。
//
// 它只做协议编解码与传输，不驱动工具循环：把协议无关的请求编码成各协议的
// HTTP 请求体，把 SSE 流解析成协议无关事件（正文/思考增量、工具调用分片、
// usage 与结束原因），并把非 2xx 响应归类为脱敏后的结构化错误。Agent 内核
// 与翻译 Job 共用本包；两者对「请求怎么写」的差异由调用方通过
// Request.AdditionalParams 与 NormalizeExtra 表达。
//
// 本包不 import 其它 internal 包，也不引入本地进程或固定端口。
package llm
