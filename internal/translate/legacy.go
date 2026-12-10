// v1 单页两轮翻译的只读兼容层。
//
// 旧缓存（`<data_dir>/translations/<novel_id>/<hash>.json`）只作为只读回退：
//   - 不参与 v2 的审查 / 发布判定，绝不冒充「新流程已审结果」；
//   - 统一投影为 PublishStatusPartial，由阅读器自行标注「未审查」；
//   - 由现有 `clear_cache("translation")` 一起清除，v2 不引用其中任何文件。
//
// 本文件只做路径发现、反序列化与投影，不复制 v1 的两轮翻译流程；写入方早已
// 停止存在，因此不提供任何写入能力。
//
// 兼容性要点（用户现有数据，读取必须容错）：
//   - v1 文件是**无信封**的裸 JSON：`{"bible":{"style","terms"},"pages":{"<页号>":[…]}}`；
//   - 旧版 `pages` 键与 `line` 是 usize，这里按 uint64 读取后再按 uint32 投影
//     （超出范围的行 / 页跳过，与 Rust `u32::try_from(..).ok()?` 一致）；
//   - 损坏文件（JSON 错误、字段缺失、未知成员、页号 / 行号非法）不阻塞读取：
//     继续尝试更旧的文件，与 Rust `read_latest_book` 的 `continue` 一致。
package translate

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
)

// LegacyTerm 是 v1 设定集中的术语。
type LegacyTerm = contract.Term

// LegacyStoryBible 是 v1 设定集（风格 + 锁定术语）。
type LegacyStoryBible = contract.StoryBible

// LegacyTranslatedLine 是 v1 单行译文的别名，对应 Rust 侧的
// `pub use translation_legacy::TranslatedLine as LegacyTranslatedLine`。
type LegacyTranslatedLine = LegacyLine

// LegacyLine 是 v1 旧缓存里的一行译文（落盘为 `{"line":<整数>,"text":"…"}`）。
type LegacyLine struct {
	// Line 是页内行号；超出 uint32 的值在投影时跳过。
	Line uint64 `json:"line"`
	// Text 是译文正文。
	Text string `json:"text"`
}

// TranslationBook 是 v1 旧缓存的只读模型，字段与落盘 JSON 逐字一致。
//
// 与 Rust `translation_legacy::TranslationBook` 的唯一差别：键 / 行号用 uint64
// 承接 usize（32 位平台写出的文件同样是其子集），投影时再按 uint32 收窄。
type TranslationBook struct {
	// Bible 是 v1 设定集。
	Bible LegacyStoryBible `json:"bible"`
	// Pages 是页号 → 行译文。
	Pages map[uint64][]LegacyLine `json:"pages"`
}

// legacyDirectory 返回某本小说的 v1 缓存目录：`<data_dir>/translations/<novel_id>`。
func legacyDirectory(dataDir string, novelID int64) string {
	return filepath.Join(dataDir, "translations", fmt.Sprintf("%d", novelID))
}

// BookFiles 扫描某本小说的 v1 缓存目录，返回文件路径（按修改时间倒序，最新在前）。
//
// 旧版文件名是 NovelInput 的 SHA-256，只有命令层同时拿到原文才能精确命中，
// 因此这里只做目录扫描，不解析文件名语义；目录不可读、条目无法 stat 或后缀
// 不是 `.json` 时跳过——旧缓存不存在是正常情况，不是错误。
func BookFiles(dataDir string, novelID int64) []string {
	dir := legacyDirectory(dataDir, novelID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type datedFile struct {
		modified time.Time
		path     string
	}
	files := make([]datedFile, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		// 与 Rust `path.extension() == Some("json")` 一致：名字必须以 `.json` 结尾，
		// 且不能只有扩展名本身（隐藏文件 `.json` 没有扩展名）。
		if name == ".json" || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		// os.Stat 跟随符号链接，与 Rust `path.is_file()` 一致；stat 失败的文件仍按
		// UNIX_EPOCH 参与排序（Rust 的 unwrap_or），读取阶段再被跳过。
		modified := time.Unix(0, 0)
		if info, err := os.Stat(path); err == nil {
			if info.IsDir() {
				continue
			}
			modified = info.ModTime()
		} else if entry.IsDir() {
			continue
		}
		files = append(files, datedFile{modified: modified, path: path})
	}
	// 排序键与 Rust 相同（修改时间倒序）；同一时刻按路径定序，保证结果稳定。
	sort.SliceStable(files, func(i, j int) bool {
		if !files[i].modified.Equal(files[j].modified) {
			return files[i].modified.After(files[j].modified)
		}
		return files[i].path < files[j].path
	})
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.path)
	}
	return paths
}

