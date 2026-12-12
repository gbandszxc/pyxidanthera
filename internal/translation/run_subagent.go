// 子 Agent 运行：翻译 / 审查 / 扫描三种角色的请求装配与产物判定。
//
// 三个运行器共享同一形状（对应 Rust `run_translator` / `run_reviewer` /
// `run_scanner`）：
//   - system 只保留基础翻译提示，角色规则与工具契约随首条用户消息注入（高权重
//     的 system 位置不承载可变约束，降低派发请求触发内容过滤的概率）；
//   - 发请求前预检 `read_chunk` 可读性，全文都读不了的块直接按输入超限交给
//     `splitChunk` 细分，不让子 Agent 烧一次调用后卡在缺片段的校验失败上；
//   - 以产物（而不是最终文本）判断成败；没有产物时先解析失败摘要，内容政策
//     拒绝归类为 Refused，让派发层只重试一次并阻塞本块（ADR 0043）。
package translation

import (
	"context"
	"fmt"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// translatorPrompt 是翻译子 Agent 的首条用户消息（角色规则与工具契约已在其
// 前拼接）。
//
// 只派发任务元数据：chunk_id、目标语言、返工基线与未解决问题。术语与风格不
// 前置在这里——它们随 `read_chunk` 的工具结果进入会话，避免派发消息开头出现
// 集中的术语清单。
func translatorPrompt(ctx *JobContext, chunk *translate.Chunk, draft *translate.Draft, review *translate.Review) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "chunk_id: %s\n目标语言: %s（%s）\n",
		chunk.ID, ctx.targetLanguage, ctx.targetLanguageName)
	if draft != nil {
		fmt.Fprintf(&builder, "当前草稿版本 %d（返工基线，可整体重写）：%s\n",
			draft.Version, agent.TruncateToTokens(draftToText(draft), 1_200))
	}
	if review != nil && review.Verdict == translate.ReviewVerdictNeedsFix {
		issues := make([]map[string]any, 0, min(len(review.Issues), 12))
		for _, issue := range review.Issues {
			if len(issues) >= 12 {
				break
			}
			issues = append(issues, map[string]any{
				"segment_id": issue.SegmentID,
				"kind":       issue.Kind,
				"severity":   severityStr(issue.Severity),
				"detail":     agent.SafeText(issue.Detail, 240),
			})
		}
		encoded, err := marshalCompact(issues)
		if err != nil {
			encoded = "[]"
		}
		fmt.Fprintf(&builder, "本块未解决问题：%s\n", encoded)
	}
	builder.WriteString("请先调用 read_chunk(chunk_id, true) 读取原文、相关术语与风格，然后调用 submit_translation 提交本块全部片段。" +
		"只翻主块，上下文不进入输出；不得新增、删除或重排片段。")
	return builder.String()
}

// draftToText 把草稿投影为 `片段ID=译文` 的多行文本（返工基线）。
func draftToText(draft *translate.Draft) string {
	lines := make([]string, 0, len(draft.Segments))
	for _, segment := range draft.Segments {
		lines = append(lines, segment.ID+"="+segment.Text)
	}
	return strings.Join(lines, "\n")
}

// runTranslator 运行一次翻译子 Agent，并校验它确实提交了通过结构校验的草稿。
func runTranslator(ctx *JobContext, chunkID string) (agent.TokenUsage, error) {
	chunk, found, err := ctx.artifacts.ReadChunk(chunkID)
	if err != nil || !found {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "分块不存在"}
	}
	// 发请求前预检：全文都读不了的块直接按输入超限交给 splitChunk 细分。
	if err := ensureChunkReadable(ctx, &chunk); err != nil {
		return agent.TokenUsage{}, err
	}
	draft, hasDraft, _ := ctx.artifacts.ReadDraft(chunkID)
	review, hasReview, _ := ctx.artifacts.ReadReview(chunkID)
	prompt := fmt.Sprintf("%s\n\n%s\n\n%s",
		agent.RolePrompt(agent.RoleTranslator),
		TranslatorToolContract,
		translatorPrompt(ctx, &chunk, optionalArtifact(draft, hasDraft), optionalArtifact(review, hasReview)),
	)
	maxTokens, params, err := ctx.model.RequestParams(int(chunk.Chars))
	if err != nil {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: err.Error()}
	}
	current := chunkCurrentWork(&chunk, agent.RoleTranslator)
	result, err := runSubagent(ctx, subagentRun{
		role:      agent.RoleTranslator,
		prompt:    prompt,
		tools:     translatorTools(ctx, chunkID),
		phase:     agent.PhaseTranslate,
		current:   &current,
		maxTokens: maxTokens,
		params:    params,
	})
	if err != nil {
		return agent.TokenUsage{}, err
	}
	accumulateUsage(ctx, result.Usage)
	// 模型可能只结束而没有提交：以产物为准判断成败。最终文本带失败摘要时
	// 先解析——内容政策拒绝要归类为 Refused，让派发层只重试一次并阻塞本块，
	// 而不是笼统的 Internal 整批 fatal（ADR 0043）。
	saved, savedFound, _ := ctx.artifacts.ReadDraft(chunkID)
	if !savedFound {
		if reason, detail, ok := parseFailureSummary(result.Text); ok && reasonIndicatesRefusal(reason) {
			return result.Usage, &agent.RunError{Kind: agent.RunErrorKindRefused, Reason: reason, Message: detail}
		}
		return result.Usage, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "翻译子任务没有提交草稿"}
	}
	exempt := kanaExemptTerms(ctx)
	if issues := translate.ValidateDraftWithPolicy(&chunk, &saved, &ctx.targetLanguage, exempt); len(issues) > 0 {
		return result.Usage, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "翻译子任务提交的草稿未通过结构校验"}
	}
	return result.Usage, nil
}

