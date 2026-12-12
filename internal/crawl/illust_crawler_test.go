package crawl

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// illustBody 构造 /ajax/illust/{id} body。
func illustBody(title string, pageCount, illustType int64, p0 string) map[string]any {
	return map[string]any{
		"title":      title,
		"userId":     42,
		"userName":   "作者",
		"pageCount":  pageCount,
		"illustType": illustType,
		"urls":       map[string]any{"original": p0},
	}
}

// imageHits 记录图片下载请求路径。
type imageHits struct {
	mu   sync.Mutex
	path []string
}

func (h *imageHits) add(path string) {
	h.mu.Lock()
	h.path = append(h.path, path)
	h.mu.Unlock()
}

func (h *imageHits) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.path...)
}

// TestIllustSingleDownloadsSelectedPages 保护按页选择、页 URL 推导与落库。
func TestIllustSingleDownloadsSelectedPages(t *testing.T) {
	// 未指定页码（nil）表示全部，另测 3 页的全部非空子集。逆序提交，结果仍按页码对齐。
	for mask := range 1 << 3 {
		t.Run(fmt.Sprintf("%03b", mask), func(t *testing.T) {
			t.Parallel()
			var selected []int
			for page := 2; page >= 0; page-- {
				if mask&(1<<page) != 0 {
					selected = append(selected, page)
				}
			}
			testIllustPages(t, selected)
		})
	}
}

