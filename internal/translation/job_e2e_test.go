// 整篇翻译 Job 的离线端到端验收（迁移自 Rust
// `src-tauri/tests/translation_job_e2e.rs` 的全流程 / 重复启动 / 暂停恢复 /
// 取消 / 等待确认 / 预算耗尽与追加 / 内容拒绝与跳过 / 导出）。
//
// 驱动链是真实实现：`translation.Service` → supervisor → 协调者 Agent →
// 三角色子 Agent → 工具（扫描 / 翻译 / 审查 / 合并 / 发布）→ 产物落盘。假模型
// 只按请求内容给出脚本化回复，不接触真实凭据或网络。
package translation_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/translate"
	"github.com/gbandszxc/pixiv-tool/internal/translation"
)

// TestJobE2EFullFlowCompletesWithStablePageLineMapping 迁移自
// `full_job_completes_with_stable_page_line_mapping`：扫描 → 翻译 → 审查 →
// 合并 → 完成的完整闭环、页行映射、产物落盘与 `translation:job` 事件序列。
func TestJobE2EFullFlowCompletesWithStablePageLineMapping(t *testing.T) {
	h := newHarness(t, scriptedReply, nil)

	started := h.start(novel(), false)
	if started.State != contract.JobStateQueued {
		t.Fatalf("start 应立即返回 queued：%s", started.State)
	}
	if started.AlreadyTargetLanguage {
		t.Fatal("日文原文不应当是目标语言")
	}

	done := h.waitState(started.JobID, 120*time.Second,
		contract.JobStateCompleted, contract.JobStateNeedsAttention,
		contract.JobStatePaused, contract.JobStateCancelled)
	if done.State != contract.JobStateCompleted {
		for _, request := range h.model.snapshot() {
			view := parseRequest(request.body)
			names := make([]string, 0, len(view.calls))
			for _, call := range view.calls {
				names = append(names, call.name)
			}
			results := make([]string, 0, len(view.results))
			for name := range view.results {
				results = append(results, name)
			}
			t.Logf("请求 role=%s calls=%v results=%v last=%s", view.role, names, results, view.lastRole)
		}
		manifest := h.readManifest(5150, started.JobID)
		t.Fatalf("全流程应完成：state=%s message=%q error=%v last_error=%+v", done.State, done.Message, done.ErrorCode, manifest.LastError)
	}

	// Pass 1 走 dispatch_scan：扫描子 Agent 被实际派发；协调者不得直读整块正文。
	requests := h.model.snapshot()
	sawScanner := false
	for _, request := range requests {
		view := parseRequest(request.body)
		switch view.role {
		case "scanner":
			sawScanner = true
		case "main":
			if view.called("read_chunk") {
				t.Fatal("协调者不得直读整块正文（Pass 1 走 dispatch_scan）")
			}
		}
	}
	if !sawScanner {
		t.Fatal("应存在 scanner 角色的子 Agent 请求")
	}

	// manifest 终态。
	manifest := h.readManifest(5150, started.JobID)
	if manifest.State.String() != "completed" || manifest.Phase.String() != "publish" {
		t.Fatalf("manifest 终态不符：state=%s phase=%s", manifest.State, manifest.Phase)
	}
	if manifest.TargetLanguage != "zh-CN" || manifest.SourceLanguage != "ja" {
		t.Fatalf("语言记录不符：target=%q source=%q", manifest.TargetLanguage, manifest.SourceLanguage)
	}
	if manifest.Counts.Chunks < 2 {
		t.Fatalf("夹具应至少切出 2 块，实际 %d", manifest.Counts.Chunks)
	}

	// 快照必须带分块计划的块 ID（细分后 ID 不连续，前端不能按序号拼）。
	planRaw, err := os.ReadFile(filepath.Join(h.jobDir(5150, started.JobID), "preparation", "chunk-plan.json"))
	if err != nil {
		t.Fatalf("读取分块计划失败：%v", err)
	}
	var plan struct {
		Entries []struct {
			ID string `json:"id"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(planRaw, &plan); err != nil {
		t.Fatalf("解析分块计划失败：%v", err)
	}
	expected := make([]string, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		expected = append(expected, entry.ID)
	}
	if len(expected) == 0 {
		t.Fatal("分块计划不应为空")
	}
	if strings.Join(done.ChunkIDs, ",") != strings.Join(expected, ",") {
		t.Fatalf("快照 chunk_ids 必须与分块计划顺序一致：\n got %v\nwant %v", done.ChunkIDs, expected)
	}

	// 阅读器投影：页行映射与原文一致。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := h.service.Result(ctx, 5150)
	if err != nil {
		t.Fatalf("读取结果失败：%v", err)
	}
	if result == nil {
		t.Fatal("应有正式结果")
	}
	if result.Status != contract.PublishStatusComplete || result.Unresolved != 0 {
		t.Fatalf("结果状态不符：status=%s unresolved=%d", result.Status, result.Unresolved)
	}
	source, err := translate.ParseSource(novelText(), "zh-CN")
	if err != nil {
		t.Fatalf("解析原文失败：%v", err)
	}
	if len(result.Pages) != len(source.Pages) {
		t.Fatalf("页数与原文不一致：%d vs %d", len(result.Pages), len(source.Pages))
	}
	for _, page := range source.Pages {
		lines, ok := result.Pages[page.Page]
		if !ok {
			t.Fatalf("第 %d 页缺少译文", page.Page)
		}
		if len(lines) != len(page.Lines) {
			t.Fatalf("第 %d 页行数不一致：%d vs %d", page.Page, len(lines), len(page.Lines))
		}
		for index, line := range page.Lines {
			if lines[index].Line != line.Line {
				t.Fatalf("第 %d 页行号映射不一致：%d vs %d", page.Page, lines[index].Line, line.Line)
			}
			if strings.TrimSpace(lines[index].Text) == "" {
				t.Fatalf("第 %d 页第 %d 行译文为空", page.Page, line.Line)
			}
			if len(line.Segments) > 1 {
				if count := strings.Count(lines[index].Text, "中文译文"); count != len(line.Segments) {
					t.Fatalf("超长行每个片段都应进入同一行译文：page=%d line=%d segs=%d count=%d text=%q",
						page.Page, line.Line, len(line.Segments), count, lines[index].Text)
				}
			}
		}
	}

	// 合并稿规则。
	merged, err := os.ReadFile(filepath.Join(h.jobDir(5150, started.JobID), "output", "merged.md"))
	if err != nil {
		t.Fatalf("应写入合并稿：%v", err)
	}
	for _, needle := range []string{"## 中文标题", "汉字(hanzi)呀", "<!-- 图片占位 -->", "\n---\n"} {
		if !strings.Contains(string(merged), needle) {
			t.Fatalf("合并稿缺少 %q：\n%s", needle, merged)
		}
	}

	// 产物齐全。
	dir := h.jobDir(5150, started.JobID)
	for _, rel := range []string{
		"manifest.json",
		"settings_snapshot.json",
		"resources.json",
		"source/source.json",
		"source/input.json",
		"preparation/constraints.json",
		"preparation/chunk-plan.json",
		"reviews/merge-report.json",
		"output/result.json",
		"output/merged.md",
		"output/global-review.json",
		"checkpoints/latest.json",
	} {
		if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || info.IsDir() {
			t.Fatalf("缺少产物 %s：%v", rel, err)
		}
	}
	chunks, drafts, reviews := h.readArtifacts(5150, started.JobID)
	if len(chunks) == 0 || len(drafts) != len(chunks) || len(reviews) != len(chunks) {
		t.Fatalf("产物数量不符：chunks=%d drafts=%d reviews=%d", len(chunks), len(drafts), len(reviews))
	}
	for _, draft := range drafts {
		if draft.Version < 1 || !draft.Reviewed {
			t.Fatalf("草稿应已审查且版本 >= 1：%+v", draft)
		}
	}

	// 事件序号单调递增，终态 completed，且携带已翻译计数。
	events := h.sink.Events()
	if len(events) <= 5 {
		t.Fatalf("应有进度事件，实际 %d", len(events))
	}
	var lastSeq uint64
	for _, event := range events {
		if event.Seq <= lastSeq {
			t.Fatalf("事件 seq 必须单调递增：%d -> %d", lastSeq, event.Seq)
		}
		lastSeq = event.Seq
		if event.JobID != started.JobID || event.NovelID != 5150 {
			t.Fatalf("事件归属不符：%+v", event)
		}
	}
	last := events[len(events)-1]
	if last.State != contract.JobStateCompleted {
		t.Fatalf("终态事件状态 = %s", last.State)
	}
	translatedSeen := false
	for _, event := range events {
		if event.Counts.Translated > 0 {
			translatedSeen = true
		}
	}
	if !translatedSeen {
		t.Fatal("应有事件携带已翻译计数")
	}

	// 凭据只走请求头，不落盘、不进入请求体。
	for _, request := range requests {
		if strings.Contains(request.raw, e2eAPIKey) {
			t.Fatal("请求体不得包含凭据")
		}
	}
	manifestBytes, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	if strings.Contains(string(manifestBytes), e2eAPIKey) {
		t.Fatal("manifest 不得包含凭据")
	}

	// 导出：完成后可写出 txt / markdown。
	exported, err := h.service.ExportTranslation(ctx, 5150, []string{"txt", "markdown"}, nil)
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	if len(exported) != 2 {
		t.Fatalf("应导出两个文件：%v", exported)
	}
	for _, path := range exported {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("导出文件不存在：%s：%v", path, err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取导出文件失败：%v", err)
		}
		if !strings.Contains(string(content), "中文译文") {
			t.Fatalf("导出内容应包含译文：%s", path)
		}
	}
}

// TestJobE2EDuplicateStartJoinsExistingJob 迁移自
// `duplicate_start_joins_the_existing_job`：同输入同语言加入既有任务，force
// 强制新建；任务列表同时可见。
func TestJobE2EDuplicateStartJoinsExistingJob(t *testing.T) {
	h := newHarness(t, scriptedReply, nil)

	first := h.start(novel(), false)
	second := h.start(novel(), false)
	if first.JobID != second.JobID {
		t.Fatalf("同输入同语言应加入既有 Job：%s vs %s", first.JobID, second.JobID)
	}
	third := h.start(novel(), true)
	if third.JobID == first.JobID {
		t.Fatal("force 必须创建新 Job")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	list := h.service.Jobs(ctx)
	ids := make(map[string]bool, len(list.Jobs))
	for _, job := range list.Jobs {
		ids[job.JobID] = true
	}
	if !ids[first.JobID] || !ids[third.JobID] {
		t.Fatalf("任务列表应同时包含两个 Job：%v", list.Jobs)
	}

	// 等待两个任务都结束后再删除（避免与在途运行竞争）。
	h.waitState(first.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention, contract.JobStateCancelled)
	h.waitState(third.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention, contract.JobStateCancelled)
	if err := h.service.Delete(ctx, third.JobID); err != nil {
		t.Fatalf("删除应成功：%v", err)
	}
	if _, err := os.Stat(h.jobDir(5150, third.JobID)); !os.IsNotExist(err) {
		t.Fatalf("删除必须清掉整个 Job 目录：%v", err)
	}
}

// TestJobE2ESessionJournalRecordsFactsWithoutContent 迁移自
// `session_journal_records_facts_without_content`（并入全流程之后的断言）：
// 会话记录只含事实字段，不含原文、译文、提示词或凭据。
func TestJobE2ESessionJournalRecordsFactsWithoutContent(t *testing.T) {
	h := newHarness(t, scriptedReply, nil)
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("基础流程应完成：%s（%s）", done.State, done.Message)
	}
	dir := h.jobDir(5150, started.JobID)
	raw, err := os.ReadFile(filepath.Join(dir, "sessions", "journal.jsonl"))
	if err != nil {
		t.Fatalf("应写入会话记录：%v", err)
	}
	kinds := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("会话记录不是合法 JSON：%v：%s", err, line)
		}
		if kind, _ := record["kind"].(string); kind != "" {
			kinds[kind] = true
		}
		for _, forbidden := range []string{"text", "content", "prompt", "summary", "source", "translation"} {
			if _, exists := record[forbidden]; exists {
				t.Fatalf("会话记录不得包含正文字段 %s：%s", forbidden, line)
			}
		}
		for _, needle := range []string{"这是本段的中文译文", "第二頁の本文です", e2eAPIKey} {
			if strings.Contains(line, needle) {
				t.Fatalf("会话记录泄漏正文或凭据：%s", line)
			}
		}
	}
	for _, kind := range []string{"subtask_translate_done", "subtask_review_done", "main_run"} {
		if !kinds[kind] {
			t.Fatalf("缺少会话记录 kind=%s：%v", kind, kinds)
		}
	}
}

// TestJobE2EPauseThenResumeContinuesWithoutRedoingChunks 迁移自
// `pause_then_resume_continues_without_redoing_chunks`：暂停后从检查点恢复，
// 已完成且有效的块不重复请求翻译。
func TestJobE2EPauseThenResumeContinuesWithoutRedoingChunks(t *testing.T) {
	gate := newTestGate()
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && chunkHint(view.userText) == "c0002" && !gate.isOpen() {
			return modelReply{gate: gate}
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, nil)
	started := h.start(novel(), false)

	// 等 c0001 草稿落盘：暂停时已完成块必须保留。
	draftPath := filepath.Join(h.jobDir(5150, started.JobID), "chunks", "c0001.draft.json")
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(draftPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("c0001 草稿未在超时内落盘")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.service.Pause(ctx, started.JobID); err != nil {
		t.Fatalf("暂停失败：%v", err)
	}
	paused, err := h.service.Snapshot(ctx, started.JobID)
	if err != nil {
		t.Fatalf("暂停后快照失败：%v", err)
	}
	if paused.State != contract.JobStatePaused {
		t.Fatalf("暂停后状态应为 paused：%s（%s）", paused.State, paused.Message)
	}

	beforeC1 := h.model.translatorRequestsFor("c0001")
	if beforeC1 < 1 {
		t.Fatalf("c0001 已请求过翻译：%d", beforeC1)
	}
	gate.open()
	if err := h.service.Resume(ctx, started.JobID); err != nil {
		t.Fatalf("恢复失败：%v", err)
	}
	done := h.waitState(started.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("恢复后应完成：%s（%s）", done.State, done.Message)
	}
	if got := h.model.translatorRequestsFor("c0001"); got != beforeC1 {
		t.Fatalf("已完成且有效的块不得重复请求：%d -> %d", beforeC1, got)
	}
	if h.model.translatorRequestsFor("c0002") < 1 {
		t.Fatal("未完成块应重新请求")
	}
}

// TestJobE2ECancelStopsImmediatelyAndKeepsCheckpoint 迁移自
// `cancel_stops_immediately_and_keeps_checkpoint`。
func TestJobE2ECancelStopsImmediatelyAndKeepsCheckpoint(t *testing.T) {
	gate := newTestGate()
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && !gate.isOpen() {
			return modelReply{gate: gate}
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, nil)
	started := h.start(novel(), false)

	deadline := time.Now().Add(30 * time.Second)
	for h.model.translatorRequests() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("应至少发起一次翻译请求")
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := len(h.model.snapshot())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.service.Cancel(ctx, started.JobID); err != nil {
		t.Fatalf("取消失败：%v", err)
	}
	settled, err := h.service.Snapshot(ctx, started.JobID)
	if err != nil {
		t.Fatalf("取消后快照失败：%v", err)
	}
	if settled.State != contract.JobStateCancelled {
		t.Fatalf("取消后状态应为 cancelled：%s", settled.State)
	}

	// 取消瞬间可能已有请求体被服务端读入；先等其落地，再断言此后完全静止。
	time.Sleep(300 * time.Millisecond)
	stable := len(h.model.snapshot())
	if stable < before {
		t.Fatalf("请求数不应回退：%d -> %d", before, stable)
	}
	time.Sleep(300 * time.Millisecond)
	if got := len(h.model.snapshot()); got != stable {
		t.Fatalf("取消后不得继续请求模型：%d -> %d", stable, got)
	}

	// 检查点保留（目录与 manifest 仍在，可查看已提交产物）。
	dir := h.jobDir(5150, started.JobID)
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("检查点 manifest 应保留：%v", err)
	}
	if manifest := h.readManifest(5150, started.JobID); manifest.State.String() != "cancelled" {
		t.Fatalf("manifest 状态应为 cancelled：%s", manifest.State)
	}
}

// TestJobE2EConfirmationModeWaitsForConfirmThenContinues 迁移自
// `confirmation_mode_waits_for_confirm_then_continues`：确认前不开始翻译，
// 用户修改的术语优先并递增版本。
func TestJobE2EConfirmationModeWaitsForConfirmThenContinues(t *testing.T) {
	h := newHarness(t, scriptedReply, func(settings *config.Settings) {
		settings.TranslationConfirmBeforeStart = true
	})
	started := h.start(novel(), false)
	waiting := h.waitState(started.JobID, 60*time.Second,
		contract.JobStateAwaitingConfirmation, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if waiting.State != contract.JobStateAwaitingConfirmation {
		t.Fatalf("确认模式应停在 awaiting_confirmation：%s（%s）", waiting.State, waiting.Message)
	}
	if got := h.model.translatorRequests(); got != 0 {
		t.Fatalf("确认前不得开始翻译：%d", got)
	}
	if waiting.ConstraintVersion < 1 {
		t.Fatalf("冻结后应有约束版本：%d", waiting.ConstraintVersion)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	before, err := h.service.Constraints(ctx, started.JobID)
	if err != nil {
		t.Fatalf("确认前可读取约束：%v", err)
	}
	if !before.Frozen || !before.AwaitingConfirmation || before.Version < 1 {
		t.Fatalf("确认前约束视图不符：%+v", before)
	}
	heroFound := false
	for _, term := range before.Terms {
		if term.SourceTerm == "勇者" && term.LockedTranslation == "勇士" {
			heroFound = true
		}
	}
	if !heroFound {
		t.Fatalf("冻结术语应可见：%+v", before.Terms)
	}

	edits := translation.ConstraintEdit{
		Terms: []translation.ConstraintTermEdit{{
			SourceTerm:        "勇者",
			LockedTranslation: "英杰",
			TermType:          "character",
			Notes:             "用户确认",
		}},
		Style: "第三人称，书面语",
	}
	if err := h.service.Confirm(ctx, started.JobID, edits); err != nil {
		t.Fatalf("确认失败：%v", err)
	}
	done := h.waitState(started.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("确认后应完成：%s（%s）", done.State, done.Message)
	}

	constraints := h.readConstraints(5150, started.JobID)
	if constraints.Version < 2 || constraints.Style != "第三人称，书面语" {
		t.Fatalf("用户确认应递增版本并写入风格：%+v", constraints)
	}
	heroValue := ""
	for _, term := range constraints.Terms {
		if term.SourceTerm == "勇者" {
			heroValue = term.LockedTranslation
		}
	}
	if heroValue != "英杰" {
		t.Fatalf("用户值优先：%q", heroValue)
	}

	after, err := h.service.Constraints(ctx, started.JobID)
	if err != nil {
		t.Fatalf("确认后可读取约束：%v", err)
	}
	if after.AwaitingConfirmation || !after.Frozen || after.Version < 2 || after.Style != "第三人称，书面语" {
		t.Fatalf("确认后约束视图不符：%+v", after)
	}
	for _, term := range after.Terms {
		if term.SourceTerm == "勇者" && term.LockedTranslation != "英杰" {
			t.Fatalf("确认后用户值优先：%+v", term)
		}
	}

	// 未知 Job 返回明确错误，不 panic。
	if _, err := h.service.Constraints(ctx, "20260101000000-abcdef"); err == nil {
		t.Fatal("未知 Job 应返回错误")
	}
	if _, err := h.service.Issues(ctx, "20260101000000-abcdef"); err == nil {
		t.Fatal("未知 Job 应返回错误")
	}
}

// TestJobE2EAwaitingConfirmationSurvivesRestart 迁移自
// `awaiting_confirmation_survives_process_restart`：等待确认是持久状态，
// 新服务实例可看到约束并完成确认；进入等待时发送一次系统通知。
func TestJobE2EAwaitingConfirmationSurvivesRestart(t *testing.T) {
	h := newHarness(t, scriptedReply, func(settings *config.Settings) {
		settings.TranslationConfirmBeforeStart = true
	})
	started := h.start(novel(), false)
	waiting := h.waitState(started.JobID, 60*time.Second,
		contract.JobStateAwaitingConfirmation, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if waiting.State != contract.JobStateAwaitingConfirmation {
		t.Fatalf("应停在等待确认：%s（%s）", waiting.State, waiting.Message)
	}
	if got := h.model.translatorRequests(); got != 0 {
		t.Fatalf("确认前不得开始翻译：%d", got)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(h.sink.Notifications()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("等待确认应发送一次系统通知")
		}
		time.Sleep(10 * time.Millisecond)
	}
	notification := h.sink.Notifications()[0]
	if !strings.Contains(notification.Title, "术语") || !strings.Contains(notification.Body, "测试小说") {
		t.Fatalf("通知文案不符：%q / %q", notification.Title, notification.Body)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	restarted, _ := h.restartService()
	visible, err := restarted.Constraints(ctx, started.JobID)
	if err != nil {
		t.Fatalf("重启后仍能看到约束：%v", err)
	}
	if !visible.AwaitingConfirmation {
		t.Fatal("磁盘状态仍是等待确认")
	}
	if err := restarted.Confirm(ctx, started.JobID, translation.ConstraintEdit{Style: "第一人称，口语"}); err != nil {
		t.Fatalf("重启后仍可确认：%v", err)
	}
	done := h.waitState(started.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("确认后应完成：%s（%s）", done.State, done.Message)
	}
}

// TestJobE2EBudgetExhaustionThenGrantBudgetCompletes 覆盖「预算耗尽 → 追加 →
// 恢复完成」：耗尽时绝不冒充完成，追加后从检查点继续。
func TestJobE2EBudgetExhaustionThenGrantBudgetCompletes(t *testing.T) {
	h := newHarness(t, scriptedReply, func(settings *config.Settings) {
		settings.TranslationCallBudget = 1
	})
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 60*time.Second,
		contract.JobStateNeedsAttention, contract.JobStateCompleted, contract.JobStatePaused)
	if done.State != contract.JobStateNeedsAttention {
		t.Fatalf("预算耗尽应停在 needs_attention：%s（%s）", done.State, done.Message)
	}
	if done.ErrorCode == nil || *done.ErrorCode != "budget_exhausted" {
		t.Fatalf("预算耗尽错误码不符：%v", done.ErrorCode)
	}
	if done.Budget.Used != 1 || done.Budget.Limit != 1 {
		t.Fatalf("预算快照不符：%+v", done.Budget)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	granted, err := h.service.GrantBudget(ctx, started.JobID, 64)
	if err != nil {
		t.Fatalf("追加预算失败：%v", err)
	}
	if granted.ManualExtra != 64 || granted.Limit != 65 || granted.Remaining < 64 {
		t.Fatalf("追加后的预算快照不符：%+v", granted)
	}
	if err := h.service.Resume(ctx, started.JobID); err != nil {
		t.Fatalf("追加预算后恢复失败：%v", err)
	}
	final := h.waitState(started.JobID, 180*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if final.State != contract.JobStateCompleted {
		t.Fatalf("追加预算后应完成：%s（%s）", final.State, final.Message)
	}
	manifest := h.readManifest(5150, started.JobID)
	if manifest.Attempts.ManualExtra != 64 {
		t.Fatalf("manifest 应持久化手动追加额度：%+v", manifest.Attempts)
	}
	if final.Budget.Used <= 1 {
		t.Fatalf("继续运行应消耗追加的额度：%+v", final.Budget)
	}
}

// TestJobE2EContentRefusalFailsFastThenSkipCompletes 覆盖「内容拒绝快速失败 →
// 跳过被拒块 → 继续完成」：被拒块只重试一次，跳过前不再请求模型；跳过块在
// 产物页行中回退原文。
func TestJobE2EContentRefusalFailsFastThenSkipCompletes(t *testing.T) {
	const refusedChunk = "c0002"
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && chunkHint(view.userText) == refusedChunk {
			if !view.called("read_chunk") {
				return translatorNext(view)
			}
			return textReply("chunk_id=" + refusedChunk + " status=failed reason=prohibited_content detail=无法处理该块")
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, nil)
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 120*time.Second,
		contract.JobStateNeedsAttention, contract.JobStateCompleted, contract.JobStatePaused)
	if done.State != contract.JobStateNeedsAttention {
		t.Fatalf("内容拒绝不得冒充完成：%s（%s）", done.State, done.Message)
	}
	if done.ErrorCode == nil || *done.ErrorCode != "content_refused" {
		manifest := h.readManifest(5150, started.JobID)
		t.Fatalf("错误码应为 content_refused：%v（消息=%q last_error=%+v）", done.ErrorCode, done.Message, manifest.LastError)
	}
	manifest := h.readManifest(5150, started.JobID)
	if manifest.RefusedChunks[refusedChunk] != "prohibited_content" {
		t.Fatalf("被拒块原因码应持久化：%+v", manifest.RefusedChunks)
	}
	if runs := h.model.translatorRunsFor(refusedChunk); runs != 2 {
		t.Fatalf("内容拒绝应恰好重试一次（共 2 次派发），实际 %d", runs)
	}
	beforeSkip := h.model.translatorRequestsFor(refusedChunk)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := h.service.SkipChunks(ctx, started.JobID, []string{refusedChunk}); err != nil {
		t.Fatalf("跳过分块失败：%v", err)
	}
	final := h.waitState(started.JobID, 180*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if final.State != contract.JobStateCompleted {
		t.Fatalf("跳过后应完成：%s（%s）", final.State, final.Message)
	}
	if got := h.model.translatorRequestsFor(refusedChunk); got != beforeSkip {
		t.Fatalf("被拒块跳过后不得再请求模型：%d -> %d", beforeSkip, got)
	}
	skippedManifest := h.readManifest(5150, started.JobID)
	skippedFound := false
	for _, id := range skippedManifest.SkippedChunks {
		if id == refusedChunk {
			skippedFound = true
		}
	}
	if !skippedFound {
		t.Fatalf("跳过的块应写入 manifest：%+v", skippedManifest.SkippedChunks)
	}

	chunks, _, _ := h.readArtifacts(5150, started.JobID)
	var sourceText string
	for _, chunk := range chunks {
		if chunk.ID != refusedChunk {
			continue
		}
		for _, segment := range chunk.Segments {
			if segment.Kind == translate.SegmentKindText && len(segment.Text) > 3 {
				sourceText = segment.Text
				break
			}
		}
	}
	if sourceText == "" {
		t.Fatal("被拒块应包含普通文本片段")
	}
	merged, err := os.ReadFile(filepath.Join(h.jobDir(5150, started.JobID), "output", "merged.md"))
	if err != nil {
		t.Fatalf("读取合并稿失败：%v", err)
	}
	if !strings.Contains(string(merged), sourceText) {
		t.Fatalf("跳过块应在合并稿中回退原文：%q\n%s", sourceText, merged)
	}
	result, err := h.service.Result(ctx, 5150)
	if err != nil || result == nil {
		t.Fatalf("应有正式结果：%v", err)
	}
	if result.Status != contract.PublishStatusComplete {
		t.Fatalf("跳过后结果状态应为 complete：%s", result.Status)
	}
}

// TestJobE2EResumeAfterRestartRebuildsJobFromDisk 迁移自
// `resume_after_restart_rebuilds_job_from_disk`：不依赖进程内句柄，重启后用同一
// 数据目录从磁盘重建上下文并续跑；预算从 manifest 还原。
func TestJobE2EResumeAfterRestartRebuildsJobFromDisk(t *testing.T) {
	gate := newTestGate()
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && chunkHint(view.userText) == "c0002" && !gate.isOpen() {
			return modelReply{gate: gate}
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, nil)
	started := h.start(novel(), false)
	draftPath := filepath.Join(h.jobDir(5150, started.JobID), "chunks", "c0001.draft.json")
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(draftPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("c0001 草稿未在超时内落盘")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := h.service.Pause(ctx, started.JobID); err != nil {
		t.Fatalf("暂停失败：%v", err)
	}
	beforeC1 := h.model.translatorRequestsFor("c0001")
	paused, err := h.service.Snapshot(ctx, started.JobID)
	if err != nil || paused.State != contract.JobStatePaused {
		t.Fatalf("暂停状态不符：%+v err=%v", paused, err)
	}

	// 模拟应用重启：全新服务实例（同一数据目录）+ 恢复扫描。
	gate.open()
	restarted, sink2 := h.restartService()
	recovered, err := restarted.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("恢复扫描失败：%v", err)
	}
	if len(recovered) != 0 {
		t.Fatalf("暂停是稳定检查点，不应被恢复扫描改动：%v", recovered)
	}
	afterScan, err := restarted.Snapshot(ctx, started.JobID)
	if err != nil {
		t.Fatalf("重启后快照失败：%v", err)
	}
	if afterScan.State != contract.JobStatePaused {
		t.Fatalf("暂停状态跨重启保持：%s", afterScan.State)
	}

	if err := restarted.Resume(ctx, started.JobID); err != nil {
		t.Fatalf("重启后恢复失败：%v", err)
	}
	done := h.waitState(started.JobID, 180*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("重启后应能完成：%s（%s）", done.State, done.Message)
	}
	if got := h.model.translatorRequestsFor("c0001"); got != beforeC1 {
		t.Fatalf("重启恢复不得重复请求已完成块：%d -> %d", beforeC1, got)
	}
	if h.model.translatorRequestsFor("c0002") < 1 {
		t.Fatal("未完成块应重新请求")
	}
	if done.Budget.Used == 0 || done.Budget.Limit == 0 {
		t.Fatalf("预算用量应从 manifest 还原：%+v", done.Budget)
	}
	if sink2.IsEmpty() {
		t.Fatal("重启后的实例应广播事件")
	}
	result, err := restarted.Result(ctx, 5150)
	if err != nil || result == nil || result.Status != contract.PublishStatusComplete {
		t.Fatalf("重启后应产出完整结果：%+v err=%v", result, err)
	}
}

// TestJobE2EIssuesViewAggregatesAndExcludesPassedChunks 迁移自
// `issues_command_aggregates_reviews_and_excludes_passed_chunks`：汇总按严重度
// 稳定排序、通过块不进入未解决清单、不泄漏原文 / 译文。
func TestJobE2EIssuesViewAggregatesAndExcludesPassedChunks(t *testing.T) {
	h := newHarness(t, scriptedReply, nil)
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("基础流程应完成：%s（%s）", done.State, done.Message)
	}

	// 翻转 c0001 的审查结论，制造一个有问题块；c0002 保持通过。
	artifacts := h.jobArtifacts(5150, started.JobID)
	draft, found, err := artifacts.ReadDraft("c0001")
	if err != nil || !found {
		t.Fatalf("c0001 应有草稿：found=%v err=%v", found, err)
	}
	chunks, _, _ := h.readArtifacts(5150, started.JobID)
	var firstSegment, secondSegment string
	for _, chunk := range chunks {
		if chunk.ID != "c0001" {
			continue
		}
		if len(chunk.Segments) > 0 {
			firstSegment = chunk.Segments[0].ID
		}
		if len(chunk.Segments) > 1 {
			secondSegment = chunk.Segments[1].ID
		}
	}
	if secondSegment == "" {
		secondSegment = firstSegment
	}
	if err := artifacts.WriteReview(&translate.Review{
		ChunkID:      "c0001",
		DraftVersion: draft.Version,
		Verdict:      translate.ReviewVerdictNeedsFix,
		Issues: []translate.Issue{
			{SegmentID: firstSegment, Kind: "style", Severity: translate.SeverityMinor, Detail: "语气与冻结风格不一致"},
			{SegmentID: firstSegment, Kind: "omission", Severity: translate.SeverityCritical, Detail: "漏译一个片段"},
			{SegmentID: secondSegment, Kind: "term", Severity: translate.SeverityMajor, Detail: "术语与冻结约束不一致"},
		},
		Notes: "存在阻断问题",
	}); err != nil {
		t.Fatalf("写入审查结论失败：%v", err)
	}

	// 新实例（无内存句柄）走磁盘路径，验证命令不依赖运行态。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fresh, _ := h.restartService()
	view, err := fresh.Issues(ctx, started.JobID)
	if err != nil {
		t.Fatalf("问题汇总可读：%v", err)
	}
	if len(view.Issues) != 3 {
		t.Fatalf("应有 3 条问题：%+v", view.Issues)
	}
	wantSeverities := []contract.Severity{contract.SeverityCritical, contract.SeverityMajor, contract.SeverityMinor}
	for index, issue := range view.Issues {
		if issue.ChunkID != "c0001" {
			t.Fatalf("问题应全部属于 c0001：%+v", issue)
		}
		if issue.Severity != wantSeverities[index] {
			t.Fatalf("严重度排序不符：%v", view.Issues)
		}
		if len([]rune(issue.Detail)) > 301 {
			t.Fatalf("detail 必须限长：%q", issue.Detail)
		}
	}
	if len(view.AffectedChunks) != 1 || view.AffectedChunks[0] != "c0001" {
		t.Fatalf("受影响块不符：%v", view.AffectedChunks)
	}
	unresolved := strings.Join(view.UnresolvedChunks, ",")
	if !strings.Contains(unresolved, "c0001") || strings.Contains(unresolved, "c0002") {
		t.Fatalf("未解决清单不符：%v", view.UnresolvedChunks)
	}
	if view.Reviewed+1 != view.Total || view.Total < 2 {
		t.Fatalf("只有 pass 的块计入 reviewed：reviewed=%d total=%d", view.Reviewed, view.Total)
	}
	serialized, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("序列化问题汇总失败：%v", err)
	}
	for _, needle := range []string{"第二頁の本文です", "这是本段的中文译文"} {
		if strings.Contains(string(serialized), needle) {
			t.Fatalf("汇总不得含原文 / 译文：%s", serialized)
		}
	}
}

// TestJobE2EMinorOnlyReviewStillPublishes 迁移自
// `minor_only_review_still_publishes`：pass 携带的 minor 不阻塞发布，也不计入
// 未解决项。
func TestJobE2EMinorOnlyReviewStillPublishes(t *testing.T) {
	fns := scriptFns{reviewer: func(view requestView) modelReply {
		return reviewerWith(view, func(chunkID string) modelReply {
			if chunkID == "c0001" {
				return toolCallReply("r3", "submit_review", map[string]any{
					"chunk_id": chunkID,
					"verdict":  "pass",
					"issues": []any{map[string]any{
						"segment_id": reviewTargetSegment(view),
						"kind":       "style",
						"severity":   "minor",
						"detail":     "表达可再润色，不改变原意",
					}},
					"notes": "覆盖与事实核对通过，仅一条润色建议",
				})
			}
			return toolCallReply("r3", "submit_review", map[string]any{
				"chunk_id": chunkID,
				"verdict":  "pass",
				"issues":   []any{},
				"notes":    "逐片段对照通过",
			})
		})
	}}
	h := newHarness(t, func(body map[string]any) modelReply { return scriptedWith(body, fns) }, nil)
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 120*time.Second,
		contract.JobStateCompleted, contract.JobStateNeedsAttention, contract.JobStateCancelled)
	if done.State != contract.JobStateCompleted {
		t.Fatalf("仅 minor 建议不得阻断交付：%s（%s）", done.State, done.Message)
	}
	dir := h.jobDir(5150, started.JobID)
	for _, rel := range []string{"output/merged.md", "output/result.json"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("交付必须产出 %s：%v", rel, err)
		}
	}
	if manifest := h.readManifest(5150, started.JobID); manifest.State.String() != "completed" {
		t.Fatalf("manifest 状态应为 completed：%s", manifest.State)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := h.service.Result(ctx, 5150)
	if err != nil || result == nil || result.Status != contract.PublishStatusComplete || result.Unresolved != 0 {
		t.Fatalf("结果状态不符：%+v err=%v", result, err)
	}
	view, err := h.service.Issues(ctx, started.JobID)
	if err != nil {
		t.Fatalf("问题汇总可读：%v", err)
	}
	if view.Total < 2 || view.Reviewed != view.Total {
		t.Fatalf("带 minor 的 pass 块也应计入 reviewed：reviewed=%d total=%d", view.Reviewed, view.Total)
	}
	minorSeen := false
	for _, issue := range view.Issues {
		if issue.ChunkID == "c0001" && issue.Severity == contract.SeverityMinor {
			minorSeen = true
		}
	}
	if !minorSeen {
		t.Fatalf("minor 建议仍应被记录：%+v", view.Issues)
	}
	for _, chunkID := range view.UnresolvedChunks {
		if chunkID == "c0001" {
			t.Fatalf("只有 minor 的块不得进入 unresolved：%v", view.UnresolvedChunks)
		}
	}
	_, drafts, reviews := h.readArtifacts(5150, started.JobID)
	for _, draft := range drafts {
		if draft.ChunkID == "c0001" && !draft.Reviewed {
			t.Fatal("pass 的块草稿必须标记已审查")
		}
	}
	for _, review := range reviews {
		if review.ChunkID != "c0001" {
			continue
		}
		if review.Verdict != translate.ReviewVerdictPass {
			t.Fatalf("c0001 审查结论应为 pass：%+v", review)
		}
		for _, issue := range review.Issues {
			if issue.Severity != translate.SeverityMinor {
				t.Fatalf("pass 携带的问题只能是 minor：%+v", issue)
			}
		}
	}
}

// TestJobE2ETwoNovelsRunConcurrentlyWithoutCrossingJobs 迁移自
// `two_novels_run_concurrently_without_crossing_jobs`：两本小说同时运行、产物
// 互不串页串块，各自目录 / manifest / 结果与事件归属独立。
func TestJobE2ETwoNovelsRunConcurrentlyWithoutCrossingJobs(t *testing.T) {
	gate := newTestGate()
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && !gate.isOpen() {
			return modelReply{gate: gate}
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, func(settings *config.Settings) {
		settings.TranslationAgentActiveNovels = 2
		settings.TranslationAgentGlobalConcurrency = 4
		settings.TranslationAgentAdaptiveConcurrency = false
	})
	a := h.start(novelA(), false)
	b := h.start(novelB(), false)
	if a.JobID == b.JobID {
		t.Fatal("不同小说必须拥有不同 Job")
	}

	// 等两本小说都进入 running 且调度器同时持有两个活跃小说槽位。
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		aSnapshot, aErr := h.service.Snapshot(ctx, a.JobID)
		bSnapshot, bErr := h.service.Snapshot(ctx, b.JobID)
		cancel()
		if aErr == nil && bErr == nil &&
			aSnapshot.State == contract.JobStateRunning && bSnapshot.State == contract.JobStateRunning &&
			h.service.Scheduler().ActiveNovelCount() == 2 && h.model.translatorRequests() >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("两本小说未能同时运行：甲=%+v 乙=%+v active=%d translator=%d",
				aSnapshot, bSnapshot, h.service.Scheduler().ActiveNovelCount(), h.model.translatorRequests())
		}
		time.Sleep(15 * time.Millisecond)
	}
	gate.open()

	doneA := h.waitState(a.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention, contract.JobStateCancelled)
	doneB := h.waitState(b.JobID, 120*time.Second, contract.JobStateCompleted, contract.JobStateNeedsAttention, contract.JobStateCancelled)
	if doneA.State != contract.JobStateCompleted || doneB.State != contract.JobStateCompleted {
		t.Fatalf("两本小说都应完成：甲=%s（%s） 乙=%s（%s）",
			doneA.State, doneA.Message, doneB.State, doneB.Message)
	}

	// 各自目录 / manifest / 结果互不覆盖。
	dirA := h.jobDir(6001, a.JobID)
	dirB := h.jobDir(6002, b.JobID)
	if dirA == dirB {
		t.Fatal("两本小说的 Job 目录必须不同")
	}
	for _, dir := range []string{dirA, dirB} {
		if _, err := os.Stat(filepath.Join(dir, "output", "result.json")); err != nil {
			t.Fatalf("任务缺少结果：%s：%v", dir, err)
		}
	}
	if manifest := h.readManifest(6001, a.JobID); manifest.NovelID != 6001 {
		t.Fatalf("甲 manifest 归属错误：%d", manifest.NovelID)
	}
	if manifest := h.readManifest(6002, b.JobID); manifest.NovelID != 6002 {
		t.Fatalf("乙 manifest 归属错误：%d", manifest.NovelID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resultA, err := h.service.Result(ctx, 6001)
	if err != nil || resultA == nil {
		t.Fatalf("甲结果不可读：%v", err)
	}
	resultB, err := h.service.Result(ctx, 6002)
	if err != nil || resultB == nil {
		t.Fatalf("乙结果不可读：%v", err)
	}
	if resultA.NovelID != 6001 || resultB.NovelID != 6002 {
		t.Fatalf("结果归属错误：%d / %d", resultA.NovelID, resultB.NovelID)
	}
	if len(resultA.Pages) == len(resultB.Pages) {
		t.Fatalf("两本页数不同，能区分结果归属：%d", len(resultA.Pages))
	}

	// 产物不串页 / 串块：每块原文都来自本 Job 的小说，草稿片段与块一一对应。
	for _, item := range []struct {
		novel contract.NovelInput
		jobID string
		label string
	}{
		{novelA(), a.JobID, "甲"},
		{novelB(), b.JobID, "乙"},
	} {
		chunks, drafts, reviews := h.readArtifacts(item.novel.NovelID, item.jobID)
		if len(chunks) == 0 || len(drafts) != len(chunks) || len(reviews) != len(chunks) {
			t.Fatalf("%s 产物数量不符：chunks=%d drafts=%d reviews=%d",
				item.label, len(chunks), len(drafts), len(reviews))
		}
		for _, chunk := range chunks {
			for _, segment := range chunk.Segments {
				if !strings.Contains(item.novel.Content, segment.Text) {
					t.Fatalf("%s Job 混入其他小说原文：%q", item.label, segment.Text)
				}
			}
			var draft translate.Draft
			for _, candidate := range drafts {
				if candidate.ChunkID == chunk.ID {
					draft = candidate
				}
			}
			if len(draft.Segments) != len(chunk.Segments) {
				t.Fatalf("%s 块 %s 草稿片段数不符", item.label, chunk.ID)
			}
			for index, segment := range chunk.Segments {
				if draft.Segments[index].ID != segment.ID {
					t.Fatalf("%s 块 %s 片段顺序必须一致", item.label, chunk.ID)
				}
			}
		}
	}

	// 每个 Job 的事件 seq 各自独立、严格递增。
	events := h.sink.Events()
	for _, jobID := range []string{a.JobID, b.JobID} {
		var lastSeq uint64
		count := 0
		for _, event := range events {
			if event.JobID != jobID {
				continue
			}
			count++
			if event.Seq <= lastSeq {
				t.Fatalf("同一 Job 的事件 seq 必须单调递增：%d -> %d", lastSeq, event.Seq)
			}
			lastSeq = event.Seq
		}
		if count <= 3 {
			t.Fatalf("每个 Job 都应有进度事件：%d", count)
		}
	}
}

// TestJobE2EDroppedConnectionFailsChunkWithoutCompletingJob 迁移自
// `dropped_connection_fails_the_chunk_without_completing_the_job`：翻译流被截断
// 时不得冒充完成；失败块的草稿不得被记为完成，正式结果不得为 Complete。
func TestJobE2EDroppedConnectionFailsChunkWithoutCompletingJob(t *testing.T) {
	const brokenChunk = "c0002"
	handler := func(body map[string]any) modelReply {
		view := parseRequest(body)
		if view.role == "translator" && chunkHint(view.userText) == brokenChunk {
			// 只发响应头就断开：客户端读到 EOF 而没有结束帧。
			return modelReply{abort: true}
		}
		return scriptedReply(body)
	}
	h := newHarness(t, handler, nil)
	started := h.start(novel(), false)
	done := h.waitState(started.JobID, 120*time.Second,
		contract.JobStateNeedsAttention, contract.JobStateCompleted, contract.JobStatePaused)
	if done.State != contract.JobStateNeedsAttention {
		t.Fatalf("断线后不得冒充完成：%s（%s）", done.State, done.Message)
	}
	manifest := h.readManifest(5150, started.JobID)
	if manifest.State.String() != "needs_attention" {
		t.Fatalf("manifest 状态应为 needs_attention：%s", manifest.State)
	}
	if manifest.LastError == nil || manifest.LastError.Code == "" {
		t.Fatalf("manifest 应记录失败错误码：%+v", manifest.LastError)
	}
	chunks, drafts, _ := h.readArtifacts(5150, started.JobID)
	if len(drafts) >= len(chunks) {
		t.Fatalf("失败块的草稿不得被记为完成：%d/%d", len(drafts), len(chunks))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := h.service.Result(ctx, 5150)
	if err != nil {
		t.Fatalf("读取结果失败：%v", err)
	}
	if result != nil && result.Status == contract.PublishStatusComplete {
		t.Fatal("未通过审查不得产出正式完整结果")
	}
}