// runReviewer 运行一次审查子 Agent，并校验审查结论对应本次草稿版本。
func runReviewer(ctx *JobContext, chunkID string) (agent.TokenUsage, error) {
	chunk, found, err := ctx.artifacts.ReadChunk(chunkID)
	if err != nil || !found {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "分块不存在"}
	}
	// 同 runTranslator：全文读不了的块直接交给 splitChunk 细分。
	if err := ensureChunkReadable(ctx, &chunk); err != nil {
		return agent.TokenUsage{}, err
	}
	draft, hasDraft, _ := ctx.artifacts.ReadDraft(chunkID)
	if !hasDraft {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "本块还没有可审查的译文"}
	}
	// 同 runTranslator：system 只保留基础翻译提示，角色规则与工具契约随首条
	// 用户消息注入，术语与风格经工具结果进入会话。
	prompt := fmt.Sprintf("%s\n\n%s\n\nchunk_id: %s\n目标语言: %s（%s）\n草稿版本: %d\n"+
		"请先 read_chunk(chunk_id, true) 与 read_translation(chunk_id)，逐片段对照后 submit_review。",
		agent.RolePrompt(agent.RoleReviewer),
		ReviewerToolContract,
		chunk.ID,
		ctx.targetLanguage,
		ctx.targetLanguageName,
		draft.Version,
	)
	maxTokens, params, err := ctx.model.RequestParams(int(chunk.Chars) * 2)
	if err != nil {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: err.Error()}
	}
	// 审查是结构化输出任务：长思考只会挤占网关常见的 8~10k 输出封顶，让
	// submit_review 因为 finish_reason=Length 失败。审查降低思考强度。
	applyReviewThinking(params, ctx.model.Format, maxTokens)
	current := chunkCurrentWork(&chunk, agent.RoleReviewer)
	result, err := runSubagent(ctx, subagentRun{
		role:      agent.RoleReviewer,
		prompt:    prompt,
		tools:     reviewerTools(ctx, chunkID),
		phase:     agent.PhaseReview,
		current:   &current,
		maxTokens: maxTokens,
		params:    params,
	})
	if err != nil {
		return agent.TokenUsage{}, err
	}
	accumulateUsage(ctx, result.Usage)
	// 审查结论必须对应本次草稿版本，否则视为未完成（防止旧结论冒充）。
	// 同 runTranslator：没有产物时先解析失败摘要，内容拒绝归类为 Refused。
	saved, savedFound, _ := ctx.artifacts.ReadReview(chunkID)
	if !savedFound {
		if reason, detail, ok := parseFailureSummary(result.Text); ok && reasonIndicatesRefusal(reason) {
			return result.Usage, &agent.RunError{Kind: agent.RunErrorKindRefused, Reason: reason, Message: detail}
		}
		return result.Usage, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "审查子任务没有提交结论"}
	}
	if saved.DraftVersion != draft.Version {
		return result.Usage, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "审查结论的草稿版本不匹配"}
	}
	return result.Usage, nil
}