func testIllustPages(t *testing.T, selected []int) {
	t.Helper()
	ctx := t.Context()
	want := slices.Clone(selected)
	if selected == nil {
		want = []int{0, 1, 2}
	}
	slices.Sort(want)
	hits := &imageHits{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ajax/illust/500":
			writeAjax(w, http.StatusOK, illustBody("作品", 3, 0, "https://i.pximg.net/img/500_p0.jpg"))
		case strings.HasPrefix(r.URL.Path, "/img/"):
			hits.add(r.URL.Path)
			_, _ = w.Write([]byte("image-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	now := store.NowISO()
	task := &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "500", Category: "illustration",
		Status: "running", Pages: encodeJSON(t, selected), CreatedAt: now, UpdatedAt: now,
	}
	if err := db.InsertTask(ctx, task); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	sink := newCaptureSink()
	args := IllustCrawlArgs{
		DB: db, API: newFakeAPI(t, srv, nil), Source: IllustSource{Kind: IllustSingle, ID: 500},
		TaskID: task.TaskID, OutputDir: outputDir, DataDir: dir,
		IllustFilenameTemplate: "{title}_{pid}_p{page}", Pages: selected,
		MaxWaitSeconds: 180, Controls: NewTaskControls(), Sink: sink,
	}
	RunIllustCrawler(ctx, args)

	total := int64(len(want))
	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "done" || row.Done != total || row.Total != total || row.Skipped != 0 {
		t.Fatalf("任务计数不符: %+v", *row)
	}
	illust, err := db.GetIllustration(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	picDir := filepath.Join(outputDir, "pic")
	paths := make([]string, len(want))
	requests := make([]string, len(want))
	for i, page := range want {
		paths[i] = filepath.Join(picDir, fmt.Sprintf("作品_500_p%d.jpg", page))
		requests[i] = fmt.Sprintf("/img/500_p%d.jpg", page)
		if !fileExists(paths[i]) {
			t.Fatalf("缺文件 %s", paths[i])
		}
	}
	got := hits.snapshot()
	slices.Sort(got)
	if !slices.Equal(got, requests) || len(listDir(t, picDir)) != len(want) {
		t.Fatalf("下载范围不符，期望 %v，实际 %v", requests, got)
	}
	if illust.SavedPages != encodeJSON(t, want) || illust.SavedPaths != encodeJSON(t, paths) {
		t.Fatalf("页码与路径未对齐: %s %s", illust.SavedPages, illust.SavedPaths)
	}
	progress, done := sink.snapshot()
	if len(progress) != len(want)+1 || len(done) != 1 || done[0].Done != total || done[0].Total != total {
		t.Fatalf("事件计数不符: %+v %+v", progress, done)
	}
	for i, event := range progress {
		if event.Done != int64(i) || event.Total != total || event.Skipped != 0 || event.FailedItem != nil {
			t.Fatalf("第 %d 个进度事件应为 %d/%d，实际 %+v", i, i, total, event)
		}
	}

	// 相同选择再次抓取，完成量全部转为跳过量，任务与事件的计量单位仍是页。
	task.TaskID = "repeat"
	if err := db.InsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	sink = newCaptureSink()
	args.TaskID, args.Controls, args.Sink = task.TaskID, NewTaskControls(), sink
	RunIllustCrawler(ctx, args)
	row, err = db.GetTask(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	_, done = sink.snapshot()
	if row.Status != "done" || row.Done != 0 || row.Total != total || row.Skipped != total ||
		len(done) != 1 || done[0].Done != 0 || done[0].Skipped != total || done[0].Total != total ||
		len(hits.snapshot()) != len(want) {
		t.Fatalf("重复抓取应跳过全部 %d 页，任务 %+v，事件 %+v，下载 %v", total, row, done, hits.snapshot())
	}
}

func TestIllustUserAndRetrySkipByWork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ajax/user/42/profile/all" {
			http.NotFound(w, r)
			return
		}
		writeAjax(w, http.StatusOK, map[string]any{"illusts": map[string]any{"500": nil, "501": nil}})
	}))
	defer srv.Close()
	ctx := t.Context()
	db, dir := newTestDB(t)
	ids := []int64{500, 501}
	for _, id := range ids {
		if err := db.InsertIllustration(ctx, &store.IllustrationInsert{
			ArtworkID: id, Title: "作品", AuthorID: 42, PageCount: 3, CapturedAt: store.NowISO(), Status: "ok",
			SavedPages: "[0,1,2]", SavedPaths: `["0.jpg","1.jpg","2.jpg"]`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, preset := range [][]int64{nil, ids} {
		taskID := fmt.Sprintf("preset-%d", len(preset))
		if err := db.InsertTask(ctx, &store.TaskInsert{
			TaskID: taskID, SourceType: "user", SourceID: "42", Category: "illustration",
			Status: "running", Pages: "[]", CreatedAt: store.NowISO(), UpdatedAt: store.NowISO(),
		}); err != nil {
			t.Fatal(err)
		}
		sink := newCaptureSink()
		runIllustItems(ctx, IllustCrawlArgs{
			DB: db, API: newFakeAPI(t, srv, nil), Source: IllustSource{Kind: IllustUser, ID: 42},
			TaskID: taskID, OutputDir: dir, DataDir: dir, MaxWaitSeconds: 180, Controls: NewTaskControls(), Sink: sink,
		}, preset)
		_, done := sink.snapshot()
		if len(done) != 1 || done[0].Skipped != 2 || done[0].Total != 2 || done[0].Done != 0 || done[0].Failed != 0 {
			t.Fatalf("整批操作按作品计数，重试列表 %v，终态 %+v", preset, done)
		}
	}
}

// TestIllustSelectedPagesMergeWithExisting 保护选中页差集与既有记录合并。
func TestIllustSelectedPagesMergeWithExisting(t *testing.T) {
	hits := &imageHits{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ajax/illust/501":
			writeAjax(w, http.StatusOK, illustBody("作品", 3, 0, "https://i.pximg.net/img/501_p0.jpg"))
		case strings.HasPrefix(r.URL.Path, "/img/"):
			hits.add(r.URL.Path)
			_, _ = w.Write([]byte("image-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	ctx := context.Background()
	now := store.NowISO()
	existingPath := filepath.Join(outputDir, "pic", "作品_501_p1.jpg")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	if err := os.WriteFile(existingPath, []byte("old"), 0o644); err != nil {
		t.Fatalf("写既有文件失败: %v", err)
	}
	if err := db.InsertIllustration(ctx, &store.IllustrationInsert{
		ArtworkID: 501, Title: "作品", AuthorID: 42, IllustType: 0, PageCount: 3,
		SavedPaths: encodeJSON(t, []string{existingPath}), SavedPages: "[1]",
		CapturedAt: now, Status: "ok",
	}); err != nil {
		t.Fatalf("插入既有记录失败: %v", err)
	}
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "501", Category: "illustration",
		Status: "running", Pages: "[0,1,2]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	sink := newCaptureSink()
	RunIllustCrawler(ctx, IllustCrawlArgs{
		DB: db, API: newFakeAPI(t, srv, nil), Source: IllustSource{Kind: IllustSingle, ID: 501},
		TaskID: "t1", OutputDir: outputDir, DataDir: dir,
		IllustFilenameTemplate: "{title}_{pid}_p{page}", Pages: []int{0, 1, 2},
		MaxWaitSeconds: 180, Controls: NewTaskControls(), Sink: sink,
	})

	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.Done != 2 || row.Total != 3 || row.Skipped != 1 {
		t.Fatalf("差集计数不符: %+v", *row)
	}
	for _, path := range hits.snapshot() {
		if path == "/img/501_p1.jpg" {
			t.Fatalf("已存在页不应重复下载: %v", hits.snapshot())
		}
	}
	illust, err := db.GetIllustration(ctx, 501)
	if err != nil {
		t.Fatalf("读取插画记录失败: %v", err)
	}
	if illust.SavedPages != "[0,1,2]" {
		t.Fatalf("合并后 saved_pages 不符: %q", illust.SavedPages)
	}
	if paths := savedPairs(illust.SavedPaths, illust.SavedPages); len(paths) != 3 {
		t.Fatalf("合并后路径数不符: %+v", paths)
	}
}

// TestIllustSavePageReusesExistingFileWithoutNetwork 对应 Rust
// `save_illust_page_reuses_existing_file_without_network`。
func TestIllustSavePageReusesExistingFileWithoutNetwork(t *testing.T) {
	db, dir := newTestDB(t)
	ctx := context.Background()
	now := store.NowISO()
	file := filepath.Join(dir, "page1.png")
	if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	if err := db.InsertIllustration(ctx, &store.IllustrationInsert{
		ArtworkID: 42, Title: "样例作品", SavedPaths: encodeJSON(t, []string{file}), SavedPages: "[1]",
		CapturedAt: now, Status: "ok",
	}); err != nil {
		t.Fatalf("插入插画记录失败: %v", err)
	}
	saved, err := SaveIllustPage(ctx, db, nil, 42, 1, dir, "")
	if err != nil {
		t.Fatalf("复用既有文件失败: %v", err)
	}
	if !saved.AlreadySaved || saved.Path != file || saved.Title != "样例作品" || saved.Page != 1 || saved.Ugoira {
		t.Fatalf("复用结果不符: %+v", saved)
	}
}

// TestIllustSavePageRangeValidation 保护页码范围与动图单页校验。
func TestIllustSavePageRangeValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/illust/502":
			writeAjax(w, http.StatusOK, illustBody("作品", 1, 0, "https://i.pximg.net/img/502_p0.jpg"))
		case "/ajax/illust/503":
			writeAjax(w, http.StatusOK, illustBody("动图", 1, 2, "https://i.pximg.net/img/503_p0.jpg"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	db, dir := newTestDB(t)
	api := newFakeAPI(t, srv, nil)

	if _, err := SaveIllustPage(context.Background(), db, api, 502, 3, dir, ""); err == nil ||
		err.Error() != "页码超出作品范围（共 1 页）" {
		t.Fatalf("越界页码错误文案不符: %v", err)
	}
	if _, err := SaveIllustPage(context.Background(), db, api, 503, 1, dir, ""); err == nil ||
		err.Error() != "动图只有第 1 页" {
		t.Fatalf("动图页码错误文案不符: %v", err)
	}
}

// TestIllustUgoiraEncodesGIF 覆盖动图帧 ZIP → GIF 的落盘路径与历史字段。
func TestIllustUgoiraEncodesGIF(t *testing.T) {
	pngBytes := tinyPNG(t)
	zipBytes := buildZip(t, map[string][]byte{"0.png": pngBytes, "1.png": pngBytes})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ajax/illust/600":
			writeAjax(w, http.StatusOK, illustBody("动图", 1, 2, "https://i.pximg.net/img/600_p0.jpg"))
		case r.URL.Path == "/ajax/illust/600/ugoira_meta":
			writeAjax(w, http.StatusOK, map[string]any{
				"originalSrc": "https://i.pximg.net/img/ugoira.zip",
				"frames": []any{
					map[string]any{"file": "0.png", "delay": 100},
					map[string]any{"file": "1.png", "delay": 200},
				},
			})
		case r.URL.Path == "/img/ugoira.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db, dir := newTestDB(t)
	outputDir := filepath.Join(dir, "out")
	ctx := context.Background()
	now := store.NowISO()
	if err := db.InsertTask(ctx, &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "600", Category: "illustration",
		Status: "running", Pages: "[]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	sink := newCaptureSink()
	RunIllustCrawler(ctx, IllustCrawlArgs{
		DB: db, API: newFakeAPI(t, srv, nil), Source: IllustSource{Kind: IllustSingle, ID: 600},
		TaskID: "t1", OutputDir: outputDir, DataDir: dir,
		IllustFilenameTemplate: "{title}_{pid}_p{page}",
		MaxWaitSeconds:         180, Controls: NewTaskControls(), Sink: sink,
	})

	row, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.Done != 1 || row.Total != 1 {
		t.Fatalf("ugoira 任务计数不符: %+v", *row)
	}
	gifPath := filepath.Join(outputDir, "pic", "动图_600_ugoira.gif")
	raw, err := os.ReadFile(gifPath)
	if err != nil {
		t.Fatalf("GIF 未生成: %v（目录 %v）", err, listDir(t, filepath.Join(outputDir, "pic")))
	}
	if len(raw) < 6 || string(raw[:3]) != "GIF" {
		t.Fatalf("文件不是 GIF: %q", raw[:min(6, len(raw))])
	}
	illust, err := db.GetIllustration(ctx, 600)
	if err != nil {
		t.Fatalf("读取插画记录失败: %v", err)
	}
	if illust.SavedPages != "[0]" || illust.IllustType != 2 {
		t.Fatalf("ugoira 记录不符: %+v", *illust)
	}
}

// tinyPNG 返回 2×2 纯色 PNG。
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for x := range 2 {
		for y := range 2 {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

// buildZip 构造测试用 ZIP 容器。
func buildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, data := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("创建 zip 条目失败: %v", err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatalf("写 zip 条目失败: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 zip 失败: %v", err)
	}
	return buf.Bytes()
}
