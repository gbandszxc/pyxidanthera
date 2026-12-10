package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// novelResponse 构造 /ajax/novel/{id} 的 body。
func novelResponse(id int64, title, content string) map[string]any {
	return map[string]any{
		"title":      title,
		"userId":     42,
		"userName":   "作者",
		"pageCount":  1,
		"updateDate": "2026-01-01T00:00:00+09:00",
		"content":    content,
	}
}

// TestSeriesBundleEndToEnd 是系列整包的端到端取证：假服务 + 临时目录跑
// 3 话到完成，校验输出文件名 / 目录结构与事件序列。
func TestSeriesBundleEndToEnd(t *testing.T) {
	episodes := []struct {
		id    int64
		order int64
		title string
		text  string
	}{
		{101, 1, "第一话", "正文一"},
		{102, 2, "第二话", "正文二"},
		{103, 3, "第三话", "正文三"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ajax/novel/series/7":
			writeAjax(w, http.StatusOK, map[string]any{
				"title": "测试系列", "userName": "作者", "userId": 42, "total": 3,
			})
		case r.URL.Path == "/ajax/novel/series_content/7":
			contents := make([]any, 0, len(episodes))
			for _, ep := range episodes {
				contents = append(contents, map[string]any{
					"id": ep.id, "series": map[string]any{"contentOrder": ep.order},
				})
			}
			writeAjax(w, http.StatusOK, map[string]any{"page": map[string]any{"seriesContents": contents}})
		case strings.HasPrefix(r.URL.Path, "/ajax/novel/"):
			var id int64
			for _, ep := range episodes {
				if strings.HasSuffix(r.URL.Path, "/"+itoa(ep.id)) {
					id = ep.id
				}
			}
			if id == 0 {
				http.NotFound(w, r)
				return
			}
			for _, ep := range episodes {
				if ep.id == id {
					writeAjax(w, http.StatusOK, novelResponse(ep.id, ep.title, ep.text))
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	manager := NewTaskManager(db, dir, WithAPIFactory(func(cookies map[string]string) (*pixiv.API, error) {
		return newFakeAPI(t, srv, cookies), nil
	}))
	sink := newCaptureSink()
	params := baseParams("novel", "series", "7", outputDir)
	params.Sink = sink
	taskID, err := manager.CreateTask(context.Background(), params)
	if err != nil {
		t.Fatalf("创建系列任务失败: %v", err)
	}
	sink.waitDone(t, 30*time.Second)
	row, err := db.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.Done != 3 || row.Total != 3 || row.Skipped != 0 {
		t.Fatalf("任务终态不符: %+v", *row)
	}
	if row.FailedIDs != "[]" {
		t.Fatalf("失败项应为空: %q", row.FailedIDs)
	}

	// 输出：整包单文件（txt / md），文件名来自默认系列模板 {order}_{title}，
	// 整包无单篇 id → {order} 删除后净化掉前导下划线。
	novelDir := filepath.Join(outputDir, "novel")
	txtPath := filepath.Join(novelDir, "测试系列.txt")
	mdPath := filepath.Join(novelDir, "测试系列.md")
	txtBytes, err := os.ReadFile(txtPath)
	if err != nil {
		t.Fatalf("整包 txt 未生成: %v", err)
	}
	txt := string(txtBytes)
	for _, ep := range episodes {
		wantHeading := "第" + itoa(ep.order) + "话 " + ep.title
		if !strings.Contains(txt, wantHeading) || !strings.Contains(txt, ep.text) {
			t.Fatalf("整包 txt 缺话 %d: %q", ep.order, txt)
		}
	}
	if strings.Count(txt, "==============================") != len(episodes)*2 {
		t.Fatalf("txt 分隔行数量不符: %q", txt)
	}
	mdBytes, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("整包 md 未生成: %v", err)
	}
	md := string(mdBytes)
	if !strings.HasPrefix(md, "# 测试系列") || !strings.Contains(md, "## 目录") {
		t.Fatalf("md 整包头不符: %q", md)
	}
	for _, ep := range episodes {
		if !strings.Contains(md, "## 第"+itoa(ep.order)+"话 "+ep.title) {
			t.Fatalf("md 缺话 %d: %q", ep.order, md)
		}
	}

	// 逐话落库（series_order 记录话序）。
	for _, ep := range episodes {
		novel, err := db.GetNovel(context.Background(), ep.id)
		if err != nil {
			t.Fatalf("读取话 %d 失败: %v", ep.id, err)
		}
		if novel.SeriesOrder == nil || *novel.SeriesOrder != ep.order {
			t.Fatalf("话 %d series_order 不符: %+v", ep.id, *novel)
		}
	}

	// 事件序列：初始 0/0/0 → 目录 total=3 → 3 条逐话进度 → 终态。
	progress, done := sink.snapshot()
	if len(progress) != 5 {
		t.Fatalf("进度事件数不符（应 1 初始 + 1 目录 + 3 逐话）: %+v", progress)
	}
	if progress[0].Total != 0 || progress[0].Done != 0 {
		t.Fatalf("初始进度应为 0/0/0: %+v", progress[0])
	}
	if progress[1].Total != 3 || progress[1].Done != 0 {
		t.Fatalf("目录进度应为 done=0 total=3: %+v", progress[1])
	}
	for i, ep := range episodes {
		got := progress[2+i]
		if got.Status != "running" || got.Done != int64(i+1) || got.Total != 3 {
			t.Fatalf("第 %d 条逐话进度不符: %+v", i, got)
		}
		if got.CurrentTitle == nil || *got.CurrentTitle != ep.title {
			t.Fatalf("第 %d 条逐话进度 current_title 不符: %+v", i, got)
		}
	}
	if len(done) != 1 || done[0].Status != "done" || done[0].Done != 3 || done[0].Total != 3 || done[0].Failed != 0 {
		t.Fatalf("终态事件不符: %+v", done)
	}
}

// TestNovelCanceledWritesCanceled 保护取消终态写 canceled（修正 Python bug）。
func TestNovelCanceledWritesCanceled(t *testing.T) {
	db, dir := newTestDB(t)
	ctx := context.Background()
	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "1", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	controls := NewTaskControls()
	controls.Cancel()
	sink := newCaptureSink()
	RunNovelCrawler(ctx, NovelCrawlArgs{
		DB: db, API: nil, Source: NovelSource{Kind: NovelSingle, ID: 1}, TaskID: "t1",
		Formats: []string{"txt"}, OutputDir: dir, DataDir: dir, MaxWaitSeconds: 180,
		Controls: controls, Sink: sink,
	})
	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "canceled" {
		t.Fatalf("取消终态不符: %q", row.Status)
	}
	_, done := sink.snapshot()
	if len(done) != 1 || done[0].Status != "canceled" {
		t.Fatalf("终态事件不符: %+v", done)
	}
}

// TestNovelTimeoutWritesFailed 保护超时终态与文案（暂停时长不计入的判定已单测）。
func TestNovelTimeoutWritesFailed(t *testing.T) {
	db, dir := newTestDB(t)
	ctx := context.Background()
	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "1", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	controls := NewTaskControls()
	sink := newCaptureSink()
	// max_wait = -1 让首项判定立即超时（Rust 阈值语义为 elapsed - paused > max）。
	RunNovelCrawler(ctx, NovelCrawlArgs{
		DB: db, API: nil, Source: NovelSource{Kind: NovelSingle, ID: 1}, TaskID: "t1",
		Formats: []string{"txt"}, OutputDir: dir, DataDir: dir, MaxWaitSeconds: -1,
		Controls: controls, Sink: sink,
	})
	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "failed" || row.Error == nil || *row.Error != "任务超过最大等待时间（-1s）" {
		t.Fatalf("超时终态不符: %+v", *row)
	}
	_, done := sink.snapshot()
	if len(done) != 1 || done[0].Status != "failed" {
		t.Fatalf("终态事件不符: %+v", done)
	}
}

// TestNovelSkipDoesNotEmitProgress 对应 Rust `skip` 行为：已下载仅 skipped+1，不发进度。
func TestNovelSkipDoesNotEmitProgress(t *testing.T) {
	db, dir := newTestDB(t)
	ctx := context.Background()
	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "5", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	if err := db.InsertNovel(ctx, &store.NovelInsert{
		NovelID: 5, Title: "已下载", CapturedAt: now, Status: "ok",
	}); err != nil {
		t.Fatalf("插入小说失败: %v", err)
	}
	controls := NewTaskControls()
	sink := newCaptureSink()
	RunNovelCrawler(ctx, NovelCrawlArgs{
		DB: db, API: nil, Source: NovelSource{Kind: NovelSingle, ID: 5}, TaskID: "t1",
		Formats: []string{"txt"}, OutputDir: dir, DataDir: dir, MaxWaitSeconds: 180,
		Controls: controls, Sink: sink,
	})
	progress, done := sink.snapshot()
	if len(progress) != 1 {
		t.Fatalf("已下载项不应再发进度: %+v", progress)
	}
	if len(done) != 1 || done[0].Skipped != 1 || done[0].Done != 0 || done[0].Total != 1 {
		t.Fatalf("跳过计数不符: %+v", done)
	}
	row, _ := db.GetTask(ctx, "t1")
	if row.Status != "done" || row.Skipped != 1 || row.Total != 1 || row.Done != 0 {
		t.Fatalf("跳过落库不符: %+v", *row)
	}
}

// TestNovelFailureThenRetryFailedItems 保护失败项收集与重试新任务语义。
func TestNovelFailureThenRetryFailedItems(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ajax/novel/101" {
			http.NotFound(w, r)
			return
		}
		if fail.Load() {
			writeAjaxError(w, "boom")
			return
		}
		writeAjax(w, http.StatusOK, novelResponse(101, "重试成功", "正文"))
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	manager := NewTaskManager(db, dir, WithAPIFactory(func(cookies map[string]string) (*pixiv.API, error) {
		return newFakeAPI(t, srv, cookies), nil
	}))
	ctx := context.Background()
	settings := testSettings(outputDir)

	firstSink := newCaptureSink()
	params := baseParams("novel", "single", "101", outputDir)
	params.Settings = settings
	params.Sink = firstSink
	taskID, err := manager.CreateTask(ctx, params)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	firstSink.waitDone(t, 30*time.Second)
	row, err := db.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.FailedIDs != "[101]" || row.Done != 0 || row.Total != 1 {
		t.Fatalf("失败项落库不符: %+v", *row)
	}
	_, done := firstSink.snapshot()
	if len(done) != 1 || done[0].Failed != 1 || done[0].Status != "done" {
		t.Fatalf("失败项终态事件不符: %+v", done)
	}
	progress, _ := firstSink.snapshot()
	last := progress[len(progress)-1]
	if last.FailedItem == nil || last.FailedItem.ID != 101 || last.FailedItem.Title != nil {
		t.Fatalf("failed_item 载荷不符（title 应为 null）: %+v", last.FailedItem)
	}

	fail.Store(false)
	retrySink := newCaptureSink()
	newTaskID, err := manager.RetryFailed(ctx, taskID, map[string]string{"PHPSESSID": "sess"}, settings, retrySink)
	if err != nil {
		t.Fatalf("重试失败项失败: %v", err)
	}
	retrySink.waitDone(t, 30*time.Second)
	retryRow, err := db.GetTask(ctx, newTaskID)
	if err != nil {
		t.Fatalf("读取重试任务失败: %v", err)
	}
	if retryRow.SourceType != "single" || retryRow.SourceID != "101" || retryRow.Category != "novel" {
		t.Fatalf("重试任务来源字段不符: %+v", *retryRow)
	}
	if retryRow.Status != "done" || retryRow.Done != 1 || retryRow.Total != 1 || retryRow.FailedIDs != "[]" {
		t.Fatalf("重试任务终态不符: %+v", *retryRow)
	}
	// 单篇输出文件名：默认模板 {title}_{nid}。
	if !fileExists(filepath.Join(outputDir, "novel", "重试成功_101.txt")) {
		t.Fatalf("重试输出文件未生成: %v", listDir(t, filepath.Join(outputDir, "novel")))
	}
}

// TestNovelPauseBlocksThenResumeCompletes 保护暂停闸门在抓取循环中的语义。
func TestNovelPauseBlocksThenResumeCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ajax/novel/102" {
			http.NotFound(w, r)
			return
		}
		writeAjax(w, http.StatusOK, novelResponse(102, "暂停测试", "正文"))
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	now := store.NowISO()
	if err := db.InsertTask(context.Background(), &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "102", Category: "novel",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	controls := NewTaskControls()
	controls.SetPaused(true)
	sink := newCaptureSink()
	errCh := make(chan struct{})
	go func() {
		RunNovelCrawler(context.Background(), NovelCrawlArgs{
			DB: db, API: newFakeAPI(t, srv, nil), Source: NovelSource{Kind: NovelSingle, ID: 102},
			TaskID: "t1", Formats: []string{"txt"}, OutputDir: outputDir, DataDir: dir,
			MaxWaitSeconds: 180, Controls: controls, Sink: sink,
		})
		close(errCh)
	}()

	sink.waitProgress(t, 10*time.Second)
	select {
	case <-sink.doneCh:
		t.Fatal("暂停期间不应完成")
	case <-time.After(150 * time.Millisecond):
	}
	select {
	case <-errCh:
		t.Fatal("暂停期间抓取不应结束")
	default:
	}
	controls.SetPaused(false)
	sink.waitDone(t, 30*time.Second)
	row, err := db.GetTask(context.Background(), "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.Done != 1 {
		t.Fatalf("恢复后应完成: %+v", *row)
	}
}

// itoa 是 strconv.FormatInt 的测试别名，保持断言可读。
func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{"<" + err.Error() + ">"}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
