// illust_crawler.go 实现插画抓取与单页保存。
//
// 语义对齐 Rust `core/illust_crawler.rs` + `core/crawler.rs` 的插画部分：
//   - 页 URL 收集：登录态 meta.pages 优先，缺失时从 p0 直链 `_p0.ext →
//     _pN.ext` 推导；p0 也缺失 → 调用方报「没有可用原图 URL」；
//   - 用户全集目录布局 `pic/users/{sanitize(作者名)}_{uid}/`（拿不到作者名
//     退回 `user_{uid}`）；
//   - ugoira 下载原始尺寸帧 ZIP，经 ugoira 包编码为 GIF；
//   - 已下载判定按页，选中页与既有 saved_pages 求差集并合并回写；
//   - 单作品源按页推进（每保存一页 done+1），用户全集 / 重试按作品推进。
package crawl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gbandszxc/Pyxidanthera/internal/filename"
	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
	"github.com/gbandszxc/Pyxidanthera/internal/ugoira"
)

// p0PageRE 匹配 p0 直链末尾的页码与扩展名（带 hash 的 URL 同样适用）。
var p0PageRE = regexp.MustCompile(`_p0(\.[A-Za-z0-9]+)$`)

// collectPageURLs 收集作品各页原图 URL（登录态 meta 优先，缺失时从 p0
// 直链推导兜底）。meta 列表非空即用（条目可能含空串，下载时跳过）。
func collectPageURLs(data pixiv.IllustData) []string {
	if len(data.MetaPagesOriginal) > 0 {
		return append([]string(nil), data.MetaPagesOriginal...)
	}
	if data.URLsOriginalP0 == "" {
		return nil
	}
	capacity := data.PageCount
	if capacity < 1 {
		capacity = 1
	}
	urls := make([]string, 0, capacity)
	urls = append(urls, data.URLsOriginalP0)
	for page := int64(1); page < data.PageCount; page++ {
		urls = append(urls, derivePageURL(data.URLsOriginalP0, page))
	}
	return urls
}

// derivePageURL 从 p0 直链推导第 N 页原图：`_p0.{ext} → _p{N}.{ext}`；
// 无 `_p0.` 后缀时原样返回。
func derivePageURL(p0URL string, page int64) string {
	return p0PageRE.ReplaceAllString(p0URL, "_p"+strconv.FormatInt(page, 10)+"${1}")
}

// urlExt 从 URL 取扩展名：去查询串 / 锚点，取末段路径中最后一个 `.` 之后的
// 部分；仅接受 1..=8 位 ASCII 字母数字，其余回退 "bin"，避免 Windows 路径
// 分隔符 / ADS。
func urlExt(rawURL string) string {
	noQuery := rawURL
	if idx := strings.IndexAny(noQuery, "?#"); idx >= 0 {
		noQuery = noQuery[:idx]
	}
	lastSegment := noQuery
	if idx := strings.LastIndexByte(lastSegment, '/'); idx >= 0 {
		lastSegment = lastSegment[idx+1:]
	}
	idx := strings.LastIndexByte(lastSegment, '.')
	if idx < 0 {
		return "bin"
	}
	ext := lastSegment[idx+1:]
	if len(ext) == 0 || len(ext) > 8 {
		return "bin"
	}
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return "bin"
		}
	}
	return ext
}

// safeTitleOrID 文件名安全化（标题净化后为空 → 用 artwork id 字符串兜底）。
func safeTitleOrID(title string, artworkID int64) string {
	safe := filename.SanitizeFilename(title)
	if safe == "" {
		return strconv.FormatInt(artworkID, 10)
	}
	return safe
}

// pageFilename 是普通页文件名：`{safe}_{artwork_id}_p{idx}.{ext}`。
func pageFilename(safeTitle string, artworkID int64, idx int, url string) string {
	return fmt.Sprintf("%s_%d_p%d.%s", safeTitle, artworkID, idx, urlExt(url))
}

