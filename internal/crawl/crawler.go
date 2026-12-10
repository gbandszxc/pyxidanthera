// crawler.go 实现小说 / 插画抓取主循环。
//
// 语义对齐 Rust `core/crawler.rs`：
//   - 小说系列来源为**整包**语义（目录游标取全部话 → 逐话抓取 → 按格式拼接
//     单文件：txt / md（目录 + 各话标题）/ epub（每话一章 + nav 目录））；
//   - single / user 来源逐篇独立文件；
//   - 每项开始前检查取消标志与暂停闸门，超时判定剔除暂停时长；
//   - 终态：正常 → done；取消 → canceled（修正 Python 版写死 done 的 bug）；
//     超时 / 外层异常 → failed；
//   - 单项失败记 failed_ids 不中断，事件载荷带 failed_item（title 未知为 null）；
//   - 文件原子写；EPUB 封面 / 内嵌图失败降级占位，不失败整篇。
package crawl

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/epub"
	"github.com/gbandszxc/Pyxidanthera/internal/filename"
	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// epubLanguage 是 EPUB `dc:language` 占位：pixiv 详情响应无语言字段，"und"
// （undetermined）让阅读器按内容回退排版（不误标日 / 中）。
const epubLanguage = "und"

// NovelCrawlArgs 是小说爬虫入参。
type NovelCrawlArgs struct {
	DB     *store.DB
	API    *pixiv.API
	Source NovelSource
	TaskID string
	// Formats 是导出格式（"txt"/"markdown"/"epub"；未知值忽略）；
	// 空则用 ["txt","markdown"]。series 来源为整包语义。
	Formats []string
	// OutputDir 相对路径锚定 DataDir（绝对路径原样）。
	OutputDir string
	// DataDir 是锚定根（AppPaths.DataDir）。
	DataDir string
	// NovelFilenameTemplate 是小说单篇文件名模板。
	NovelFilenameTemplate string
	// NovelSeriesFilenameTemplate 是系列各话文件名模板，仅 series_order 非 nil 使用。
	NovelSeriesFilenameTemplate string
	MaxWaitSeconds              int64
	Controls                    *TaskControls
	Sink                        Sink
}

// IllustCrawlArgs 是插画爬虫入参（Formats 为预留字段，插画不导出 txt/md）。
type IllustCrawlArgs struct {
	DB     *store.DB
	API    *pixiv.API
	Source IllustSource
	TaskID string
	// Formats 是预留字段，插画不使用。
	Formats   []string
	OutputDir string
	DataDir   string
	// UserID 非 nil 时按用户全集目录布局（pic/users/{作者}_{uid}/）。
	UserID *int64
	// IllustFilenameTemplate 是插画文件名模板。
	IllustFilenameTemplate string
	// Pages 是选中的 0 起页码（已归一：去重升序）；nil = 全部页。
	Pages          []int
	MaxWaitSeconds int64
	Controls       *TaskControls
	Sink           Sink
}

// RunNovelCrawler 执行小说抓取（来源解析 + 逐项抓取 + 终态事件）。
func RunNovelCrawler(ctx context.Context, args NovelCrawlArgs) {
	runNovelItems(ctx, args, nil)
}

// RunIllustCrawler 执行插画抓取。
func RunIllustCrawler(ctx context.Context, args IllustCrawlArgs) {
	runIllustItems(ctx, args, nil)
}