// runScanner 运行一次扫描子 Agent：读一块、提取术语与风格基调、提交 scan
// （ADR 0051）。
//
// Pass 1 的执行主体从协调者直扫改为按块派发（与 Pass 2 / 3 同构）；协调者保留
// `submit_scan` 直用仅限冻结冲突的定点修正。
func runScanner(ctx *JobContext, chunkID string) (agent.TokenUsage, error) {
	chunk, found, err := ctx.artifacts.ReadChunk(chunkID)
	if err != nil || !found {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "分块不存在"}
	}
	// 同 runTranslator / runReviewer：全文读不了的块直接交给 splitChunk 细分。
	if err := ensureChunkReadable(ctx, &chunk); err != nil {
		return agent.TokenUsage{}, err
	}
	// 同 runTranslator：system 只保留基础翻译提示，角色规则与工具契约随首条
	// 用户消息注入；术语与既有扫描经工具结果进入会话。
	prompt := fmt.Sprintf("%s\n\n%s\n\nchunk_id: %s\n目标语言: %s（%s）\n"+
		"请先 read_chunk(chunk_id, true) 读取本块原文与上下文，然后 submit_scan 提交本块扫描结论。",
		agent.RolePrompt(agent.RoleScanner),
		ScannerToolContract,
		chunk.ID,
		ctx.targetLanguage,
		ctx.targetLanguageName,
	)
	// 扫描是抽取任务：输出只有术语表与风格描述，单档输入即可。
	maxTokens, params, err := ctx.model.RequestParams(int(chunk.Chars))
	if err != nil {
		return agent.TokenUsage{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: err.Error()}
	}
	// 与审查同理：结构化抽取不需要长思考，降档避免挤占输出封顶。
	applyReviewThinking(params, ctx.model.Format, maxTokens)
	current := chunkCurrentWork(&chunk, agent.RoleScanner)
	result, err := runSubagent(ctx, subagentRun{
		role:      agent.RoleScanner,
		prompt:    prompt,
		tools:     scannerTools(ctx, chunkID),
		phase:     agent.PhasePrepareConstraints,
		current:   &current,
		maxTokens: maxTokens,
		params:    params,
	})
	if err != nil {
		return agent.TokenUsage{}, err
	}
	accumulateUsage(ctx, result.Usage)
	// 产物判定：scan 存在且带当前 prepare_constraints 版本戳（与 planDispatch
	// 的复用口径一致）。没有产物时先解析失败摘要，内容拒绝归类为 Refused。
	versions := phaseVersions(ctx)
	_, savedFound, _ := ctx.artifacts.ReadScan(chunkID)
	savedValid := savedFound && stamped(ctx, "scan", chunkID, versions.PrepareConstraints)
	if !savedValid {
		if reason, detail, ok := parseFailureSummary(result.Text); ok && reasonIndicatesRefusal(reason) {
			return result.Usage, &agent.RunError{Kind: agent.RunErrorKindRefused, Reason: reason, Message: detail}
		}
		return result.Usage, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: "扫描子任务没有提交结论"}
	}
	return result.Usage, nil
}

// subagentRun 是一次子运行的装配参数（三个运行器共用）。
type subagentRun struct {
	// role 是子 Agent 角色。
	role agent.Role
	// prompt 是首条用户消息（含角色规则与工具契约）。
	prompt string
	// tools 是子 Agent 工具集。
	tools []agent.Tool
	// phase 是事件与日志使用的业务阶段。
	phase agent.Phase
	// current 是预览归属（角色 / 页 / 块）。
	current *agent.CurrentWork
	// maxTokens 是输出上限。
	maxTokens *uint64
	// params 是按协议归一化的请求扩展字段。
	params map[string]any
}

// runSubagent 组装并执行一次子运行。
//
// system 只保留基础翻译提示（`system.md`）：角色规则与工具契约已拼在首条用户
// 消息里，避免高权重的 system 位置承载可变约束（ADR 0035 / 0043）。
func runSubagent(ctx *JobContext, spec subagentRun) (agent.RunOutcome, error) {
	client, err := ctx.model.NewClient()
	if err != nil {
		return agent.RunOutcome{}, &agent.RunError{Kind: agent.RunErrorKindInternal, Message: err.Error()}
	}
	request := agent.RunRequest{
		Role:             spec.role,
		System:           agent.SystemPrompt(),
		Prompt:           spec.prompt,
		Client:           client,
		Model:            ctx.model.Model,
		Tools:            spec.tools,
		Limits:           ctx.runLimits(),
		Sink:             ctx.runSink(),
		Scope:            ctx.scope,
		Budget:           ctx.budget,
		BudgetConfig:     ctx.budgetConfig,
		Compaction:       compactionFor(ctx),
		Scheduler:        ctx.scheduler,
		Phase:            spec.phase,
		Current:          spec.current,
		Cancel:           ctx.control.CancelToken().Child(),
		MaxTokens:        spec.maxTokens,
		AdditionalParams: spec.params,
	}

	result, err := agent.Run(context.Background(), request)
	if err != nil {
		return agent.RunOutcome{}, err
	}
	return result, nil
}
