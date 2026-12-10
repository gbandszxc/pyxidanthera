// 系列译文整包导出（ADR 0054）：联网取系列目录 → 校验全系列每话均有同语言
// 已完成译文 → 按格式各拼接为一个整包文件写入 `novel/`。
//
// 行为以 Rust `translation/service.rs` 的「系列译文整包导出」一节为规格：
//   - 目录由 `get_novel_series` 游标循环聚合，contentOrder 升序、容忍跳号；
//   - 语言基准 = contentOrder 最小话的最新可用译文 Job 的目标语言；
//   - 任一话缺失 / 语言不一致返回结构化「系列译文不完整」载荷（可恢复），
//     磁盘失败走错误通道；
//   - 整包文件名词干走 `novel_series_filename_template`，渲染为空回落
//     `{sanitize(系列标题)}_{sid}`。
package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/gbandszxc/pyxidanthera/internal/browse"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/epub"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// SeriesChapterInput 是系列目录中的一话（联网聚合结果，blocking 层纯消费的
// 纯数据）。
type SeriesChapterInput struct {
	// NovelID 是该话的 novel id（本地 Job 检索键）。
	NovelID int64
	// Order 是 contentOrder（升序、容忍跳号；渲染「第 N 话」用）。
	Order int64
	// Title 是该话标题。
	Title string
}

// SeriesExportCatalog 是联网聚合出的系列目录（标题 / 作者 + 全部话列表）。
type SeriesExportCatalog struct {
	// SeriesID 是系列 ID（占位封面种子与文件名兜底）。
	SeriesID int64
	// Title 是系列标题。
	Title string
	// Author 是作者名。
	Author string
	// AuthorID 是作者 ID。
	AuthorID int64
	// Total 是系列总话数（模板 `{order}` 零填充宽度依据）。
	Total int64
	// Chapters 是 contentOrder 升序（容忍跳号）的话列表。
	Chapters []SeriesChapterInput
}

// SeriesExportOutcomeKind 区分系列导出的两种成功通道结果。
type SeriesExportOutcomeKind int

const (
	// SeriesExportWritten 表示全部格式已落盘，Paths 有效。
	SeriesExportWritten SeriesExportOutcomeKind = iota
	// SeriesExportIncomplete 表示全系列译文不完整，Message 为中文说明。
	SeriesExportIncomplete
)

// SeriesExportOutcome 是系列译文导出结果：成功路径数组；校验失败为结构化
// `translation_incomplete` 载荷的中文 message（命令层包 `{error:{...}}`）。
type SeriesExportOutcome struct {
	// Kind 区分已写出与不完整两种结果。
	Kind SeriesExportOutcomeKind
	// Paths 是已写出的绝对路径（Kind = Written 时有效）。
	Paths []string
	// Message 是「系列译文不完整」的中文说明（Kind = Incomplete 时有效）。
	Message string
}

// seriesExportFailureKind 区分 blocking 层的失败类型。
type seriesExportFailureKind int

const (
	// seriesExportFailureIncomplete 是校验失败（可恢复、走 Ok 通道）。
	seriesExportFailureIncomplete seriesExportFailureKind = iota
	// seriesExportFailureIO 是磁盘失败（走 Err 通道）。
	seriesExportFailureIO
)

// seriesExportFailure 是 blocking 层内部失败分类：校验失败与 IO 失败。
type seriesExportFailure struct {
	kind    seriesExportFailureKind
	message string
}

// Error 实现 error 接口（IO 通道使用；文案与 Rust Display 一致）。
func (f *seriesExportFailure) Error() string { return f.message }

// ExportSeries 是系列译文整包导出：联网取系列目录（游标循环、contentOrder
// 升序），以 contentOrder 最小话的最新可用译文 Job 目标语言为基准，要求全系列
// 每话都存在该语言 Completed+Complete 的 Job（readExportableJob 口径）；任一话
// 缺失或语言不一致返回 SeriesExportIncomplete。校验通过后正文 / 译文全部读本地
// Job 产物（不逐话联网），按格式各拼接为一个整包文件写入 `novel/`。
func (s *TranslationService) ExportSeries(
	ctx context.Context,
	api *browse.API,
	seriesID int64,
	formats []string,
) (SeriesExportOutcome, error) {
	exts := normalizeExportFormats(formats)
	if len(exts) == 0 {
		return SeriesExportOutcome{}, errors.New("未选择有效的导出格式")
	}
	catalog, err := fetchSeriesCatalog(ctx, api, seriesID)
	if err != nil {
		return SeriesExportOutcome{}, err
	}
	settings := s.settingsSnapshot()
	outcome, failure := exportSeriesBlocking(s.pathsRef(), &settings, catalog, exts)
	if failure != nil {
		if failure.kind == seriesExportFailureIncomplete {
			return SeriesExportOutcome{Kind: SeriesExportIncomplete, Message: failure.message}, nil
		}
		return SeriesExportOutcome{}, fmt.Errorf("%s", failure.message)
	}
	return SeriesExportOutcome{Kind: SeriesExportWritten, Paths: outcome}, nil
}