// runNovelItems 按给定条目跑小说抓取；presetItems 非 nil 时跳过来源解析
// （retry_failed 复用：逐 id 串行、共用新 task_id 的计数）。
//
// 系列整包分流：Source=Series 直接整包；series 任务的 retry（preset 只有
// 失败话 id）经 novels 表补 series_id 后同样整包——重新聚合全部话并重新
// 生成整包文件，preset 的「只重试失败项」在整包下展开为全量重抓。
func runNovelItems(ctx context.Context, args NovelCrawlArgs, presetItems []NovelItem) {
	if seriesID, ok := bundleSeriesID(ctx, args, presetItems); ok {
		runSeriesBundle(ctx, args, seriesID)
		return
	}

	formats := args.Formats
	if len(formats) == 0 {
		formats = []string{"txt", "markdown"}
	}
	hasEpub := hasFormat(formats, "epub")
	exporters := epub.CreateExporters(formats, nil)
	targetDir := filepath.Join(paths.AnchorOutputDir(args.OutputDir, args.DataDir), "novel")

	counters := &taskCounters{}
	started := time.Now()
	var pausedTotal time.Duration
	timedOut := false

	// 开始：状态 running + 进度 0/0/0（先标记再解析来源）。
	if err := args.DB.UpdateTaskFields(ctx, args.TaskID, []store.TaskField{{Name: "status", Value: "running"}}); err != nil {
		slog.Warn("任务状态置 running 失败", "task_id", args.TaskID, "error", err)
	}
	emitProgress(args.Sink, args.TaskID, counters, nil, nil)

	outcome := func() error {
		items := presetItems
		if items == nil {
			resolved, err := args.Source.Resolve(ctx, args.API)
			if err != nil {
				return err
			}
			items = resolved
		}
		for _, item := range items {
			if args.Controls.IsCancelled() {
				break
			}
			// 去重：已下载直接跳过（skipped+1，不发事件）。查询失败按未下载处理
			// （Rust `is_novel_downloaded` 内部吞掉 DB 错误）。
			downloaded, err := args.DB.IsNovelDownloaded(ctx, item.NovelID)
			if err != nil {
				slog.Warn("查询小说下载记录失败，按未下载处理", "novel_id", item.NovelID, "error", err)
			}
			if err == nil && downloaded {
				counters.Skipped++
				counters.Total++
				continue
			}
			counters.Total++
			pausedTotal += args.Controls.WaitIfPaused(ctx)
			if args.Controls.IsCancelled() {
				break
			}
			if timeoutExceeded(time.Since(started), pausedTotal, args.MaxWaitSeconds) {
				timedOut = true
				break
			}
			title, err := crawlOneNovel(ctx, args.API, args.DB, item.NovelID, item.Order, targetDir,
				exporters, hasEpub, args.NovelFilenameTemplate, args.NovelSeriesFilenameTemplate)
			if err != nil {
				slog.Error("抓取小说失败", "novel_id", item.NovelID, "error", err)
				counters.FailedIDs = append(counters.FailedIDs, item.NovelID)
				emitProgress(args.Sink, args.TaskID, counters, nil, failedItemFrom(item.NovelID, err))
				continue
			}
			counters.Done++
			updateTaskProgress(ctx, args.DB, args.TaskID, counters)
			emitProgress(args.Sink, args.TaskID, counters, &title, nil)
		}
		return nil
	}()

	finishTask(ctx, args.DB, args.Sink, args.TaskID, args.Controls, counters, timedOut, args.MaxWaitSeconds, outcome)
}

// bundleSeriesID 判定本次小说抓取是否走系列整包，返回系列 id。
func bundleSeriesID(ctx context.Context, args NovelCrawlArgs, presetItems []NovelItem) (int64, bool) {
	if args.Source.Kind == NovelSeries {
		return args.Source.ID, true
	}
	if presetItems == nil {
		return 0, false
	}
	task, err := args.DB.GetTask(ctx, args.TaskID)
	if err != nil || task.SourceType != "series" {
		return 0, false
	}
	for _, item := range presetItems {
		row, err := args.DB.GetNovel(ctx, item.NovelID)
		if err == nil && row.SeriesID != nil {
			return *row.SeriesID, true
		}
	}
	return 0, false
}

