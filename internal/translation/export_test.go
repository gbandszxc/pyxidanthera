// 导出与读取的回归测试：文件名决策、EPUB 结构、系列整包拼接与目录抓取、缓存
// 失效判定。全部使用 `t.TempDir()` 与临时 Job 目录，不触网、不读写用户数据。

package translation

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/browse"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// exportFixtureSource 与 Rust 导出夹具同形：章节、ruby、分页，译文标题改写。
const exportFixtureSource = "[chapter:序]\n[rb:導入>どうにゅう]しました\n[newpage]\n尾巴"

// seedCompletedJob 写一个 `manifest = Completed` 且 `result = Complete` 的 Job
// （导出前置条件），返回 Job 身份。
func seedCompletedJob(
	t *testing.T,
	appPaths paths.Paths,
	novelID int64,
	jobID string,
	targetLanguage string,
) agent.JobScope {
	t.Helper()
	scope := agent.JobScope{NovelID: novelID, JobID: jobID, Generation: 0}
	store := testFixedStore(t, appPaths, scope)
	if err := store.UpdateManifest(func(manifest *agent.Manifest) {
		manifest.State = agent.JobStateCompleted
		manifest.TargetLanguage = targetLanguage
	}); err != nil {
		t.Fatalf("推进 manifest 到完成态失败：%v", err)
	}
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	source, err := translate.ParseSource(exportFixtureSource, targetLanguage)
	if err != nil {
		t.Fatalf("解析原文失败：%v", err)
	}
	if err := artifacts.WriteSource(&source); err != nil {
		t.Fatalf("写入原文失败：%v", err)
	}
	result := contract.TranslationResult{
		NovelID:        novelID,
		JobID:          jobID,
		TargetLanguage: targetLanguage,
		Pages: map[uint32][]contract.TranslatedLine{
			1: {
				{Line: 0, Text: "[chapter:序章]"},
				{Line: 1, Text: "导入(どうにゅう)しました"},
			},
			2: {{Line: 0, Text: "尾巴译文"}},
		},
		Status: contract.PublishStatusComplete,
	}
	if err := artifacts.WriteResult(&result); err != nil {
		t.Fatalf("写入结果失败：%v", err)
	}
	return scope
}

// exportSettings 把输出目录锚定到临时目录（避免写到用户 Downloads）。
func exportSettings(t *testing.T, appPaths paths.Paths) *config.Settings {
	t.Helper()
	settings := testSettings()
	settings.OutputDir = filepath.Join(appPaths.DataDir, "out")
	return settings
}