// fetchSeriesCatalog 联网聚合系列全目录：`NovelSeries` 游标循环（next_last_order
// 到底为 null），条目按 contentOrder 升序、容忍跳号。目录为空视为错误。
func fetchSeriesCatalog(ctx context.Context, api *browse.API, seriesID int64) (*SeriesExportCatalog, error) {
	if api == nil {
		return nil, fmt.Errorf("获取系列目录失败：浏览服务尚未装配")
	}
	title, author := "", ""
	var authorID, total int64
	chapters := make([]SeriesChapterInput, 0, 8)
	var lastOrder *int64
	for {
		raw, err := api.NovelSeries(ctx, seriesID, lastOrder)
		if err != nil {
			return nil, fmt.Errorf("获取系列目录失败：%v", err)
		}
		var detail browse.BrowseSeriesDetail
		if err := json.Unmarshal(raw, &detail); err != nil {
			return nil, fmt.Errorf("获取系列目录失败：%v", err)
		}
		if title == "" && author == "" && total == 0 {
			title = detail.Title
			author = detail.UserName
			authorID = detail.UserID
			total = detail.Total
		}
		for _, item := range detail.Contents {
			// series_order 的缺失兜底已在解析层按 1-based 遍历序补齐（与 Rust
			// `unwrap_or((chapters.len() + 1) as i64)` 同口径），这里原样消费。
			chapters = append(chapters, SeriesChapterInput{
				NovelID: item.ID,
				Order:   item.SeriesOrder,
				Title:   item.Title,
			})
		}
		next := detail.NextLastOrder
		// 到底 / 非法（null、非正数、与上一批相同防死循环）→ 结束游标循环。
		if next == nil || *next <= 0 {
			break
		}
		if lastOrder != nil && *lastOrder == *next {
			break
		}
		value := *next
		lastOrder = &value
	}
	sort.SliceStable(chapters, func(i, j int) bool { return chapters[i].Order < chapters[j].Order })
	if len(chapters) == 0 {
		return nil, errors.New("系列目录为空，无法导出")
	}
	return &SeriesExportCatalog{
		SeriesID: seriesID,
		Title:    title,
		Author:   author,
		AuthorID: authorID,
		Total:    total,
		Chapters: chapters,
	}, nil
}

// seriesEntry 是一话的已校验产物（目录项 + 阅读器结果 + 原文映射）。
type seriesEntry struct {
	chapter SeriesChapterInput
	result  contract.TranslationResult
	source  translate.SourceDoc
}

// exportSeriesBlocking 是 ExportSeries 的阻塞实现：校验失败返回
// seriesExportFailureIncomplete（async 层转结构化载荷），磁盘失败返回
// seriesExportFailureIO（Err 通道）。
func exportSeriesBlocking(
	appPaths paths.Paths,
	settings *config.Settings,
	catalog *SeriesExportCatalog,
	exts []string,
) ([]string, *seriesExportFailure) {
	if catalog == nil || len(catalog.Chapters) == 0 {
		return nil, &seriesExportFailure{
			kind:    seriesExportFailureIncomplete,
			message: "系列目录为空，无法导出",
		}
	}
	// 语言基准：contentOrder 最小话的最新可用译文 Job 的目标语言。
	first := catalog.Chapters[0]
	firstResult, _, ok := readExportableJob(appPaths, first.NovelID)
	if !ok {
		return nil, &seriesExportFailure{
			kind: seriesExportFailureIncomplete,
			message: fmt.Sprintf(
				"系列译文不完整：第 %d 话《%s》暂无已完成的译文",
				first.Order, first.Title,
			),
		}
	}
	baseline := firstResult.TargetLanguage

	// 逐话校验并读入本地 Job 产物（任一话缺失 / 语言不一致 → 整体失败）。
	entries := make([]seriesEntry, 0, len(catalog.Chapters))
	for _, chapter := range catalog.Chapters {
		result, source, ok := readExportableJob(appPaths, chapter.NovelID)
		if !ok {
			return nil, &seriesExportFailure{
				kind: seriesExportFailureIncomplete,
				message: fmt.Sprintf(
					"系列译文不完整：第 %d 话《%s》缺少已完成的译文",
					chapter.Order, chapter.Title,
				),
			}
		}
		if result.TargetLanguage != baseline {
			return nil, &seriesExportFailure{
				kind: seriesExportFailureIncomplete,
				message: fmt.Sprintf(
					"系列译文不完整：第 %d 话《%s》的目标语言（%s）与系列基准语言（%s）不一致",
					chapter.Order, chapter.Title, result.TargetLanguage, baseline,
				),
			}
		}
		entries = append(entries, seriesEntry{chapter: chapter, result: result, source: source})
	}

	suffix := translate.TranslationFilenameSuffix(baseline)
	stem := seriesExportStem(settings, catalog)
	targetDir := filepath.Join(paths.AnchorOutputDir(settings.OutputDir, appPaths.DataDir), "novel")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, &seriesExportFailure{
			kind:    seriesExportFailureIO,
			message: fmt.Sprintf("创建输出目录失败：%v", err),
		}
	}
	written := make([]string, 0, len(exts))
	for _, ext := range exts {
		filePath := filepath.Join(targetDir, fmt.Sprintf("%s_%s.%s", stem, suffix, ext))
		content, failure := seriesExportContent(catalog, entries, ext, baseline)
		if failure != nil {
			return nil, failure
		}
		if err := writeExportFileAtomic(filePath, content); err != nil {
			return nil, &seriesExportFailure{
				kind:    seriesExportFailureIO,
				message: fmt.Sprintf("写入译文文件失败：%v", err),
			}
		}
		written = append(written, filePath)
	}
	return written, nil
}