// runSeriesBundle 是系列整包流程：目录游标聚合 → 逐话 get_novel（现有 client
// 限速管线，不自建并发）→ 收集全部话后按格式拼接**单文件**（txt/md/epub
// 各一，文件名同词干不同扩展名）。
//
//   - 进度：total=话数、done=已完成话数、current_title=当前话标题；单话失败
//     记 failed_ids 不中断（失败话不进整包）；
//   - 已下载话**不跳过**（整包需要全话正文；逐话记录 INSERT OR REPLACE 照旧）；
//   - 正常跑完（非取消 / 超时）且有至少一话 → 写整包；有失败话时也写；
//     取消 / 超时 → 不写；
//   - 整包文件不落 novels 表（tasks 已有任务记录）。
func runSeriesBundle(ctx context.Context, args NovelCrawlArgs, seriesID int64) {
	formats := args.Formats
	if len(formats) == 0 {
		formats = []string{"txt", "markdown"}
	}
	hasTxt := hasFormat(formats, "txt")
	hasMd := hasFormat(formats, "markdown")
	hasEpub := hasFormat(formats, "epub")
	targetDir := filepath.Join(paths.AnchorOutputDir(args.OutputDir, args.DataDir), "novel")

	counters := &taskCounters{}
	started := time.Now()
	var pausedTotal time.Duration
	timedOut := false

	if err := args.DB.UpdateTaskFields(ctx, args.TaskID, []store.TaskField{{Name: "status", Value: "running"}}); err != nil {
		slog.Warn("任务状态置 running 失败", "task_id", args.TaskID, "error", err)
	}
	emitProgress(args.Sink, args.TaskID, counters, nil, nil)

	outcome := func() error {
		catalog, err := args.API.GetSeriesContentAll(ctx, seriesID)
		if err != nil {
			return err
		}
		counters.Total = int64(len(catalog.Items))
		updateTaskProgress(ctx, args.DB, args.TaskID, counters)
		emitProgress(args.Sink, args.TaskID, counters, nil, nil)

		episodes := make([]epub.SeriesEpisode, 0, len(catalog.Items))
		firstAuthor := ""
		collector := newAssetCollector(args.API)
		for _, item := range catalog.Items {
			if args.Controls.IsCancelled() {
				break
			}
			pausedTotal += args.Controls.WaitIfPaused(ctx)
			if args.Controls.IsCancelled() {
				break
			}
			if timeoutExceeded(time.Since(started), pausedTotal, args.MaxWaitSeconds) {
				timedOut = true
				break
			}
			data, err := args.API.GetNovel(ctx, item.NovelID)
			if err != nil {
				slog.Error("抓取小说失败", "novel_id", item.NovelID, "error", err)
				counters.FailedIDs = append(counters.FailedIDs, item.NovelID)
				emitProgress(args.Sink, args.TaskID, counters, nil, failedItemFrom(item.NovelID, err))
				continue
			}
			// 先落库（逐话 INSERT OR REPLACE 照旧），失败计 failed 不中断。
			order := item.ContentOrder
			if err := insertNovelRow(ctx, args.DB, data, item.NovelID, &order); err != nil {
				slog.Error("抓取小说失败：落库失败", "novel_id", item.NovelID, "error", err)
				counters.FailedIDs = append(counters.FailedIDs, item.NovelID)
				title := data.Title
				emitProgress(args.Sink, args.TaskID, counters, nil, &contract.FailedItem{ID: item.NovelID, Title: &title, Error: err.Error()})
				continue
			}
			if hasEpub {
				collector.collectContent(ctx, data.Content, data.TextEmbeddedImages)
			}
			if firstAuthor == "" {
				firstAuthor = data.UserName
			}
			episodes = append(episodes, epub.SeriesEpisode{Order: order, Title: data.Title, Content: data.Content})
			counters.Done++
			updateTaskProgress(ctx, args.DB, args.TaskID, counters)
			title := data.Title
			emitProgress(args.Sink, args.TaskID, counters, &title, nil)
		}

		// 正常跑完（非取消 / 超时）且有话 → 拼接单文件；系列标题缺失回落首话标题。
		if !timedOut && !args.Controls.IsCancelled() && len(episodes) > 0 {
			seriesTitle := catalog.SeriesTitle
			if seriesTitle == "" {
				seriesTitle = episodes[0].Title
			}
			author := catalog.AuthorName
			if author == "" {
				author = firstAuthor
			}
			meta := filename.ExportMeta{
				// 整包无单篇 id：{nid} 语义回落 series_id。
				NovelID:     seriesID,
				Title:       seriesTitle,
				PageCount:   int64(len(episodes)),
				UserName:    author,
				UserID:      catalog.UserID,
				SeriesID:    &seriesID,
				SeriesOrder: nil,
			}
			template := args.NovelSeriesFilenameTemplate
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				return err
			}
			if hasTxt {
				name := filename.MakeBundleFilename(meta, "txt", template)
				if err := writeFileAtomic(filepath.Join(targetDir, name), []byte(epub.RenderSeriesTxt(episodes))); err != nil {
					return err
				}
			}
			if hasMd {
				name := filename.MakeBundleFilename(meta, "md", template)
				if err := writeFileAtomic(filepath.Join(targetDir, name), []byte(epub.RenderSeriesMarkdown(seriesTitle, episodes))); err != nil {
					return err
				}
			}
			if hasEpub {
				book := buildSeriesEpub(ctx, args.API, seriesTitle, author, catalog.CoverURL, episodes, collector, seriesID)
				exporter := epub.EpubExporter{Book: book}
				if _, err := exporter.Export("", meta, targetDir, template); err != nil {
					return err
				}
			}
			slog.Info("系列整包已生成", "series_id", seriesID, "episodes", len(episodes), "formats", formats)
		}
		return nil
	}()

	finishTask(ctx, args.DB, args.Sink, args.TaskID, args.Controls, counters, timedOut, args.MaxWaitSeconds, outcome)
}

