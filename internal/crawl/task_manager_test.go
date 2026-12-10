package crawl

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

func baseParams(category, sourceType, sourceID string, outputDir string) CreateTaskParams {
	return CreateTaskParams{
		SourceType: sourceType,
		SourceID:   sourceID,
		Formats:    []string{"txt", "markdown"},
		Category:   category,
		Cookies:    map[string]string{"PHPSESSID": "sess"},
		Settings:   testSettings(outputDir),
		Sink:       newCaptureSink(),
	}
}

// TestCreateTaskRejectsUnknownCategory 对应 Rust `create_task_rejects_unknown_category`。
func TestCreateTaskRejectsUnknownCategory(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	_, err := manager.CreateTask(context.Background(), baseParams("manga", "single", "1", dir))
	if err == nil || err.Error() != "未知任务分类: manga" {
		t.Fatalf("错误文案不符: %v", err)
	}
	rows, listErr := manager.ListTasks(context.Background(), nil)
	if listErr != nil || len(rows) != 0 {
		t.Fatalf("校验失败不应落库: %v %v", rows, listErr)
	}
}

// TestCreateTaskRejectsUnknownSourceType 对应 Rust `create_task_rejects_unknown_source_type`。
func TestCreateTaskRejectsUnknownSourceType(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	cases := []struct{ category, sourceType string }{
		{"novel", "box"},
		{"illustration", "series"},
	}
	for _, tc := range cases {
		_, err := manager.CreateTask(context.Background(), baseParams(tc.category, tc.sourceType, "1", dir))
		want := "未知来源类型: " + tc.sourceType
		if err == nil || err.Error() != want {
			t.Fatalf("%s/%s 错误文案不符: %v", tc.category, tc.sourceType, err)
		}
	}
	if rows, _ := manager.ListTasks(context.Background(), nil); len(rows) != 0 {
		t.Fatalf("校验失败不应落库: %v", rows)
	}
}

// TestCreateTaskRejectsMissingOrBlankPHPSESSID 对应 Rust
// `create_task_rejects_missing_or_blank_phpsessid`。
func TestCreateTaskRejectsMissingOrBlankPHPSESSID(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	for _, cookies := range []map[string]string{nil, {}, {"PHPSESSID": "   "}} {
		params := baseParams("novel", "single", "1", dir)
		params.Cookies = cookies
		_, err := manager.CreateTask(context.Background(), params)
		if err == nil || err.Error() != "未登录，请先登录" {
			t.Fatalf("cookies=%v 错误文案不符: %v", cookies, err)
		}
	}
}

// TestCreateTaskValidatesSourceID 保护非法 / 非正来源 id 的文案与不落库。
func TestCreateTaskValidatesSourceID(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	cases := []struct{ id, want string }{
		{"abc", "来源 ID 必须是数字: abc"},
		{"0", "来源 ID 必须是正整数"},
		{"-5", "来源 ID 必须是正整数"},
	}
	for _, tc := range cases {
		_, err := manager.CreateTask(context.Background(), baseParams("novel", "single", tc.id, dir))
		if err == nil || err.Error() != tc.want {
			t.Fatalf("id=%q 错误文案不符: %v", tc.id, err)
		}
	}
	if rows, _ := manager.ListTasks(context.Background(), nil); len(rows) != 0 {
		t.Fatalf("校验失败不应落库: %v", rows)
	}
}

// TestNormalizePages 保护页码校验与归一（Rust `normalize_pages`）。
func TestNormalizePages(t *testing.T) {
	if got, err := normalizePages(nil); err != nil || got != nil {
		t.Fatalf("nil 应表示全部页: %v %v", got, err)
	}
	for _, bad := range [][]int64{{}, {-1}, {0, -2}} {
		if _, err := normalizePages(bad); err == nil || err.Error() != "页码必须是非负整数" {
			t.Fatalf("非法页码 %v 应报错: %v", bad, err)
		}
	}
	got, err := normalizePages([]int64{2, 0, 2, 1})
	if err != nil {
		t.Fatalf("合法页码解析失败: %v", err)
	}
	want := []int{0, 1, 2}
	if len(got) != len(want) {
		t.Fatalf("页数不符: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("去重升序不符: %v", got)
		}
	}
}