// seriesExportContent 渲染系列整包内容：
//   - txt：每话「第 N 话 标题」分隔行 + 纯文本渲染；
//   - md：`# 系列标题` + 目录列表 + 每话 `## 第N话 标题` + Markdown 渲染；
//   - epub：EPUB 组装字节（每话一个章节，nav 目录即话列表，占位封面）。
func seriesExportContent(
	catalog *SeriesExportCatalog,
	entries []seriesEntry,
	ext string,
	language string,
) ([]byte, *seriesExportFailure) {
	switch ext {
	case "md":
		var builder []byte
		builder = fmt.Appendf(builder, "# %s\n\n", catalog.Title)
		for _, entry := range entries {
			builder = fmt.Appendf(builder, "- 第%d话 %s\n", entry.chapter.Order, entry.chapter.Title)
		}
		for _, entry := range entries {
			builder = fmt.Appendf(builder, "\n## 第%d话 %s\n\n%s",
				entry.chapter.Order,
				entry.chapter.Title,
				translate.RenderMarkdown(&entry.source, entry.result.Pages),
			)
		}
		return builder, nil
	case "epub":
		chapters := make([]epub.Chapter, 0, len(entries))
		for _, entry := range entries {
			chapters = append(chapters, epub.Chapter{
				Title: fmt.Sprintf("第%d话 %s", entry.chapter.Order, entry.chapter.Title),
				XHTMLBody: epub.RenderXHTMLBody(
					translate.RenderMarkup(&entry.source, entry.result.Pages),
					noEmbedImages,
				),
			})
		}
		displayTitle := catalog.Title
		if displayTitle == "" {
			displayTitle = fmt.Sprint(catalog.SeriesID)
		}
		book := &epub.Book{
			Title:    displayTitle,
			Author:   catalog.Author,
			Language: language,
			UUID:     newBookUUID(),
			Chapters: chapters,
			PlaceholderCover: &epub.PlaceholderCoverSpec{
				Title:  displayTitle,
				Author: catalog.Author,
				SeedID: catalog.SeriesID,
			},
		}
		data, err := book.Bytes()
		if err != nil {
			return nil, &seriesExportFailure{
				kind:    seriesExportFailureIO,
				message: fmt.Sprintf("组装系列译文 EPUB 失败：%v", err),
			}
		}
		return data, nil
	default:
		parts := make([][]byte, 0, len(entries))
		for _, entry := range entries {
			parts = append(parts, fmt.Appendf(nil, "第%d话 %s\n\n%s",
				entry.chapter.Order,
				entry.chapter.Title,
				translate.RenderTxt(&entry.source, entry.result.Pages),
			))
		}
		return joinSeriesParts(parts), nil
	}
}

// joinSeriesParts 以空行连接各话正文（Rust `parts.join("\n\n")`）。
func joinSeriesParts(parts [][]byte) []byte {
	var total int
	for _, part := range parts {
		total += len(part) + 2
	}
	total -= 2
	if total < 0 {
		total = 0
	}
	out := make([]byte, 0, total)
	for index, part := range parts {
		if index > 0 {
			out = append(out, '\n', '\n')
		}
		out = append(out, part...)
	}
	return out
}

// seriesExportStem 生成系列整包文件名词干：`novel_series_filename_template`
// 渲染（`{order}` 无值按空值吸收规则删除并吸收分隔符）；渲染为空回落
// `sanitize(系列标题)_{sid}`。
func seriesExportStem(settings *config.Settings, catalog *SeriesExportCatalog) string {
	info := filename.NovelNameInfo{
		UserName:    catalog.Author,
		UserID:      catalog.AuthorID,
		Title:       catalog.Title,
		ID:          catalog.SeriesID,
		SeriesID:    &catalog.SeriesID,
		SeriesOrder: nil,
		PageCount:   catalog.Total,
	}
	if settings != nil {
		if stem, ok := filename.RenderNovel(info, settings.NovelSeriesFilenameTemplate); ok {
			return stem
		}
	}
	return fmt.Sprintf("%s_%d", filename.SanitizeFilename(catalog.Title), catalog.SeriesID)
}
