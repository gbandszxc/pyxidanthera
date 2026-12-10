// 译文本地导出与只读诊断：单篇 txt / md / epub 渲染、文件名决策、Job 产物读取。
//
// 行为以 Rust `translation/service.rs` 的「译文本地导出」与「诊断 / 测试辅助」
// 两节为规格：只接受 `manifest.state = Completed` 且 `result.status = Complete`
// 的 v2 Job（v1 旧缓存不支持导出）；导出不联网，EPUB 内图片标记全部渲染为
// 占位块、封面为占位封面；语言后缀与文件名词干完全按 Rust 规则。
package translation

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/epub"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// readExportableJob 找最新可导出的已完成 Job：manifest `Completed` 且 result
// `Complete`，并要求 `source/source.json` 在盘（缺失按损坏跳过）；无可导出
// 返回 ok=false。
func readExportableJob(appPaths paths.Paths, novelID int64) (contract.TranslationResult, translate.SourceDoc, bool) {
	summaries, err := agent.ListJobs(appPaths, novelID)
	if err != nil {
		return contract.TranslationResult{}, translate.SourceDoc{}, false
	}
	for _, summary := range summaries {
		if summary.Corrupt || summary.PendingDelete {
			continue
		}
		manifest, ok := ReadManifestAt(summary.Path)
		if !ok || manifest.State != agent.JobStateCompleted {
			continue
		}
		io, ok := JobStoreFor(appPaths, manifest)
		if !ok {
			continue
		}
		artifacts := translate.NewJobArtifacts(io)
		result, found, err := artifacts.ReadResult()
		if err != nil || !found {
			continue
		}
		if result.Status != contract.PublishStatusComplete {
			continue
		}
		source, found, err := artifacts.ReadSource()
		if err != nil || !found {
			continue
		}
		return result, source, true
	}
	return contract.TranslationResult{}, translate.SourceDoc{}, false
}

// exportTranslationBlocking 是 ExportTranslation 的阻塞实现（调用方已在阻塞
// 线程，或绑定层同步等待）。exts 为已归一化的小写扩展名（txt / md / epub），
// 顺序跟随调用方。
func exportTranslationBlocking(
	appPaths paths.Paths,
	settings *config.Settings,
	novelID int64,
	exts []string,
	naming *TranslationExportNaming,
) ([]string, error) {
	result, source, ok := readExportableJob(appPaths, novelID)
	if !ok {
		return nil, errors.New("该小说暂无已完成的译文，无法导出")
	}
	suffix := translate.TranslationFilenameSuffix(result.TargetLanguage)
	targetDir := filepath.Join(paths.AnchorOutputDir(settings.OutputDir, appPaths.DataDir), "novel")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, fmt.Errorf("写入译文文件失败：%v", err)
	}
	written := make([]string, 0, len(exts))
	for _, ext := range exts {
		name := exportFilename(novelID, settings, naming, ext, suffix)
		filePath := filepath.Join(targetDir, name)
		if ext == "epub" {
			book := translationEpubBook(novelID, naming, &result, &source)
			if err := book.WriteFile(filePath); err != nil {
				return nil, fmt.Errorf("写入译文 EPUB 失败：%v", err)
			}
		} else {
			var content string
			if ext == "md" {
				content = translate.RenderMarkdown(&source, result.Pages)
			} else {
				content = translate.RenderTxt(&source, result.Pages)
			}
			if err := writeExportFileAtomic(filePath, []byte(content)); err != nil {
				return nil, fmt.Errorf("写入译文文件失败：%v", err)
			}
		}
		written = append(written, filePath)
	}
	return written, nil
}

// noEmbedImages 是译文导出的统一图片解析器：译文导出不联网，全部图片标记
// 渲染为占位块。
func noEmbedImages(string) (string, bool) { return "", false }

// translationEpubBook 是单篇译文的 EPUB 书稿：正文走标记保留投影
// （translate.RenderMarkup）+ epub 渲染器，封面为占位封面（标题 / 作者取本地
// 命名信息，缺失用小说 id 兜底）。
func translationEpubBook(
	novelID int64,
	naming *TranslationExportNaming,
	result *contract.TranslationResult,
	source *translate.SourceDoc,
) *epub.Book {
	title, author := "", ""
	if naming != nil {
		title = naming.Meta.Title
		author = naming.Meta.UserName
	}
	displayTitle := title
	if displayTitle == "" {
		displayTitle = strconv.FormatInt(novelID, 10)
	}
	body := translate.RenderMarkup(source, result.Pages)
	return &epub.Book{
		Title:    displayTitle,
		Author:   author,
		Language: result.TargetLanguage,
		UUID:     newBookUUID(),
		Chapters: []epub.Chapter{{
			Title:     displayTitle,
			XHTMLBody: epub.RenderXHTMLBody(body, noEmbedImages),
		}},
		PlaceholderCover: &epub.PlaceholderCoverSpec{
			Title:  displayTitle,
			Author: author,
			SeedID: novelID,
		},
	}
}