// readZipEntry 读取 EPUB 的文本条目。
func readZipEntry(t *testing.T, bookPath, name string) string {
	t.Helper()
	raw, err := os.ReadFile(bookPath)
	if err != nil {
		t.Fatalf("读取 EPUB 失败：%v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("解析 EPUB zip 失败：%v", err)
	}
	for _, entry := range archive.File {
		if entry.Name != name {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			t.Fatalf("打开条目 %s 失败：%v", name, err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatalf("读取条目 %s 失败：%v", name, err)
		}
		return string(data)
	}
	t.Fatalf("EPUB 缺少条目 %s", name)
	return ""
}

// zipEntryNames 返回 EPUB 条目名（顺序即写入顺序）。
func zipEntryNames(t *testing.T, bookPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(bookPath)
	if err != nil {
		t.Fatalf("读取 EPUB 失败：%v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("解析 EPUB zip 失败：%v", err)
	}
	names := make([]string, 0, len(archive.File))
	for _, entry := range archive.File {
		names = append(names, entry.Name)
	}
	return names
}

// TestExportTranslationWritesTxtAndMdWithLanguageSuffix 迁移自 Rust
// `export_translation_writes_txt_and_md_with_language_suffix`。
func TestExportTranslationWritesTxtAndMdWithLanguageSuffix(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	seedCompletedJob(t, appPaths, 42, "20260101000000-export", "zh-CN")

	// 无本地命名信息：空标题兜底 + `_CN` 后缀（目标语言 zh-CN）。
	written, err := exportTranslationBlocking(appPaths, settings, 42, []string{"txt", "md"}, nil)
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	novelDir := filepath.Join(settings.OutputDir, "novel")
	if written[0] != filepath.Join(novelDir, "_42_CN.txt") {
		t.Fatalf("txt 文件名不符：%s", written[0])
	}
	if written[1] != filepath.Join(novelDir, "_42_CN.md") {
		t.Fatalf("md 文件名不符：%s", written[1])
	}
	txtRaw, err := os.ReadFile(written[0])
	if err != nil {
		t.Fatalf("读取 txt 失败：%v", err)
	}
	txt := string(txtRaw)
	for _, want := range []string{"\n序章\n", "导入(どうにゅう)しました"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("txt 缺少 %q：%s", want, txt)
		}
	}
	if strings.Contains(txt, "## ") {
		t.Fatalf("纯文本不应含 Markdown 标题：%s", txt)
	}
	mdRaw, err := os.ReadFile(written[1])
	if err != nil {
		t.Fatalf("读取 md 失败：%v", err)
	}
	md := string(mdRaw)
	if !strings.Contains(md, "## 序章") || !strings.Contains(md, "\n---\n") {
		t.Fatalf("markdown 结构不符：%s", md)
	}

	// novels 表完整行 → 模板命名（默认 {title}_{nid}）+ 后缀。
	naming := &TranslationExportNaming{
		Meta:      exportNamingMeta(42, "标题"),
		Templated: true,
	}
	written, err = exportTranslationBlocking(appPaths, settings, 42, []string{"txt"}, naming)
	if err != nil {
		t.Fatalf("模板导出失败：%v", err)
	}
	if written[0] != filepath.Join(novelDir, "标题_42_CN.txt") {
		t.Fatalf("模板文件名不符：%s", written[0])
	}
}

// TestExportTranslationRequiresCompletedResult 迁移自 Rust
// `export_translation_requires_completed_result`。
func TestExportTranslationRequiresCompletedResult(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)

	if _, err := exportTranslationBlocking(appPaths, settings, 7, []string{"txt"}, nil); err == nil ||
		!strings.Contains(err.Error(), "暂无已完成的译文") {
		t.Fatalf("无 Job 时应拒绝导出：%v", err)
	}

	scope := seedCompletedJob(t, appPaths, 7, "20260101000000-gate", "zh-CN")
	store, err := agent.OpenJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("打开 Job 失败：%v", err)
	}
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	result, found, err := artifacts.ReadResult()
	if err != nil || !found {
		t.Fatalf("读取结果失败：%v / %v", err, found)
	}
	result.Status = contract.PublishStatusPartial
	if err := artifacts.WriteResult(&result); err != nil {
		t.Fatalf("改写结果失败：%v", err)
	}
	if _, err := exportTranslationBlocking(appPaths, settings, 7, []string{"txt"}, nil); err == nil ||
		!strings.Contains(err.Error(), "暂无已完成的译文") {
		t.Fatalf("partial 结果不得导出：%v", err)
	}
}