// ugoiraFilename 是动图 GIF 文件名：`{safe}_{artwork_id}_ugoira.gif`。
func ugoiraFilename(safeTitle string, artworkID int64) string {
	return fmt.Sprintf("%s_%d_ugoira.gif", safeTitle, artworkID)
}

// pageFilenameWithTemplate 按模板渲染普通页文件名（含 `.{url_ext}`）；
// 渲染为空 → 回落 pageFilename。
func pageFilenameWithTemplate(info filename.IllustNameInfo, template string, idx int, url string) string {
	if stem, ok := filename.RenderIllust(info, template, idx, false); ok {
		return stem + "." + urlExt(url)
	}
	return pageFilename(safeTitleOrID(info.Title, info.ID), info.ID, idx, url)
}

// ugoiraFilenameWithTemplate 按模板渲染动图 GIF 文件名（含 `.gif`）；
// 渲染为空 → 回落 ugoiraFilename。
func ugoiraFilenameWithTemplate(info filename.IllustNameInfo, template string) string {
	if stem, ok := filename.RenderIllust(info, template, 0, true); ok {
		return stem + ".gif"
	}
	return ugoiraFilename(safeTitleOrID(info.Title, info.ID), info.ID)
}

// userDirName 返回用户全集目录名：`{sanitize(作者名)}_{uid}`；作者名取
// name||account，拿不到（接口失败 / 两者为空）退回 `user_{uid}`。
func userDirName(ctx context.Context, api *pixiv.API, userID int64) string {
	name, account, err := api.GetUserInfo(ctx, userID)
	if err != nil {
		slog.Warn("获取用户信息失败，目录退回 userId", "user_id", userID, "error", err)
		return fmt.Sprintf("user_%d", userID)
	}
	picked := name
	if picked == "" {
		picked = account
	}
	if picked != "" {
		return fmt.Sprintf("%s_%d", filename.SanitizeFilename(picked), userID)
	}
	slog.Warn("用户信息缺 name/account，目录退回 userId", "user_id", userID)
	return fmt.Sprintf("user_%d", userID)
}

// savedPair 是「页码 → 路径」对（saved_pages 与 saved_paths 同序一一对应）。
type savedPair struct {
	Page int
	Path string
}

// savedPairs 把既有记录解析为 (页码, 路径) 对；坏 JSON 视为空。
func savedPairs(savedPaths, savedPages string) []savedPair {
	var paths []string
	_ = jsonUnmarshal([]byte(savedPaths), &paths)
	var pages []int64
	_ = jsonUnmarshal([]byte(savedPages), &pages)
	// Rust `pages.filter(>=0).zip(paths)`：先过滤负数，再从头与路径对齐。
	valid := make([]int64, 0, len(pages))
	for _, page := range pages {
		if page >= 0 {
			valid = append(valid, page)
		}
	}
	pairs := make([]savedPair, 0, min(len(paths), len(valid)))
	for i := range min(len(paths), len(valid)) {
		pairs = append(pairs, savedPair{Page: int(valid[i]), Path: paths[i]})
	}
	return pairs
}

// mergeSaved 合并既有与新增的「页 → 路径」（同页新增覆盖既有），按页码升序
// 返回一一对应的 (pages, paths)。
func mergeSaved(existing, added []savedPair) ([]int64, []string) {
	merged := append([]savedPair(nil), existing...)
	for _, add := range added {
		replaced := false
		for i := range merged {
			if merged[i].Page == add.Page {
				merged[i].Path = add.Path
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, add)
		}
	}
	sortPairs(merged)
	pages := make([]int64, len(merged))
	paths := make([]string, len(merged))
	for i, pair := range merged {
		pages[i] = int64(pair.Page)
		paths[i] = pair.Path
	}
	return pages, paths
}