// ReadLatestBook 读取最新的可读 v1 缓存；目录不存在或没有可读记录时返回
// found=false 且 err=nil。
//
// 损坏文件（JSON 错误、形状不符）与读取失败的单个文件都按「跳过并继续尝试更旧
// 文件」处理（与 Rust `read_latest_book` 的 `continue` 一致），因此单个半截写入
// 或被杀软占用的文件不会让用户的旧译文整体消失；error 返回值保留给调用点相同的
// `?` 语义，本函数当前恒为 nil。
func ReadLatestBook(dataDir string, novelID int64) (TranslationBook, bool, error) {
	for _, path := range BookFiles(dataDir, novelID) {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if book, ok := decodeLegacyBook(raw); ok {
			return book, true, nil
		}
	}
	return TranslationBook{}, false, nil
}

// decodeLegacyBook 按 Rust serde 语义反序列化 v1 缓存；形状不符返回 ok=false。
//
// 兼容规则逐条对齐 Rust 定义：
//   - `TranslationBook` 未加 `deny_unknown_fields`：顶层多余键忽略；
//   - `bible` / `pages` 及嵌套的 `StoryBible` / `Term` / `TranslatedLine` 都是
//     必填字段且内层拒绝未知成员（`#[serde(deny_unknown_fields)]`）；
//   - 非 Option 字段为 null、数组写成 null 都算损坏。
func decodeLegacyBook(raw []byte) (TranslationBook, bool) {
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(raw, &members); err != nil || members == nil {
		return TranslationBook{}, false
	}
	rawBible, ok := members["bible"]
	if !ok {
		return TranslationBook{}, false
	}
	rawPages, ok := members["pages"]
	if !ok {
		return TranslationBook{}, false
	}
	var bible LegacyStoryBible
	if !decodeLegacyValue(rawBible, &bible) {
		return TranslationBook{}, false
	}
	pages := map[uint64][]LegacyLine{}
	if !decodeLegacyValue(rawPages, &pages) {
		return TranslationBook{}, false
	}
	return TranslationBook{Bible: bible, Pages: pages}, true
}

// decodeLegacyValue 先按 serde 必填语义校验形状，再严格反序列化（拒绝未知成员）。
func decodeLegacyValue[T any](raw jsontext.Value, target *T) bool {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if err := verifyArtifactValue(decoder, reflect.TypeFor[T]()); err != nil {
		return false
	}
	if _, err := decoder.ReadToken(); err == nil {
		// 校验只消费了一个值，之后必须正好到达输入末尾。
		return false
	}
	return jsonv2.Unmarshal(raw, target, jsonv2.RejectUnknownMembers(true)) == nil
}

// ToContractBook 把 v1 旧缓存投影为 IPC 契约类型（`novel_translation_get` 的返回）。
//
// 页号 / 行号超出 uint32 的条目跳过，规则与 ToPartialResult 一致；bible 原样携带。
func (b TranslationBook) ToContractBook() contract.TranslationBook {
	maxUint32 := uint64(^uint32(0))
	pages := make(map[uint32][]contract.TranslatedLine, len(b.Pages))
	for rawPage, rawLines := range b.Pages {
		if rawPage > maxUint32 {
			continue
		}
		lines := make([]contract.TranslatedLine, 0, len(rawLines))
		for _, rawLine := range rawLines {
			if rawLine.Line > maxUint32 {
				continue
			}
			lines = append(lines, contract.TranslatedLine{Line: uint32(rawLine.Line), Text: rawLine.Text})
		}
		pages[uint32(rawPage)] = lines
	}
	bible := contract.StoryBible{Style: b.Bible.Style, Terms: b.Bible.Terms}
	if bible.Terms == nil {
		bible.Terms = []contract.Term{}
	}
	return contract.TranslationBook{Bible: bible, Pages: pages}
}

// ToPartialResult 把 v1 缓存投影为阅读器结果；空记录返回 ok=false。
//
// 投影结果恒为 PublishStatusPartial：v1 没有审查 / 整体复核概念，不能冒充
// 「新流程已审结果」。页号 / 行号超出 uint32 或为空的行按 Rust 语义跳过。
func ToPartialResult(novelID int64, targetLanguage string, book TranslationBook) (TranslationResult, bool) {
	if len(book.Pages) == 0 {
		return TranslationResult{}, false
	}
	maxUint32 := uint64(^uint32(0))
	pages := make(map[uint32][]TranslatedLine, len(book.Pages))
	for rawPage, rawLines := range book.Pages {
		if rawPage > maxUint32 {
			continue
		}
		lines := make([]TranslatedLine, 0, len(rawLines))
		for _, rawLine := range rawLines {
			if rawLine.Line > maxUint32 {
				continue
			}
			lines = append(lines, TranslatedLine{Line: uint32(rawLine.Line), Text: rawLine.Text})
		}
		pages[uint32(rawPage)] = lines
	}
	return TranslationResult{
		NovelID:        novelID,
		JobID:          "",
		TargetLanguage: targetLanguage,
		Pages:          pages,
		Status:         PublishStatusPartial,
		Unresolved:     0,
	}, true
}