// TestExportTranslationWritesEpubWithMarkersAndPlaceholderCover 迁移自 Rust
// `export_translation_writes_epub_with_markers_and_placeholder_cover`。
func TestExportTranslationWritesEpubWithMarkersAndPlaceholderCover(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	scope := seedCompletedJob(t, appPaths, 42, "20260101000000-epub", "zh-CN")

	written, err := exportTranslationBlocking(appPaths, settings, 42, []string{"epub"}, nil)
	if err != nil {
		t.Fatalf("EPUB 导出失败：%v", err)
	}
	wantPath := filepath.Join(settings.OutputDir, "novel", "_42_CN.epub")
	if written[0] != wantPath {
		t.Fatalf("EPUB 文件名不符：%s", written[0])
	}

	// EPUB 结构：mimetype 首条目且 Stored。
	raw, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("读取 EPUB 失败：%v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("解析 EPUB 失败：%v", err)
	}
	if archive.File[0].Name != "mimetype" {
		t.Fatalf("首条目应为 mimetype：%s", archive.File[0].Name)
	}
	if archive.File[0].Method != zip.Store {
		t.Fatalf("mimetype 必须 Stored：方法 %d", archive.File[0].Method)
	}
	// 章节正文走标记保留投影：译文标题 h2、译文原样、页间分页块、译文全文。
	chapter := readZipEntry(t, wantPath, "OEBPS/chapter_0001.xhtml")
	for _, want := range []string{
		"<h2>序章</h2>",
		"<p>导入(どうにゅう)しました</p>",
		`<div class="page-break"></div>`,
		"尾巴译文",
	} {
		if !strings.Contains(chapter, want) {
			t.Fatalf("章节缺少 %q：%s", want, chapter)
		}
	}
	// 译文导出无网络：无内嵌图片条目，封面为占位 PNG。
	for _, name := range zipEntryNames(t, wantPath) {
		if name == "OEBPS/images/9001.png" {
			t.Fatal("译文导出不得内嵌原图")
		}
	}
	cover := readZipEntry(t, wantPath, "OEBPS/images/cover.png")
	if !strings.HasPrefix(cover, "\x89PNG\r\n\x1a\n") {
		t.Fatalf("占位封面必须是 PNG：%x", cover[:8])
	}

	// 缺失译文的行回退原文（保留 ruby 标记、章节标题同样回退）。
	store, err := agent.OpenJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("打开 Job 失败：%v", err)
	}
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	result, found, err := artifacts.ReadResult()
	if err != nil || !found {
		t.Fatalf("读取结果失败：%v / %v", err, found)
	}
	result.Pages[1] = nil
	if err := artifacts.WriteResult(&result); err != nil {
		t.Fatalf("改写结果失败：%v", err)
	}
	written, err = exportTranslationBlocking(appPaths, settings, 42, []string{"epub"}, nil)
	if err != nil {
		t.Fatalf("回退导出失败：%v", err)
	}
	chapter = readZipEntry(t, written[0], "OEBPS/chapter_0001.xhtml")
	if !strings.Contains(chapter, "<h2>序</h2>") {
		t.Fatalf("章节标题应回退原文：%s", chapter)
	}
	if !strings.Contains(chapter, "<ruby>導入<rt>どうにゅう</rt></ruby>しました") {
		t.Fatalf("正文应回退原文并保留 ruby：%s", chapter)
	}
}

// TestSeriesExportBlocksWhenVolumeMissing 迁移自 Rust
// `series_export_blocks_when_volume_missing`。
func TestSeriesExportBlocksWhenVolumeMissing(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	seedCompletedJob(t, appPaths, 101, "20260101000000-s1", "zh-CN")

	catalog := &SeriesExportCatalog{
		SeriesID: 500,
		Title:    "系列标题",
		Author:   "作者",
		AuthorID: 7,
		Total:    2,
		Chapters: []SeriesChapterInput{
			{NovelID: 101, Order: 1, Title: "第一话"},
			{NovelID: 102, Order: 2, Title: "第二话"},
		},
	}
	written, failure := exportSeriesBlocking(appPaths, settings, catalog, []string{"txt"})
	if failure == nil || failure.kind != seriesExportFailureIncomplete {
		t.Fatalf("缺话应为 incomplete：%v / %v", written, failure)
	}
	if !strings.Contains(failure.message, "系列译文不完整") ||
		!strings.Contains(failure.message, "第二话") {
		t.Fatalf("缺话定位不符：%s", failure.message)
	}
	if _, err := os.Stat(filepath.Join(settings.OutputDir, "novel")); err == nil {
		t.Fatal("校验失败不得写出任何文件")
	}
}