// exportFilename 决定译文文件名：`novels` 表完整行 → 模板命名（SeriesOrder
// 非空用系列模板）；仅标题 → 现行命名；无本地信息 → 空标题兜底（净化后只剩
// id）。扩展名前插入 `_{suffix}` 语言后缀。
func exportFilename(
	novelID int64,
	settings *config.Settings,
	naming *TranslationExportNaming,
	ext string,
	suffix string,
) string {
	var meta filename.ExportMeta
	template := ""
	switch {
	case naming != nil && naming.Templated:
		meta = naming.Meta
		if meta.SeriesOrder != nil {
			template = settings.NovelSeriesFilenameTemplate
		} else {
			template = settings.NovelFilenameTemplate
		}
	case naming != nil:
		meta = naming.Meta
	default:
		meta = filename.ExportMeta{NovelID: novelID, PageCount: 1}
	}
	return filename.MakeTranslationFilename(meta, ext, template, suffix)
}

// writeExportFileAtomic 以「同目录临时文件 + rename」写导出文件，避免进程中断
// 留下半截产物；目标目录必须已存在。
func writeExportFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".pixiv-tool-export-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// newBookUUID 生成 RFC 4122 v4 UUID 字符串（Rust `uuid::Uuid::new_v4`）。
//
// 不引入第三方 uuid 依赖：16 字节系统随机数按规范设置版本 / 变体位。
func newBookUUID() string {
	var b [16]byte
	// crypto/rand.Read 永不返回错误且总是填满（Go 文档保证）。
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ----------------------------------------------------------------------
// 只读诊断（服务层与集成测试用）
// ----------------------------------------------------------------------

// ReadJobResult 读取任意 Job 的阅读器结果；Job 目录不可用或产物损坏返回
// ok=false。
func ReadJobResult(appPaths paths.Paths, manifest *agent.Manifest) (contract.TranslationResult, bool) {
	io, ok := JobStoreFor(appPaths, manifest)
	if !ok {
		return contract.TranslationResult{}, false
	}
	result, found, err := translate.NewJobArtifacts(io).ReadResult()
	if err != nil || !found {
		return contract.TranslationResult{}, false
	}
	return result, true
}

// readJobResult 是服务层读取阅读器结果的包内入口（与 ReadJobResult 同义）。
func readJobResult(appPaths paths.Paths, manifest *agent.Manifest) (contract.TranslationResult, bool) {
	return ReadJobResult(appPaths, manifest)
}

// ReadMergeReport 读取 Job 的合并报告（诊断用）。
func ReadMergeReport(appPaths paths.Paths, manifest *agent.Manifest) (translate.MergeReport, bool) {
	io, ok := JobStoreFor(appPaths, manifest)
	if !ok {
		return translate.MergeReport{}, false
	}
	report, found, err := translate.NewJobArtifacts(io).ReadMergeReport()
	if err != nil || !found {
		return translate.MergeReport{}, false
	}
	return report, true
}

// ReadJobArtifacts 读取 Job 的块 / 草稿 / 审查（测试断言用）；块清单不可读时
// ok=false，单块读取失败则跳过该块（与 Rust `filter_map` 一致）。
func ReadJobArtifacts(
	appPaths paths.Paths,
	manifest *agent.Manifest,
) (chunks []translate.Chunk, drafts []translate.Draft, reviews []translate.Review, ok bool) {
	io, ok := JobStoreFor(appPaths, manifest)
	if !ok {
		return nil, nil, nil, false
	}
	artifacts := translate.NewJobArtifacts(io)
	ids, err := artifacts.ListChunks()
	if err != nil {
		return nil, nil, nil, false
	}
	for _, id := range ids {
		chunk, found, err := artifacts.ReadChunk(id)
		if err != nil || !found {
			continue
		}
		chunks = append(chunks, chunk)
	}
	for _, chunk := range chunks {
		if draft, found, err := artifacts.ReadDraft(chunk.ID); err == nil && found {
			drafts = append(drafts, draft)
		}
		if review, found, err := artifacts.ReadReview(chunk.ID); err == nil && found {
			reviews = append(reviews, review)
		}
	}
	return chunks, drafts, reviews, true
}

// RenderJobMarkdown 渲染合并稿（测试与发布共用）：先按块顺序合并译文，再走
// Markdown 投影。
func RenderJobMarkdown(source *translate.SourceDoc, chunks []translate.Chunk, drafts []translate.Draft) string {
	pages := translate.MergePages(chunks, drafts)
	return translate.RenderMarkdown(source, pages)
}

// LegacyPages 读取最新 v1 缓存的页译文（只读兼容，测试用）；没有可读缓存时
// found=false，读取错误原样返回。
func LegacyPages(appPaths paths.Paths, novelID int64) (map[uint64][]translate.LegacyLine, bool, error) {
	book, found, err := translate.ReadLatestBook(appPaths.DataDir, novelID)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	return book.Pages, true, nil
}

// IsCacheInvalid 判断错误是否为缓存失效（供命令层映射提示）。
//
// 判定字符串与 Rust `is_cache_invalid` 逐字一致：世代不一致、Job 已标记删除、
// Job 目录不存在、缓存已清理。
func IsCacheInvalid(message string) bool {
	return strings.Contains(message, "缓存世代不一致") ||
		strings.Contains(message, "Job 已被标记删除") ||
		strings.Contains(message, "Job 目录不存在") ||
		strings.Contains(message, "缓存已清理")
}