// crawlOneNovel 抓取单篇小说：get_novel → 写库 → 按格式导出并回写路径。
//
// 文件名按模板渲染：Order 非 nil 用系列模板，否则单篇模板；渲染为空回落
// 现行命名。HasEPUB 时先构建 EpubBook（封面 / 内嵌图，失败降级占位）。
func crawlOneNovel(
	ctx context.Context,
	api *pixiv.API,
	db *store.DB,
	novelID int64,
	order *int64,
	targetDir string,
	exporters []epub.Exporter,
	hasEPUB bool,
	novelTemplate, seriesTemplate string,
) (string, error) {
	data, err := api.GetNovel(ctx, novelID)
	if err != nil {
		return "", newItemError(nil, err)
	}
	title := data.Title
	fail := func(err error) *itemError { return newItemError(&title, err) }

	if err := insertNovelRow(ctx, db, data, novelID, order); err != nil {
		return "", fail(err)
	}

	meta := filename.ExportMeta{
		NovelID:     novelID,
		Title:       title,
		PageCount:   data.PageCount,
		SeriesOrder: order,
		UserName:    data.UserName,
		UserID:      data.UserID,
		SeriesID:    data.SeriesID,
	}
	template := novelTemplate
	if order != nil {
		template = seriesTemplate
	}
	all := exporters
	if hasEPUB {
		book := buildNovelEpub(ctx, api, data)
		all = append(append([]epub.Exporter(nil), exporters...), epub.EpubExporter{Book: book})
	}
	for _, exporter := range all {
		path, err := exporter.Export(data.Content, meta, targetDir, template)
		if err != nil {
			return "", fail(err)
		}
		switch {
		case strings.HasSuffix(path, ".txt"):
			if err := db.UpdateNovelPaths(ctx, novelID, &path, nil); err != nil {
				return "", fail(err)
			}
		case strings.HasSuffix(path, ".md"):
			if err := db.UpdateNovelPaths(ctx, novelID, nil, &path); err != nil {
				return "", fail(err)
			}
		case strings.HasSuffix(path, ".epub"):
			if err := db.UpdateNovelEpubPath(ctx, novelID, path); err != nil {
				return "", fail(err)
			}
		}
	}
	return title, nil
}

// insertNovelRow 写入 / 覆写小说记录（INSERT OR REPLACE）。
func insertNovelRow(ctx context.Context, db *store.DB, data pixiv.NovelData, novelID int64, order *int64) error {
	userName := data.UserName
	pageCount := data.PageCount
	textLength := int64(utf8.RuneCountInString(data.Content))
	modificationDate := data.UpdateDate
	return db.InsertNovel(ctx, &store.NovelInsert{
		NovelID:          novelID,
		Title:            data.Title,
		SeriesID:         data.SeriesID,
		SeriesOrder:      order,
		AuthorID:         data.UserID,
		AuthorName:       &userName,
		PageCount:        &pageCount,
		TextLength:       &textLength,
		CapturedAt:       store.NowISO(),
		ModificationDate: &modificationDate,
		Status:           "ok",
	})
}