// TestSeriesExportBlocksOnLanguageMismatch 迁移自 Rust
// `series_export_blocks_on_language_mismatch`。
func TestSeriesExportBlocksOnLanguageMismatch(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	seedCompletedJob(t, appPaths, 101, "20260101000000-s1", "zh-CN")
	seedCompletedJob(t, appPaths, 102, "20260101000000-s2", "en")

	catalog := &SeriesExportCatalog{
		SeriesID: 500,
		Title:    "系列标题",
		Author:   "作者",
		AuthorID: 7,
		Total:    2,
		Chapters: []SeriesChapterInput{
			{NovelID: 101, Order: 1, Title: "第一话"},
			{NovelID: 102, Order: 2, Title: "第二话"},
		},
	}
	_, failure := exportSeriesBlocking(appPaths, settings, catalog, []string{"txt"})
	if failure == nil || failure.kind != seriesExportFailureIncomplete {
		t.Fatalf("语言不一致应为 incomplete：%v", failure)
	}
	if !strings.Contains(failure.message, "第二话") || !strings.Contains(failure.message, "语言") {
		t.Fatalf("语言冲突定位不符：%s", failure.message)
	}
}

// TestSeriesExportWritesAllFormatsWhenComplete 迁移自 Rust
// `series_export_writes_all_formats_when_complete`。
func TestSeriesExportWritesAllFormatsWhenComplete(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	seedCompletedJob(t, appPaths, 101, "20260101000000-s1", "zh-CN")
	seedCompletedJob(t, appPaths, 102, "20260101000000-s2", "zh-CN")

	catalog := &SeriesExportCatalog{
		SeriesID: 500,
		Title:    "系列标题",
		Author:   "作者",
		AuthorID: 7,
		Total:    2,
		Chapters: []SeriesChapterInput{
			{NovelID: 101, Order: 1, Title: "第一话"},
			{NovelID: 102, Order: 2, Title: "第二话"},
		},
	}
	written, failure := exportSeriesBlocking(appPaths, settings, catalog, []string{"txt", "md", "epub"})
	if failure != nil {
		t.Fatalf("整包导出失败：%v", failure)
	}
	if len(written) != 3 {
		t.Fatalf("应写出 3 个文件：%v", written)
	}
	novelDir := filepath.Join(settings.OutputDir, "novel")
	// 系列词干 = 系列模板 `{order}_{title}` 渲染：{order} 无值吸收、悬挂 `_`
	// 由整体净化剥离 → `系列标题`；后缀取基准语言 zh-CN。
	for index, ext := range []string{"txt", "md", "epub"} {
		want := filepath.Join(novelDir, "系列标题_CN."+ext)
		if written[index] != want {
			t.Fatalf("%s 文件名不符：%s", ext, written[index])
		}
	}

	// txt：每话标题分隔行 + 话内纯文本渲染。
	txtRaw, err := os.ReadFile(written[0])
	if err != nil {
		t.Fatalf("读取 txt 失败：%v", err)
	}
	txt := string(txtRaw)
	for _, want := range []string{"第1话 第一话\n\n", "第2话 第二话\n\n", "序章", "尾巴译文"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("txt 缺少 %q：%s", want, txt)
		}
	}

	// md：`# 系列标题` + 目录 + 每话 `## 第N话 标题`。
	mdRaw, err := os.ReadFile(written[1])
	if err != nil {
		t.Fatalf("读取 md 失败：%v", err)
	}
	md := string(mdRaw)
	if !strings.HasPrefix(md, "# 系列标题\n") {
		t.Fatalf("md 首行应为系列标题：%s", md)
	}
	if !strings.Contains(md, "- 第1话 第一话\n- 第2话 第二话\n") {
		t.Fatalf("md 目录不符：%s", md)
	}
	for _, want := range []string{"\n## 第1话 第一话\n", "\n## 第2话 第二话\n"} {
		if !strings.Contains(md, want) {
			t.Fatalf("md 缺少话标题 %q：%s", want, md)
		}
	}

	// epub：每话一个章节（nav 即目录）+ 占位封面。
	names := zipEntryNames(t, written[2])
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	for _, want := range []string{"OEBPS/chapter_0001.xhtml", "OEBPS/chapter_0002.xhtml", "OEBPS/images/cover.png"} {
		if !present[want] {
			t.Fatalf("EPUB 缺少条目 %s：%v", want, names)
		}
	}
	nav := readZipEntry(t, written[2], "OEBPS/nav.xhtml")
	if !strings.Contains(nav, "第1话 第一话") || !strings.Contains(nav, "第2话 第二话") {
		t.Fatalf("nav 目录不符：%s", nav)
	}
	chapter2 := readZipEntry(t, written[2], "OEBPS/chapter_0002.xhtml")
	if !strings.Contains(chapter2, "<h2>序章</h2>") {
		t.Fatalf("第二章正文不符：%s", chapter2)
	}
}

