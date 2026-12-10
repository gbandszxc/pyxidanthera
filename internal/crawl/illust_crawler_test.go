package crawl

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if err := db.InsertTask(context.Background(), &store.TaskInsert{
		TaskID: "t1", SourceType: "single", SourceID: "500", Category: "illustration",
		Status: "running", Pages: "[0,2]", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("插入任务失败: %v", err)
	}
	sink := newCaptureSink()
	RunIllustCrawler(context.Background(), IllustCrawlArgs{
		DB: db, API: newFakeAPI(t, srv, nil), Source: IllustSource{Kind: IllustSingle, ID: 500},
		TaskID: "t1", OutputDir: outputDir, DataDir: dir,
		IllustFilenameTemplate: "{title}_{pid}_p{page}", Pages: []int{0, 2},
		MaxWaitSeconds: 180, Controls: NewTaskControls(), Sink: sink,
	})

	row, err := db.GetTask(context.Background(), "t1")
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if row.Status != "done" || row.Done != 2 || row.Total != 2 || row.Skipped != 0 {
		t.Fatalf("任务计数不符: %+v", *row)
	}

	picDir := filepath.Join(outputDir, "pic")
	if got := listDir(t, picDir); len(got) != 2 {
		t.Fatalf("应只落 2 页文件: %v", got)
	}
	for _, name := range []string{"作品_500_p0.jpg", "作品_500_p2.jpg"} {
		if !fileExists(filepath.Join(picDir, name)) {
			t.Fatalf("缺文件 %s: %v", name, listDir(t, picDir))
		}
	}
	if fileExists(filepath.Join(picDir, "作品_500_p1.jpg")) {
		t.Fatal("未选中的第 1 页不应下载")
	}
	for _, path := range hits.snapshot() {
		if path == "/img/500_p1.jpg" {
			t.Fatalf("不应请求未选中页: %v", hits.snapshot())
		}
	}

	illust, err := db.GetIllustration(context.Background(), 500)
	if err != nil {
		t.Fatalf("读取插画记录失败: %v", err)
	}
	if illust.SavedPages != "[0,2]" {
		t.Fatalf("saved_pages 不符: %q", illust.SavedPages)
	}
	if got := savedPairs(illust.SavedPaths, illust.SavedPages); len(got) != 2 ||
		got[0].Page != 0 || got[1].Page != 2 {
		t.Fatalf("saved_paths 与页码不符: %+v", got)
	}
	progress, done := sink.snapshot()
	if len(progress) != 3 {
		t.Fatalf("单作品源应按页推进（初始 + 2 页）: %+v", progress)
	}
	if len(done) != 1 || done[0].Done != 2 || done[0].Total != 2 {
		t.Fatalf("终态事件不符: %+v", done)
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