// buildNovelEpub 构建单篇 EpubBook：正文渲染为 1 个章节；封面 = 封面下载，
// 失败 / 缺失 → 占位封面（seed = novel_id）。
func buildNovelEpub(ctx context.Context, api *pixiv.API, data pixiv.NovelData) *epub.Book {
	collector := newAssetCollector(api)
	collector.collectContent(ctx, data.Content, data.TextEmbeddedImages)
	resolver := collector.resolver()
	body := epub.RenderXHTMLBody(data.Content, resolver)
	cover := downloadCover(ctx, api, data.CoverURL)
	book := &epub.Book{
		Title:    data.Title,
		Author:   data.UserName,
		Language: epubLanguage,
		UUID:     newTaskID(),
		Chapters: []epub.Chapter{{Title: data.Title, XHTMLBody: body}},
		Cover:    cover,
		Images:   collector.images,
	}
	if cover == nil {
		book.PlaceholderCover = &epub.PlaceholderCoverSpec{Title: data.Title, Author: data.UserName, SeedID: data.NovelID}
	}
	return book
}

// buildSeriesEpub 构建系列整包 EpubBook：每话一个章节（标题「第{order}话
// {title}」），nav/ncx 即目录；封面失败 / 缺失 → 占位封面（seed = series_id）。
func buildSeriesEpub(
	ctx context.Context,
	api *pixiv.API,
	seriesTitle, author, coverURL string,
	episodes []epub.SeriesEpisode,
	collector *assetCollector,
	seriesID int64,
) *epub.Book {
	cover := downloadCover(ctx, api, coverURL)
	resolver := collector.resolver()
	book := &epub.Book{
		Title:    seriesTitle,
		Author:   author,
		Language: epubLanguage,
		UUID:     newTaskID(),
		Chapters: epub.SeriesChapters(episodes, resolver),
		Cover:    cover,
		Images:   append([]epub.EmbeddedImage(nil), collector.images...),
	}
	if cover == nil {
		book.PlaceholderCover = &epub.PlaceholderCoverSpec{Title: seriesTitle, Author: author, SeedID: seriesID}
	}
	return book
}

// imageMarkRE 匹配正文图片标记：`[uploadedimage:id]` / `[pixivimage:id(-N)]`。
var imageMarkRE = regexp.MustCompile(`\[(uploadedimage|pixivimage):([^\]]+)\]`)

// assetCollector 是 EPUB 内嵌图收集器：解析正文标记 → 逐图走限速管线下载 →
// 登记 Book.Images 与「标记 id → images/ 条目文件名」映射。单图失败仅跳过
// 登记（渲染为占位），不失败整篇 / 整包；同一标记 id（含跨话）只下载一次。
type assetCollector struct {
	api *pixiv.API
	// entries 是标记 id（含 pixivimage 的 -N）→ images/ 条目文件名（stem.ext）。
	entries map[string]string
	// images 是下载成功的内嵌图资源。
	images []epub.EmbeddedImage
	// illustCache 缓存 pixivimage 引用的 illust 元数据（同 illust 多页共享一次请求）。
	illustCache map[int64]pixiv.IllustData
}

func newAssetCollector(api *pixiv.API) *assetCollector {
	return &assetCollector{
		api:         api,
		entries:     make(map[string]string),
		illustCache: make(map[int64]pixiv.IllustData),
	}
}

// collectContent 收集 content 中全部图片标记；embedded = 该篇 textEmbeddedImages。
func (c *assetCollector) collectContent(ctx context.Context, content string, embedded map[string]string) {
	normalized := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	seen := make(map[string]struct{})
	for _, caps := range imageMarkRE.FindAllStringSubmatch(normalized, -1) {
		kind := caps[1]
		id := strings.TrimSpace(caps[2])
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := c.entries[id]; ok {
			continue
		}
		if kind == "uploadedimage" {
			url := embedded[id]
			if url != "" {
				c.downloadAndRegister(ctx, id, url)
			} else {
				slog.Warn("EPUB 内嵌图在 textEmbeddedImages 中缺失，渲染为占位", "id", id)
			}
			continue
		}
		c.collectPixivImage(ctx, id)
	}
}