// fakeSeriesServer 构造返回系列目录两批（游标翻页）的假 pixiv 服务。
func fakeSeriesServer(t *testing.T, batches [][]map[string]any, total int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("content-type", "application/json")
		switch {
		case strings.HasPrefix(request.URL.Path, "/ajax/novel/series/"):
			body := map[string]any{
				"error": false,
				"body": map[string]any{
					"id": 500, "title": "系列标题", "userId": 7, "userName": "作者",
					"total": total,
				},
			}
			raw, _ := json.Marshal(body)
			_, _ = writer.Write(raw)
		case strings.HasPrefix(request.URL.Path, "/ajax/novel/series_content/"):
			lastOrder := request.URL.Query().Get("last_order")
			index := 0
			if lastOrder != "0" && lastOrder != "" {
				// 第二批：以首批末条 contentOrder 为游标。
				index = 1
			}
			if index >= len(batches) {
				index = len(batches) - 1
			}
			contents := batches[index]
			page := map[string]any{"seriesContents": contents}
			body := map[string]any{"error": false, "body": map[string]any{"page": page}}
			raw, _ := json.Marshal(body)
			_, _ = writer.Write(raw)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
}

// TestFetchSeriesCatalogFollowsCursorAndSortsByOrder：目录按 contentOrder 升序、
// 游标翻页到底、容忍跳号（Rust `fetch_series_catalog` 的语义）。
func TestFetchSeriesCatalogFollowsCursorAndSortsByOrder(t *testing.T) {
	first := make([]map[string]any, 0, 30)
	for order := 1; order <= 30; order++ {
		first = append(first, map[string]any{
			"id": 1000 + order, "title": "第一话", "series": map[string]any{"contentOrder": order},
		})
	}
	second := []map[string]any{
		{"id": 2001, "title": "第三十一话", "series": map[string]any{"contentOrder": 31}},
		{"id": 2002, "title": "第三十三话", "series": map[string]any{"contentOrder": 33}},
	}
	server := fakeSeriesServer(t, [][]map[string]any{first, second}, 32)
	defer server.Close()

	client, err := pixiv.NewClient(nil, pixiv.WithBaseURL(server.URL), pixiv.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("构造客户端失败：%v", err)
	}
	api := browse.New(client, nil)
	catalog, err := fetchSeriesCatalog(context.Background(), api, 500)
	if err != nil {
		t.Fatalf("抓取目录失败：%v", err)
	}
	if catalog.Title != "系列标题" || catalog.Author != "作者" || catalog.AuthorID != 7 || catalog.Total != 32 {
		t.Fatalf("目录元数据不符：%+v", catalog)
	}
	if len(catalog.Chapters) != 32 {
		t.Fatalf("应聚合 32 话：%d", len(catalog.Chapters))
	}
	for index, chapter := range catalog.Chapters {
		want := int64(index + 1)
		if index >= 31 {
			// 跳号：第 32 条是 contentOrder 33。
			want = 33
		}
		if chapter.Order != want {
			t.Fatalf("第 %d 话排序不符：%d，期望 %d", index, chapter.Order, want)
		}
	}
}

// TestFetchSeriesCatalogRejectsEmptyCatalog：空目录视为错误（Rust 同文案）。
func TestFetchSeriesCatalogRejectsEmptyCatalog(t *testing.T) {
	server := fakeSeriesServer(t, [][]map[string]any{{}}, 0)
	defer server.Close()
	client, err := pixiv.NewClient(nil, pixiv.WithBaseURL(server.URL), pixiv.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("构造客户端失败：%v", err)
	}
	api := browse.New(client, nil)
	_, err = fetchSeriesCatalog(context.Background(), api, 500)
	if err == nil || !strings.Contains(err.Error(), "系列目录为空，无法导出") {
		t.Fatalf("空目录应报错：%v", err)
	}
}

// TestIsCacheInvalidMatchesGenerationAndMissingJob 迁移自 Rust
// `is_cache_invalid_matches_generation_and_missing_job`。
func TestIsCacheInvalidMatchesGenerationAndMissingJob(t *testing.T) {
	cases := []struct {
		message string
		want    bool
	}{
		{"缓存世代不一致：期望 1，当前 2", true},
		{"Job 已被标记删除，拒绝写入", true},
		{"Job 目录不存在或不可用", true},
		{"翻译缓存已清理，任务不可恢复", true},
		{"模型返回 429", false},
	}
	for _, test := range cases {
		if got := IsCacheInvalid(test.message); got != test.want {
			t.Fatalf("IsCacheInvalid(%q) = %v，期望 %v", test.message, got, test.want)
		}
	}
}

// TestReadExportableJobSkipsCorruptAndNonCompleteJobs：导出前置校验只认
// manifest Completed + result Complete + 原文在盘（Rust `read_exportable_job`）。
func TestReadExportableJobSkipsCorruptAndNonCompleteJobs(t *testing.T) {
	appPaths := testPaths(t)
	if _, _, ok := readExportableJob(appPaths, 55); ok {
		t.Fatal("无 Job 时不应可导出")
	}

	// 非完成态 Job：只有结果，没有已完成 manifest。
	scope := agent.JobScope{NovelID: 55, JobID: "20260101000000-running", Generation: 0}
	store := testFixedStore(t, appPaths, scope)
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	source, err := translate.ParseSource(exportFixtureSource, "zh-CN")
	if err != nil {
		t.Fatalf("解析原文失败：%v", err)
	}
	if err := artifacts.WriteSource(&source); err != nil {
		t.Fatalf("写入原文失败：%v", err)
	}
	if err := artifacts.WriteResult(&contract.TranslationResult{
		NovelID: 55, JobID: scope.JobID, TargetLanguage: "zh-CN",
		Pages:  map[uint32][]contract.TranslatedLine{1: {{Line: 0, Text: "你好"}}},
		Status: contract.PublishStatusComplete,
	}); err != nil {
		t.Fatalf("写入结果失败：%v", err)
	}
	if _, _, ok := readExportableJob(appPaths, 55); ok {
		t.Fatal("非完成态 Job 不得导出")
	}

	seedCompletedJob(t, appPaths, 55, "20260101000000-done", "zh-CN")
	result, foundSource, ok := readExportableJob(appPaths, 55)
	if !ok {
		t.Fatal("完成态 Job 应可导出")
	}
	if result.Status != contract.PublishStatusComplete || len(foundSource.Pages) == 0 {
		t.Fatalf("导出产物不符：%+v / %+v", result, foundSource)
	}
}

// TestSeriesExportIncompleteOutcomeMapsToOkChannel：ExportSeries 在不完整时走
// 成功通道返回结构化结果（命令层据此包 `translation_incomplete`）。
func TestSeriesExportIncompleteOutcomeMapsToOkChannel(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	seedCompletedJob(t, appPaths, 101, "20260101000000-s1", "zh-CN")
	first := make([]map[string]any, 0, 30)
	for order := 1; order <= 30; order++ {
		first = append(first, map[string]any{
			"id": int64(100 + order), "title": "第一话", "series": map[string]any{"contentOrder": order},
		})
	}
	server := fakeSeriesServer(t, [][]map[string]any{first}, 30)
	defer server.Close()
	client, err := pixiv.NewClient(nil, pixiv.WithBaseURL(server.URL), pixiv.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("构造客户端失败：%v", err)
	}
	service := testService(t, appPaths, settings, agent.NewCacheGeneration(0))
	outcome, err := service.ExportSeries(context.Background(), browse.New(client, nil), 500, []string{"txt"})
	if err != nil {
		t.Fatalf("不完整应走成功通道：%v", err)
	}
	if outcome.Kind != SeriesExportIncomplete {
		t.Fatalf("结果类型不符：%+v", outcome)
	}
	if !strings.Contains(outcome.Message, "系列译文不完整") {
		t.Fatalf("载荷文案不符：%s", outcome.Message)
	}
}

// TestExportSeriesRejectsUnknownFormats：格式白名单与单篇同一口径。
func TestExportSeriesRejectsUnknownFormats(t *testing.T) {
	appPaths := testPaths(t)
	service := testService(t, appPaths, exportSettings(t, appPaths), agent.NewCacheGeneration(0))
	_, err := service.ExportSeries(context.Background(), nil, 500, []string{"PDF", "xlsx"})
	if err == nil || !strings.Contains(err.Error(), "未选择有效的导出格式") {
		t.Fatalf("非法格式应拒绝：%v", err)
	}
}

// TestSeriesExportStemFallsBackToSanitizedTitle：模板渲染为空回落
// `sanitize(系列标题)_{sid}`（Rust `series_export_stem`）。
func TestSeriesExportStemFallsBackToSanitizedTitle(t *testing.T) {
	settings := testSettings()
	catalog := &SeriesExportCatalog{SeriesID: 500, Title: "系列:标题", Author: "作者", AuthorID: 7, Total: 2}
	stem := seriesExportStem(settings, catalog)
	if stem != "系列_标题" {
		t.Fatalf("默认系列模板词干不符：%q", stem)
	}

	settings.NovelSeriesFilenameTemplate = ""
	if stem := seriesExportStem(settings, catalog); stem != "系列_标题_500" {
		t.Fatalf("模板为空应回落标题_系列 id：%q", stem)
	}
}

// TestExportFilenameSelectsSeriesTemplateForOrderedNovels：SeriesOrder 非空走
// 系列模板、散篇走单篇模板（Rust `export_filename`）。
func TestExportFilenameSelectsSeriesTemplateForOrderedNovels(t *testing.T) {
	settings := testSettings()
	order := int64(5)
	naming := &TranslationExportNaming{
		Meta:      exportNamingOrderedMeta(7, "标题", &order),
		Templated: true,
	}
	got := exportFilename(7, settings, naming, "txt", "CN")
	if got != "05_标题_CN.txt" {
		t.Fatalf("系列命名不符：%q", got)
	}
	naming = &TranslationExportNaming{Meta: exportNamingMeta(7, "标题"), Templated: true}
	if got := exportFilename(7, settings, naming, "md", "CN"); got != "标题_7_CN.md" {
		t.Fatalf("单篇命名不符：%q", got)
	}
	// 无本地信息：空标题兜底（净化后只剩 id）。
	if got := exportFilename(9, settings, nil, "epub", "TW"); got != "_9_TW.epub" {
		t.Fatalf("无命名信息兜底不符：%q", got)
	}
}

// TestReadJobArtifactsAndRenderJobMarkdown：读取 Job 产物并渲染合并稿（服务层与
// 集成测试共用的诊断入口）。
func TestReadJobArtifactsAndRenderJobMarkdown(t *testing.T) {
	appPaths := testPaths(t)
	scope := seedCompletedJob(t, appPaths, 42, "20260101000000-read", "zh-CN")
	store, err := agent.OpenJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("打开 Job 失败：%v", err)
	}
	manifest, err := store.ReadManifest()
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	artifacts := translate.NewJobArtifacts(NewStoreIo(store))
	source, foundSource, err := artifacts.ReadSource()
	if err != nil || !foundSource {
		t.Fatalf("读取原文失败：%v / %v", err, foundSource)
	}
	// 用原文第 1 页正文行（第 0 行是章节标记）的真实片段 ID 建块。
	segment := source.Pages[0].Lines[1].Segments[0]
	chunk := translate.Chunk{
		ID: "c0001", Order: 1,
		Segments: []translate.SourceSegment{{ID: segment.ID, Text: segment.Text, Kind: segment.Kind}},
	}
	if err := artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块失败：%v", err)
	}
	draft := translate.Draft{
		ChunkID: "c0001", Version: 1,
		Segments: []translate.TranslatedSegment{{ID: segment.ID, Text: "你好"}},
	}
	if err := artifacts.WriteDraft(&draft); err != nil {
		t.Fatalf("写入草稿失败：%v", err)
	}
	if err := artifacts.WriteReview(&translate.Review{
		ChunkID: "c0001", DraftVersion: 1, Verdict: translate.ReviewVerdictPass,
	}); err != nil {
		t.Fatalf("写入审查失败：%v", err)
	}

	chunks, drafts, reviews, ok := ReadJobArtifacts(appPaths, manifest)
	if !ok || len(chunks) != 1 || len(drafts) != 1 || len(reviews) != 1 {
		t.Fatalf("产物读取不符：%v %v %v %v", ok, len(chunks), len(drafts), len(reviews))
	}
	markdown := RenderJobMarkdown(&source, chunks, drafts)
	if !strings.Contains(markdown, "你好") {
		t.Fatalf("合并稿应含译文：%s", markdown)
	}
	if _, ok := ReadMergeReport(appPaths, manifest); ok {
		t.Fatal("未写合并报告时不应报告成功")
	}
}