// isSavedUgoiraGIF 判定路径是否现有 GIF 文件（ugoira 只有现存 GIF 计为已下载）。
func isSavedUgoiraGIF(path string) bool {
	if !strings.EqualFold(filepath.Ext(path), ".gif") {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// SavedIllustPage 是单张图片保存结果（右键菜单 `illust_save_page`）。
type SavedIllustPage struct {
	ArtworkID int64  `json:"artwork_id"`
	Page      int64  `json:"page"`
	Title     string `json:"title"`
	Path      string `json:"path"`
	// AlreadySaved 表示该页（或动图 GIF）此前已保存且文件仍在：本次未重新下载。
	AlreadySaved bool `json:"already_saved"`
	// Ugoira 表示动图：保存为 GIF（saved_pages 恒 [0]）。
	Ugoira bool `json:"ugoira"`
}

// SaveIllustPage 保存作品中的单张图（或 ugoira GIF）。
//
// 与抓取任务复用同一条落盘 / 历史路径：crawlOneIllust 负责按模板写文件并把
// saved_paths / saved_pages 与既有记录合并后 upsert（captured_at 刷新），
// 因此右键保存同样会在下载历史留痕。已保存且文件仍存在时不触网。
func SaveIllustPage(ctx context.Context, db *store.DB, api *pixiv.API, artworkID int64, page int, baseDir, template string) (SavedIllustPage, error) {
	existingRow, _ := db.GetIllustration(ctx, artworkID)
	var existingPairs []savedPair
	if existingRow != nil {
		existingPairs = savedPairs(existingRow.SavedPaths, existingRow.SavedPages)
	}
	wasUgoira := existingRow != nil && existingRow.IllustType == ugoiraType
	// 旧 ZIP 记录在 GIF 成功保存前仍保留，重新下载时只复用现存的 GIF。
	for _, pair := range existingPairs {
		if pair.Page != page {
			continue
		}
		reusable := fileExists(pair.Path)
		if wasUgoira {
			reusable = isSavedUgoiraGIF(pair.Path)
		}
		if reusable {
			return SavedIllustPage{
				ArtworkID:    artworkID,
				Page:         int64(page),
				Title:        existingRow.Title,
				Path:         pair.Path,
				AlreadySaved: true,
				Ugoira:       wasUgoira,
			}, nil
		}
	}

	// 先取详情：校验页码与动图语义，并把同一份响应交给下载函数复用。
	data, err := api.GetIllust(ctx, artworkID)
	if err != nil {
		return SavedIllustPage{}, err
	}
	isUgoira := data.IllustType == ugoiraType
	if isUgoira && page != 0 {
		return SavedIllustPage{}, errors.New("动图只有第 1 页")
	}
	pageCount := max(data.PageCount, 1)
	if !isUgoira && int64(page) >= pageCount {
		return SavedIllustPage{}, fmt.Errorf("页码超出作品范围（共 %d 页）", pageCount)
	}
	cache := map[int64]pixiv.IllustData{artworkID: data}
	title, err := crawlOneIllust(ctx, api, db, artworkID, baseDir, cache, template, []int{page}, existingPairs, nil)
	if err != nil {
		return SavedIllustPage{}, err
	}

	// 重新读取「页 → 路径」：下载函数已把本页与既有页合并回写。
	row, rowErr := db.GetIllustration(ctx, artworkID)
	if rowErr != nil {
		return SavedIllustPage{}, errors.New("保存后未找到插画记录")
	}
	path := ""
	found := false
	for _, pair := range savedPairs(row.SavedPaths, row.SavedPages) {
		if pair.Page == page {
			path = pair.Path
			found = true
			break
		}
	}
	if !found {
		return SavedIllustPage{}, errors.New("保存后未找到该页文件路径")
	}
	return SavedIllustPage{
		ArtworkID:    artworkID,
		Page:         int64(page),
		Title:        title,
		Path:         path,
		AlreadySaved: false,
		Ugoira:       isUgoira,
	}, nil
}

// runIllustItems 是插画抓取主循环；presetIDs 非 nil 时跳过来源解析与分母
// 预取（retry_failed 复用：逐 id 单作品语义、增量计数）。
func runIllustItems(ctx context.Context, args IllustCrawlArgs, presetIDs []int64) {
	counters := &taskCounters{}
	started := timeNow()
	var pausedTotal timeDuration
	timedOut := false

	// 输出目录：单作品 {output}/pic/；用户全集 {output}/pic/users/{作者}_{uid}/。
	baseDir := filepath.Join(paths.AnchorOutputDir(args.OutputDir, args.DataDir), "pic")
	if args.UserID != nil {
		baseDir = filepath.Join(baseDir, "users", userDirName(ctx, args.API, *args.UserID))
	}

	// 预取分母 + 解析 id 列表：
	// - Single：get_illust 一次（缓存复用），分母 = max(1, pageCount)，失败退增量计数；
	// - User：resolve 一次，分母 = 数量。
	illustCache := make(map[int64]pixiv.IllustData)
	var ids []int64
	var preTotal *int64
	var resolveErr error
	switch {
	case presetIDs != nil:
		ids = presetIDs
	case args.Source.Kind == IllustSingle:
		data, err := args.API.GetIllust(ctx, args.Source.ID)
		if err != nil {
			slog.Warn("预取插画分母失败，退回增量计数", "task_id", args.TaskID, "illust_id", args.Source.ID, "error", err)
			ids = []int64{args.Source.ID}
		} else {
			var total int64
			if args.Pages != nil {
				count := int64(0)
				for _, idx := range args.Pages {
					if int64(idx) < max(data.PageCount, 1) {
						count++
					}
				}
				total = max(count, 1)
			} else {
				total = max(data.PageCount, 1)
			}
			illustCache[args.Source.ID] = data
			ids = []int64{args.Source.ID}
			preTotal = &total
		}
	default:
		resolved, err := args.Source.Resolve(ctx, args.API)
		if err != nil {
			resolveErr = err
		} else {
			ids = resolved
			total := int64(len(resolved))
			preTotal = &total
		}
	}
	if resolveErr != nil {
		// 解析失败走外层异常语义：先记 running 再转 failed。
		if err := args.DB.UpdateTaskFields(ctx, args.TaskID, []store.TaskField{{Name: "status", Value: "running"}}); err != nil {
			slog.Warn("任务状态置 running 失败", "task_id", args.TaskID, "error", err)
		}
		emitProgress(args.Sink, args.TaskID, counters, nil, nil)
		slog.Error("任务异常", "task_id", args.TaskID, "error", resolveErr)
		markTaskFailed(ctx, args.DB, args.TaskID, resolveErr.Error())
		emitDone(args.Sink, args.TaskID, "failed", counters)
		return
	}
	if preTotal != nil {
		counters.Total = *preTotal
	}
	// 单作品源按页推进（每保存一页 done+1）；用户全集 / 重试按作品推进。
	perPage := presetIDs == nil && args.Source.Kind == IllustSingle

	// 开始：状态 running + 预置分母，进度 0。
	if err := args.DB.UpdateTaskFields(ctx, args.TaskID, []store.TaskField{
		{Name: "status", Value: "running"},
		{Name: "total", Value: counters.Total},
	}); err != nil {
		slog.Warn("任务状态置 running 失败", "task_id", args.TaskID, "error", err)
	}
	emitProgress(args.Sink, args.TaskID, counters, nil, nil)

	outcome := func() error {
		for _, artworkID := range ids {
			if args.Controls.IsCancelled() {
				break
			}
			existing := existingIllustration(ctx, args.DB, artworkID)
			var selected []int
			var existingSaved []savedPair
			if args.Pages == nil {
				if existing != nil {
					counters.Skipped++
					if preTotal == nil {
						counters.Total++
					}
					continue
				}
			} else if existing == nil {
				selected = args.Pages
			} else {
				// ugoira 的既有页集合归一后恒为 [0]，走同一差集逻辑。
				have := savedPairs(existing.SavedPaths, existing.SavedPages)
				diff := make([]int, 0, len(args.Pages))
				for _, wanted := range args.Pages {
					hit := false
					for _, pair := range have {
						if pair.Page == wanted {
							hit = true
							break
						}
					}
					if !hit {
						diff = append(diff, wanted)
					}
				}
				already := int64(len(args.Pages) - len(diff))
				// 单作品源按页推进（done+skipped=total）→ 按页计；重试 / 全集
				// 按作品推进 → 全命中才 +1。
				switch {
				case preTotal != nil:
					counters.Skipped += already
				case len(diff) == 0:
					counters.Skipped++
				}
				if len(diff) == 0 {
					if preTotal == nil {
						counters.Total++
					}
					continue
				}
				selected = diff
				existingSaved = have
			}
			if preTotal == nil {
				counters.Total++
			}
			pausedTotal += args.Controls.WaitIfPaused(ctx)
			if args.Controls.IsCancelled() {
				break
			}
			if timeoutExceeded(timeSince(started), pausedTotal, args.MaxWaitSeconds) {
				timedOut = true
				break
			}
			var onPageSaved func()
			if perPage {
				onPageSaved = func() {
					counters.Done++
					updateTaskProgress(ctx, args.DB, args.TaskID, counters)
					emitProgress(args.Sink, args.TaskID, counters, nil, nil)
				}
			}
			title, err := crawlOneIllust(ctx, args.API, args.DB, artworkID, baseDir, illustCache, args.IllustFilenameTemplate, selected, existingSaved, onPageSaved)
			if err != nil {
				slog.Error("抓取插画失败", "artwork_id", artworkID, "error", err)
				counters.FailedIDs = append(counters.FailedIDs, artworkID)
				emitProgress(args.Sink, args.TaskID, counters, nil, failedItemFrom(artworkID, err))
				continue
			}
			// 用户全集 / 重试：每完成一个作品 done+1（单作品源已在页级 bump）。
			if !perPage {
				counters.Done++
				updateTaskProgress(ctx, args.DB, args.TaskID, counters)
				emitProgress(args.Sink, args.TaskID, counters, &title, nil)
			}
		}
		return nil
	}()

	finishTask(ctx, args.DB, args.Sink, args.TaskID, args.Controls, counters, timedOut, args.MaxWaitSeconds, outcome)
}

// existingIllustration 读取既有插画记录；ugoira 只有现存 GIF 计为已下载，
// 旧 ZIP 记录可重新下载。
func existingIllustration(ctx context.Context, db *store.DB, artworkID int64) *store.IllustrationRow {
	row, err := db.GetIllustration(ctx, artworkID)
	if err != nil {
		return nil
	}
	if row.IllustType != ugoiraType {
		return row
	}
	for _, pair := range savedPairs(row.SavedPaths, row.SavedPages) {
		if pair.Page == 0 && isSavedUgoiraGIF(pair.Path) {
			return row
		}
	}
	return nil
}

// crawlOneIllust 抓取单幅插画：get_illust（缓存优先）→ 逐页下载 / ugoira GIF
// → 写库。pages 非 nil 时只下载其中页码（0 起）；existing 为既有记录，
// 结果与之合并后整体回写。onPageSaved 每保存一页（或动图 GIF）回调一次。
func crawlOneIllust(
	ctx context.Context,
	api *pixiv.API,
	db *store.DB,
	artworkID int64,
	baseDir string,
	cache map[int64]pixiv.IllustData,
	template string,
	pages []int,
	existing []savedPair,
	onPageSaved func(),
) (string, error) {
	data, ok := cache[artworkID]
	if ok {
		delete(cache, artworkID)
	} else {
		fetched, err := api.GetIllust(ctx, artworkID)
		if err != nil {
			return "", newItemError(nil, err)
		}
		data = fetched
	}
	title := data.Title
	if title == "" {
		title = strconv.FormatInt(artworkID, 10)
	}
	nameInfo := filename.IllustNameInfo{UserName: data.UserName, UserID: data.UserID, Title: data.Title, ID: artworkID}
	fail := func(err error) *itemError { return newItemError(&title, err) }

	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return "", fail(err)
	}
	added := make([]savedPair, 0, len(pages))

	if data.IllustType == ugoiraType {
		meta, err := api.GetUgoiraMeta(ctx, artworkID)
		if err != nil {
			return "", fail(err)
		}
		zipBytes, err := api.Client().DownloadBytes(ctx, meta.ZipURL)
		if err != nil {
			return "", fail(err)
		}
		frames := make([]ugoira.Frame, len(meta.Frames))
		for i, frame := range meta.Frames {
			frames[i] = ugoira.Frame{File: frame.File, Delay: int64(frame.Delay)}
		}
		gifBytes, err := ugoira.EncodeGIFFromZip(zipBytes, frames)
		if err != nil {
			return "", fail(err)
		}
		path := filepath.Join(baseDir, ugoiraFilenameWithTemplate(nameInfo, template))
		if err := writeFileAtomic(path, gifBytes); err != nil {
			return "", fail(err)
		}
		// ugoira 恒为单页 [0]。
		added = append(added, savedPair{Page: 0, Path: path})
		if onPageSaved != nil {
			onPageSaved()
		}
	} else {
		urls := collectPageURLs(data)
		if len(urls) == 0 {
			return "", newItemError(&title, fmt.Errorf("作品 %d 没有可用原图 URL", artworkID))
		}
		for idx, url := range urls {
			if url == "" {
				continue
			}
			// 按页过滤：pages 为 nil → 全部；非 nil → 只下选中页。
			if pages != nil && !containsInt(pages, idx) {
				continue
			}
			raw, err := api.Client().DownloadBytes(ctx, url)
			if err != nil {
				return "", fail(err)
			}
			path := filepath.Join(baseDir, pageFilenameWithTemplate(nameInfo, template, idx, url))
			if err := writeFileAtomic(path, raw); err != nil {
				return "", fail(err)
			}
			added = append(added, savedPair{Page: idx, Path: path})
			if onPageSaved != nil {
				onPageSaved()
			}
		}
		// 选中页码全部不可用（越界 / 空 URL）→ 报错而非写空记录。
		if pages != nil && len(added) == 0 {
			return "", newItemError(&title, fmt.Errorf("作品 %d 选中的页码没有可下载的原图", artworkID))
		}
	}

	// ugoira 不合并（单文件，重下即覆盖）；普通作品与既有记录合并后整体回写。
	var savedPages []int64
	var savedPaths []string
	if data.IllustType == ugoiraType {
		savedPages = make([]int64, len(added))
		savedPaths = make([]string, len(added))
		for i, pair := range added {
			savedPages[i] = int64(pair.Page)
			savedPaths[i] = pair.Path
		}
	} else {
		savedPages, savedPaths = mergeSaved(existing, added)
	}

	userName := data.UserName
	if err := db.InsertIllustration(ctx, &store.IllustrationInsert{
		ArtworkID:  artworkID,
		Title:      title,
		AuthorID:   data.UserID,
		AuthorName: &userName,
		IllustType: data.IllustType,
		PageCount:  data.PageCount,
		SavedPaths: marshalStringArray(savedPaths),
		SavedPages: marshalInt64Array(savedPages),
		CapturedAt: store.NowISO(),
		Status:     "ok",
	}); err != nil {
		return "", fail(err)
	}
	slog.Info("插画已保存", "artwork_id", artworkID, "files", len(savedPaths))
	return title, nil
}

// containsInt 报告切片是否包含值（选中页数量很小，线性扫描即可）。
func containsInt(values []int, want int) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// sortPairs 按页码升序排序（稳定排序保持同页顺序）。
func sortPairs(pairs []savedPair) {
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].Page < pairs[j].Page })
}