// TestCreateTaskPagesOnlyForIllustrationSingle 保护 pages 仅对插画单作品生效。
func TestCreateTaskPagesOnlyForIllustrationSingle(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir, WithAPIFactory(func(map[string]string) (*pixiv.API, error) {
		return nil, errors.New("boom")
	}))

	// 空数组 / 含负数 → 业务错误，不落库。
	for _, pages := range [][]int64{{}, {-1}} {
		params := baseParams("illustration", "single", "100", dir)
		params.Pages = pages
		_, err := manager.CreateTask(context.Background(), params)
		if err == nil || err.Error() != "页码必须是非负整数" {
			t.Fatalf("pages=%v 错误文案不符: %v", pages, err)
		}
	}
	if rows, _ := manager.ListTasks(context.Background(), nil); len(rows) != 0 {
		t.Fatalf("校验失败不应落库: %v", rows)
	}

	// 合法 pages → 落库归一结果。
	params := baseParams("illustration", "single", "100", dir)
	params.Pages = []int64{2, 0, 2}
	taskID, err := manager.CreateTask(context.Background(), params)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	row := waitTaskTerminal(t, db, taskID)
	if row.Pages != "[0,2]" {
		t.Fatalf("pages 归一落库不符: %q", row.Pages)
	}

	// novel 的 pages 静默忽略。
	params = baseParams("novel", "single", "101", dir)
	params.Pages = []int64{-1}
	taskID, err = manager.CreateTask(context.Background(), params)
	if err != nil {
		t.Fatalf("novel 忽略 pages 时不应报错: %v", err)
	}
	row = waitTaskTerminal(t, db, taskID)
	if row.Pages != "[]" {
		t.Fatalf("novel pages 应为空数组: %q", row.Pages)
	}
}

// TestCreateTaskFailFastOnAPIConstructionError 保护 spawn 前置失败的终态。
func TestCreateTaskFailFastOnAPIConstructionError(t *testing.T) {
	db, dir := newTestDB(t)
	sink := newCaptureSink()
	manager := NewTaskManager(db, dir, WithAPIFactory(func(map[string]string) (*pixiv.API, error) {
		return nil, errors.New("boom")
	}))
	params := baseParams("novel", "single", "1", dir)
	params.Sink = sink
	taskID, err := manager.CreateTask(context.Background(), params)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	row := waitTaskTerminal(t, db, taskID)
	if row.Status != "failed" {
		t.Fatalf("应标记 failed，实际 %q", row.Status)
	}
	// 前缀由 pixiv.NewClient 生产路径提供；注入的 fake factory 返回原始错误。
	if row.Error == nil || *row.Error != "boom" {
		t.Fatalf("错误文案不符: %v", row.Error)
	}
	sink.waitDone(t, 5*time.Second)
	_, done := sink.snapshot()
	if len(done) != 1 || done[0].Status != "failed" || done[0].Done != 0 || done[0].Total != 0 {
		t.Fatalf("终态事件不符: %+v", done)
	}
}

// TestPauseResumeCancel 保护状态机写入与「任务不存在」语义。
func TestPauseResumeCancel(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	ctx := context.Background()

	if err := manager.Pause(ctx, "nope"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("暂停不存在任务应返回 ErrTaskNotFound: %v", err)
	}
	if err := manager.Resume(ctx, "nope"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("继续不存在任务应返回 ErrTaskNotFound: %v", err)
	}
	if err := manager.Cancel(ctx, "nope"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("取消不存在任务应返回 ErrTaskNotFound: %v", err)
	}

	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "1", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	controls := NewTaskControls()
	manager.register("t1", controls)

	if err := manager.Pause(ctx, "t1"); err != nil {
		t.Fatalf("暂停失败: %v", err)
	}
	if !controls.IsPaused() {
		t.Fatal("暂停闸门未置位")
	}
	if row, _ := db.GetTask(ctx, "t1"); row.Status != "paused" {
		t.Fatalf("暂停状态未落库: %q", row.Status)
	}
	if err := manager.Resume(ctx, "t1"); err != nil {
		t.Fatalf("继续失败: %v", err)
	}
	if controls.IsPaused() {
		t.Fatal("继续后闸门应解除")
	}
	if row, _ := db.GetTask(ctx, "t1"); row.Status != "running" {
		t.Fatalf("继续状态未落库: %q", row.Status)
	}
	if err := manager.Cancel(ctx, "t1"); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	if !controls.IsCancelled() || controls.IsPaused() {
		t.Fatal("取消应置位并解除暂停")
	}
	if row, _ := db.GetTask(ctx, "t1"); row.Status != "canceled" {
		t.Fatalf("取消状态未落库: %q", row.Status)
	}
}