// collectPixivImage 处理 `[pixivimage:id(-N)]`：元数据缓存优先 → 第 N 页原图。
func (c *assetCollector) collectPixivImage(ctx context.Context, id string) {
	illustID, page, ok := parsePixivImageID(id)
	if !ok {
		slog.Warn("EPUB 内嵌图不是合法的 pixivimage 标记，渲染为占位", "id", id)
		return
	}
	data, ok := c.illustCache[illustID]
	if !ok {
		fetched, err := c.api.GetIllust(ctx, illustID)
		if err != nil {
			slog.Warn("EPUB 内嵌图取插画元数据失败，渲染为占位", "id", id, "error", err)
			return
		}
		c.illustCache[illustID] = fetched
		data = fetched
	}
	urls := collectPageURLs(data)
	if page < len(urls) && urls[page] != "" {
		c.downloadAndRegister(ctx, id, urls[page])
		return
	}
	slog.Warn("EPUB 内嵌图页码超出作品页数，渲染为占位", "id", id)
}

// downloadAndRegister 下载并登记：成功 → entries[id] = "stem.ext" + images 追加。
func (c *assetCollector) downloadAndRegister(ctx context.Context, id, url string) {
	raw, err := c.api.Client().DownloadBytes(ctx, url)
	if err != nil {
		slog.Warn("EPUB 内嵌图下载失败，渲染为占位", "id", id, "error", err)
		return
	}
	ext := urlExt(url)
	c.entries[id] = epubImageStem(id) + "." + ext
	c.images = append(c.images, epub.EmbeddedImage{ID: id, Bytes: raw, Ext: ext})
}

// resolver 返回渲染用 ImageResolver（未登记 → ok=false → 占位）。
func (c *assetCollector) resolver() epub.ImageResolver {
	return func(id string) (string, bool) {
		name, ok := c.entries[id]
		return name, ok
	}
}

// downloadCover 下载封面位图；URL 空 / 下载失败 → nil（调用方回落占位封面）。
func downloadCover(ctx context.Context, api *pixiv.API, url string) *epub.CoverImage {
	if url == "" {
		return nil
	}
	raw, err := api.Client().DownloadBytes(ctx, url)
	if err != nil {
		slog.Warn("EPUB 封面下载失败，改用占位封面", "error", err)
		return nil
	}
	return &epub.CoverImage{Bytes: raw, Ext: urlExt(url)}
}

// parsePixivImageID 把 `[pixivimage:ID]` / `[pixivimage:ID-N]` 解析为
// (illust_id, 页码 0 起)；无 `-N` 按第 0 页；非数字 → ok=false。
func parsePixivImageID(markID string) (int64, int, bool) {
	idx := strings.LastIndexByte(markID, '-')
	if idx < 0 {
		id, err := strconv.ParseInt(strings.TrimSpace(markID), 10, 64)
		if err != nil {
			return 0, 0, false
		}
		return id, 0, true
	}
	id, err := strconv.ParseInt(strings.TrimSpace(markID[:idx]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	page, err := strconv.Atoi(strings.TrimSpace(markID[idx+1:]))
	if err != nil || page < 0 {
		return 0, 0, false
	}
	return id, page, true
}

// epubImageStem 与 epub 包 sanitize_image_id 同口径（该函数私有，此处复刻；
// 两处须同步）：`[A-Za-z0-9_-]` 之外替换 `_`，空串 → "_"。
func epubImageStem(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		if r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// failedItemFrom 把单项失败转成事件载荷（title 未知 → nil → JSON null）。
func failedItemFrom(id int64, err error) *contract.FailedItem {
	item := &contract.FailedItem{ID: id, Error: err.Error()}
	var ie *itemError
	if asItemError(err, &ie) {
		item.Title = ie.Title
	}
	return item
}

// asItemError 是 errors.As 的薄封装（避免在热路径构造包装错误）。
func asItemError(err error, target **itemError) bool {
	if ie, ok := err.(*itemError); ok {
		*target = ie
		return true
	}
	return false
}

// hasFormat 报告 formats 是否包含指定格式。
func hasFormat(formats []string, want string) bool {
	for _, f := range formats {
		if f == want {
			return true
		}
	}
	return false
}

// marshalInt64Array 把 int64 切片序列化为 JSON 数组；nil 视为空数组（Rust
// `Vec` 序列化恒为 `[]`，不能是 Go 的 `null`）。
func marshalInt64Array(values []int64) string {
	if values == nil {
		return "[]"
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// marshalStringArray 同上，用于 saved_paths。
func marshalStringArray(values []string) string {
	if values == nil {
		return "[]"
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(raw)
}