// TestLegacyPagesReadsLatestV1Book：v1 旧缓存只读兼容（错误文件不阻塞）。
func TestLegacyPagesReadsLatestV1Book(t *testing.T) {
	appPaths := testPaths(t)
	novelDir := filepath.Join(appPaths.DataDir, "translations", "42")
	if err := os.MkdirAll(novelDir, 0o755); err != nil {
		t.Fatalf("创建 v1 缓存目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(novelDir, "broken.json"), []byte("not json"), 0o644); err != nil {
		t.Fatalf("写入损坏文件失败：%v", err)
	}
	good := `{"bible":{"style":"","terms":[]},"pages":{"1":[{"line":2,"text":"旧译文"}]}}`
	if err := os.WriteFile(filepath.Join(novelDir, "good.json"), []byte(good), 0o644); err != nil {
		t.Fatalf("写入旧缓存失败：%v", err)
	}
	pages, found, err := LegacyPages(appPaths, 42)
	if err != nil || !found {
		t.Fatalf("应读到 v1 缓存：%v / %v", err, found)
	}
	if len(pages[1]) != 1 || pages[1][0].Text != "旧译文" {
		t.Fatalf("旧缓存内容不符：%+v", pages)
	}
	if _, found, err := LegacyPages(appPaths, 99); err != nil || found {
		t.Fatalf("无目录应返回 found=false：%v / %v", err, found)
	}
}

// TestExportTranslationErrorsPinMissingSource：原文缺失的 Job 不参与导出。
func TestExportTranslationErrorsPinMissingSource(t *testing.T) {
	appPaths := testPaths(t)
	settings := exportSettings(t, appPaths)
	scope := seedCompletedJob(t, appPaths, 66, "20260101000000-nosrc", "zh-CN")
	store, err := agent.OpenJobStore(appPaths, scope)
	if err != nil {
		t.Fatalf("打开 Job 失败：%v", err)
	}
	// 删除原文映射：导出前置校验按损坏跳过。
	if err := os.Remove(filepath.Join(store.Root(), "source", "source.json")); err != nil {
		t.Fatalf("删除原文失败：%v", err)
	}
	_, err = exportTranslationBlocking(appPaths, settings, 66, []string{"txt"}, nil)
	if err == nil || !strings.Contains(err.Error(), "暂无已完成的译文") {
		t.Fatalf("原文缺失应拒绝导出：%v", err)
	}
}

// 让测试引用的错误哨兵不产生未使用告警（导出错误均为字符串，含固定中文）。
var _ = errors.New

// exportNamingMeta 构造散篇命名元数据（novels 表行被截断成导出需要的字段）。
func exportNamingMeta(novelID int64, title string) filename.ExportMeta {
	return filename.ExportMeta{NovelID: novelID, Title: title, PageCount: 1}
}

// exportNamingOrderedMeta 构造系列内单话的命名元数据（带话序）。
func exportNamingOrderedMeta(novelID int64, title string, order *int64) filename.ExportMeta {
	return filename.ExportMeta{NovelID: novelID, Title: title, PageCount: 1, SeriesOrder: order}
}