// TestRetryFailedValidation 保护重试失败的三种前置错误。
func TestRetryFailedValidation(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	ctx := context.Background()
	settings := testSettings(dir)
	cookies := map[string]string{"PHPSESSID": "sess"}

	if _, err := manager.RetryFailed(ctx, "missing", cookies, settings, nil); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("原任务不存在应返回 ErrTaskNotFound: %v", err)
	}

	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "1", Category: "novel",
		Status: "done", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	if _, err := manager.RetryFailed(ctx, "t1", cookies, settings, nil); !errors.Is(err, ErrNoFailedItems) {
		t.Fatalf("无失败项应返回 ErrNoFailedItems: %v", err)
	}
	// 坏 JSON 同样视为空。
	if err := db.UpdateTaskFields(ctx, "t1", []store.TaskField{{Name: "failed_ids", Value: "not-json"}}); err != nil {
		t.Fatalf("更新任务失败: %v", err)
	}
	if _, err := manager.RetryFailed(ctx, "t1", cookies, settings, nil); !errors.Is(err, ErrNoFailedItems) {
		t.Fatalf("坏 JSON 应视为无失败项: %v", err)
	}
	// 有失败项但未登录 → ErrNotLoggedIn。
	if err := db.UpdateTaskFields(ctx, "t1", []store.TaskField{{Name: "failed_ids", Value: "[7]"}}); err != nil {
		t.Fatalf("更新任务失败: %v", err)
	}
	if _, err := manager.RetryFailed(ctx, "t1", nil, settings, nil); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("未登录应返回 ErrNotLoggedIn: %v", err)
	}
}

// TestDeleteTasksBoundaries 保护批量删除的边界与整批不删语义。
func TestDeleteTasksBoundaries(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	ctx := context.Background()
	now := store.NowISO()
	for id, status := range map[string]string{"t1": "running", "t2": "done", "t3": "canceled"} {
		if err := db.InsertTask(ctx, &store.TaskInsert{
			TaskID: id, SourceType: "single", SourceID: "1", Category: "novel",
			Status: status, Pages: "[]", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("插入任务失败: %v", err)
		}
	}

	if _, err := manager.DeleteTasks(ctx, nil); err == nil || err.Error() != "task_ids 不能为空" {
		t.Fatalf("空列表错误文案不符: %v", err)
	}
	if _, err := manager.DeleteTasks(ctx, []string{"t1", "missing"}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("有不存在应返回 ErrTaskNotFound: %v", err)
	}
	if rows, _ := manager.ListTasks(ctx, nil); len(rows) != 3 {
		t.Fatalf("有 missing 时整批不删，实际剩 %d", len(rows))
	}
	deleted, err := manager.DeleteTasks(ctx, []string{"t1", "t2"})
	if err != nil || deleted != 2 {
		t.Fatalf("删除应成功: deleted=%d err=%v", deleted, err)
	}
	rows, _ := manager.ListTasks(ctx, nil)
	if len(rows) != 1 || rows[0].TaskID != "t3" {
		t.Fatalf("删除结果不符: %+v", rows)
	}
	if deleted, err := manager.DeleteCompleted(ctx); err != nil || deleted != 0 {
		t.Fatalf("无可删完成任务时应为 0: deleted=%d err=%v", deleted, err)
	}
}

// TestListTasksFiltersCategory 保护任务列表分类过滤与倒序。
func TestListTasksFiltersCategory(t *testing.T) {
	db, dir := newTestDB(t)
	manager := NewTaskManager(db, dir)
	ctx := context.Background()
	now := store.NowISO()
	for _, row := range []store.TaskInsert{
		{TaskID: "n1", SourceType: "single", SourceID: "1", Category: "novel", Status: "done", Pages: "[]", CreatedAt: now, UpdatedAt: now},
		{TaskID: "i1", SourceType: "single", SourceID: "2", Category: "illustration", Status: "done", Pages: "[]", CreatedAt: now, UpdatedAt: now},
	} {
		row := row
		if err := db.InsertTask(ctx, &row); err != nil {
			t.Fatalf("插入任务失败: %v", err)
		}
	}
	illustration := "illustration"
	rows, err := manager.ListTasks(ctx, &illustration)
	if err != nil {
		t.Fatalf("列表查询失败: %v", err)
	}
	if len(rows) != 1 || rows[0].TaskID != "i1" {
		t.Fatalf("分类过滤不符: %+v", rows)
	}
	all, err := manager.ListTasks(ctx, nil)
	if err != nil || len(all) != 2 {
		t.Fatalf("不过滤应返回全部: %+v err=%v", all, err)
	}
}

// TestTaskControlsPauseAndCancelFlags 对应 Rust `task_controls_pause_and_cancel_flags`。
func TestTaskControlsPauseAndCancelFlags(t *testing.T) {
	controls := NewTaskControls()
	if controls.IsPaused() {
		t.Fatal("初始不应暂停")
	}
	controls.SetPaused(true)
	if !controls.IsPaused() {
		t.Fatal("应处于暂停")
	}
	if controls.IsCancelled() {
		t.Fatal("初始不应取消")
	}
	controls.Cancel()
	if !controls.IsCancelled() {
		t.Fatal("应已取消")
	}
	if controls.IsPaused() {
		t.Fatal("取消应解除暂停")
	}
}

// TestWaitIfPausedBlocksUntilResume 保护暂停闸门的阻塞 / 唤醒与挂起计时。
func TestWaitIfPausedBlocksUntilResume(t *testing.T) {
	controls := NewTaskControls()
	controls.SetPaused(true)
	released := make(chan time.Duration, 1)
	go func() { released <- controls.WaitIfPaused(context.Background()) }()

	select {
	case <-released:
		t.Fatal("暂停期间不应返回")
	case <-time.After(60 * time.Millisecond):
	}
	controls.SetPaused(false)
	select {
	case elapsed := <-released:
		if elapsed < 50*time.Millisecond {
			t.Fatalf("挂起时长应被统计: %s", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("恢复后应唤醒等待者")
	}
	// 未暂停时立即返回 0。
	if d := controls.WaitIfPaused(context.Background()); d != 0 {
		t.Fatalf("未暂停应返回 0，实际 %s", d)
	}
}

// TestWaitIfPausedRechecksAfterResumeAndRepause 复现「恢复 → 再暂停」窗口：
// 等待者醒来后若不复检，会在暂停已重新生效时放行，主循环多抓一项。
func TestWaitIfPausedRechecksAfterResumeAndRepause(t *testing.T) {
	controls := NewTaskControls()
	controls.SetPaused(true)

	observed := make(chan struct{}, 1)
	waitObserved = func() {
		select {
		case observed <- struct{}{}:
		default:
		}
	}
	defer func() { waitObserved = nil }()

	returned := make(chan time.Duration, 1)
	go func() { returned <- controls.WaitIfPaused(context.Background()) }()

	select {
	case <-observed:
	case <-time.After(time.Second):
		t.Fatal("等待者未进入暂停闸门")
	}

	// 关键序列：恢复（关闭旧 wake）后立即再次暂停（新 wake），等待者可能尚未被
	// 调度回用户态——醒来必须复检 paused。
	controls.SetPaused(false)
	controls.SetPaused(true)

	select {
	case d := <-returned:
		t.Fatalf("再次暂停已生效，等待者不应放行（返回 %s）", d)
	case <-time.After(150 * time.Millisecond):
	}

	controls.SetPaused(false)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("最终恢复后应唤醒等待者")
	}
}

// TestTimeoutExceededExcludesPause 对应 Rust `timeout_exceeded_excludes_pause`。
func TestTimeoutExceededExcludesPause(t *testing.T) {
	cases := []struct {
		elapsed, paused time.Duration
		maxWait         int64
		want            bool
	}{
		{120 * time.Second, 0, 180, false},
		{200 * time.Second, 60 * time.Second, 180, false},
		{200 * time.Second, 10 * time.Second, 180, true},
		{180 * time.Second, 0, 180, false},
		{181 * time.Second, 0, 180, true},
	}
	for _, tc := range cases {
		if got := timeoutExceeded(tc.elapsed, tc.paused, tc.maxWait); got != tc.want {
			t.Errorf("timeoutExceeded(%s,%s,%d) = %v, want %v", tc.elapsed, tc.paused, tc.maxWait, got, tc.want)
		}
	}
}

// TestTerminalStatus 对应 Rust `terminal_status`。
func TestTerminalStatus(t *testing.T) {
	if got := terminalStatus(true); got != "canceled" {
		t.Fatalf("取消应写 canceled: %q", got)
	}
	if got := terminalStatus(false); got != "done" {
		t.Fatalf("正常应写 done: %q", got)
	}
}

// TestMarkTaskFinishedWritesCanceledAndFailedIDs 保护终态落库字段。
func TestMarkTaskFinishedWritesCanceledAndFailedIDs(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()
	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "1", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	counters := &taskCounters{Total: 5, Done: 3, Skipped: 1, FailedIDs: []int64{9, 10}}
	markTaskFinished(ctx, db, "t1", "canceled", counters)
	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "canceled" || row.Total != 5 || row.Done != 3 || row.Skipped != 1 {
		t.Fatalf("终态字段不符: %+v", *row)
	}
	if row.FailedIDs != "[9,10]" {
		t.Fatalf("failed_ids 不符: %q", row.FailedIDs)
	}

	// 失败终态写 error 文案。
	markTaskFailed(ctx, db, "t1", "任务超过最大等待时间（180s）")
	row, err = db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "failed" || row.Error == nil || !strings.Contains(*row.Error, "最大等待时间") {
		t.Fatalf("失败终态不符: %+v", *row)
	}
}
