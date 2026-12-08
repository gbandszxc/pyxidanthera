// Package filename 实现 pixiv 下载与导出文件的命名：模板占位符解析、校验、
// 渲染，Windows 非法字符净化，以及 txt / md / epub 导出文件名决策。
// 全部为纯函数，无 IO；调用方负责落盘与目录布局。
//
// 模板由「字面段 + {占位符}」组成，占位符白名单按用途划分：
//   - 插画：{user} {uid} {title} {pid} {page} {page1}
//   - 小说 / 系列：{user} {uid} {title} {nid} {order} {sid}
//
// 渲染顺序：扫描 token → 动图删除 {page} / {page1} 及紧邻前导分隔符 → 填充值
// （值为空的占位符连同其前导分隔符一起删除）→ 整体净化 → 空结果返回 ok=false。
// 默认模板与现行命名逐字节一致；未校验的模板渲染不会 panic：未配对花括号按
// 字面处理，白名单外 {xxx} 原样保留后再统一净化。
package filename

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 各类默认模板；与现行命名函数逐字节一致。
const (
	// IllustFilenameTemplateDefault 是插画（多页）默认模板。
	IllustFilenameTemplateDefault = "{title}_{pid}_p{page}"
	// NovelFilenameTemplateDefault 是小说单篇默认模板。
	NovelFilenameTemplateDefault = "{title}_{nid}"
	// NovelSeriesFilenameTemplateDefault 是系列各话默认模板。
	NovelSeriesFilenameTemplateDefault = "{order}_{title}"
)

// ugoiraSuffix 对齐现行 ugoira 命名（{词干}_ugoira.gif）；本包只产出不含
// .gif 的词干，扩展名由调用方拼接。
const ugoiraSuffix = "_ugoira"

// TemplateKind 决定占位符白名单与必含项。
type TemplateKind int

const (
	// KindIllust 插画（多页）：必须含 {page} 或 {page1}，避免多页同名覆盖。
	KindIllust TemplateKind = iota
	// KindNovel 小说单篇。
	KindNovel
	// KindNovelSeries 系列各话：必须含 {order}，避免各话同名覆盖。
	KindNovelSeries
)

func (k TemplateKind) label() string {
	switch k {
	case KindIllust:
		return "插画"
	case KindNovel:
		return "小说"
	case KindNovelSeries:
		return "小说系列"
	default:
		return "小说"
	}
}

// placeholder 是全局已知的占位符；能否用于某用途由 allowedFor 决定。
type placeholder int

const (
	phUser placeholder = iota
	phUID
	phTitle
	phPid
	phPage
	phPage1
	phNid
	phOrder
	phSid
)

func placeholderFromName(name string) (placeholder, bool) {
	switch name {
	case "user":
		return phUser, true
	case "uid":
		return phUID, true
	case "title":
		return phTitle, true
	case "pid":
		return phPid, true
	case "page":
		return phPage, true
	case "page1":
		return phPage1, true
	case "nid":
		return phNid, true
	case "order":
		return phOrder, true
	case "sid":
		return phSid, true
	}
	return 0, false
}

func (p placeholder) allowedFor(kind TemplateKind) bool {
	switch kind {
	case KindIllust:
		switch p {
		case phUser, phUID, phTitle, phPid, phPage, phPage1:
			return true
		}
	case KindNovel, KindNovelSeries:
		switch p {
		case phUser, phUID, phTitle, phNid, phOrder, phSid:
			return true
		}
	}
	return false
}

// display 是错误提示里的写法（{xxx}）。
func (p placeholder) display() string {
	switch p {
	case phUser:
		return "{user}"
	case phUID:
		return "{uid}"
	case phTitle:
		return "{title}"
	case phPid:
		return "{pid}"
	case phPage:
		return "{page}"
	case phPage1:
		return "{page1}"
	case phNid:
		return "{nid}"
	case phOrder:
		return "{order}"
	case phSid:
		return "{sid}"
	default:
		return ""
	}
}

// allowedList 返回该用途可用占位符的空格分隔列表（用于错误文案）。
func allowedList(kind TemplateKind) string {
	names := []string{"{user}", "{uid}", "{title}"}
	if kind == KindIllust {
		names = append(names, "{pid}", "{page}", "{page1}")
	} else {
		names = append(names, "{nid}", "{order}", "{sid}")
	}
	return strings.Join(names, " ")
}

type tokenKind uint8

const (
	tokenLiteral tokenKind = iota
	tokenPlaceholder
	tokenUnknown
)

// token 是模板扫描结果。unknown 保留原始花括号内的名字，渲染时原样还原。
type token struct {
	kind tokenKind
	text string
	ph   placeholder
}

// scan 把模板拆为 token 序列；第二返回值表示花括号不配对（缺 } 或多出 }）。
// 渲染路径忽略该标记并按字面处理，校验路径拒绝。
func scan(template string) ([]token, bool) {
	var tokens []token
	var literal strings.Builder
	var name strings.Builder
	inBrace := false
	unpaired := false
	for _, c := range template {
		switch {
		case c == '{' && !inBrace:
			if literal.Len() > 0 {
				tokens = append(tokens, token{kind: tokenLiteral, text: literal.String()})
				literal.Reset()
			}
			inBrace = true
			name.Reset()
		case c == '}':
			if inBrace {
				if ph, ok := placeholderFromName(name.String()); ok {
					tokens = append(tokens, token{kind: tokenPlaceholder, ph: ph})
				} else {
					tokens = append(tokens, token{kind: tokenUnknown, text: name.String()})
				}
				inBrace = false
			} else {
				unpaired = true
				literal.WriteRune(c)
			}
		case inBrace:
			name.WriteRune(c)
		default:
			literal.WriteRune(c)
		}
	}
	if inBrace {
		// 缺右括号：整段回落为字面。
		unpaired = true
		literal.WriteString("{")
		literal.WriteString(name.String())
	}
	if literal.Len() > 0 {
		tokens = append(tokens, token{kind: tokenLiteral, text: literal.String()})
	}
	return tokens, unpaired
}

// ValidateTemplate 校验模板并返回可直接展示给用户的中文错误：
//   - 非空；长度 ≤ 200（Unicode 字符数）；
//   - 禁含 < > : " / \ | ? * 与 ASCII 控制字符（含 DEL）；
//   - { } 必须配对，{...} 内名字必须在对应用途的白名单内；
//   - 插画模板必须含 {page} 或 {page1}；系列模板必须含 {order}。
func ValidateTemplate(template string, kind TemplateKind) error {
	if template == "" {
		return errors.New("模板不能为空")
	}
	if n := utf8.RuneCountInString(template); n > 200 {
		return fmt.Errorf("模板长度 %d 超过上限 200 个字符", n)
	}
	for _, c := range template {
		switch c {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return fmt.Errorf("模板包含不允许的字符：%c", c)
		}
		if c <= 0x1f || c == 0x7f {
			return errors.New("模板包含不允许的控制字符")
		}
	}
	tokens, unpaired := scan(template)
	if unpaired {
		return errors.New("花括号不配对：请检查占位符的 { 与 } 是否成对")
	}
	allowed := allowedList(kind)
	present := make(map[placeholder]bool, 4)
	for _, t := range tokens {
		switch t.kind {
		case tokenUnknown:
			return fmt.Errorf("未知占位符：{%s}（%s模板可用：%s）", t.text, kind.label(), allowed)
		case tokenPlaceholder:
			if !t.ph.allowedFor(kind) {
				return fmt.Errorf("占位符 %s 不适用于%s模板（可用：%s）", t.ph.display(), kind.label(), allowed)
			}
			present[t.ph] = true
		}
	}
	switch kind {
	case KindIllust:
		if !present[phPage] && !present[phPage1] {
			return errors.New("插画模板必须包含 {page} 或 {page1}，避免多页文件同名覆盖")
		}
	case KindNovelSeries:
		if !present[phOrder] {
			return errors.New("系列模板必须包含 {order}，避免各话文件同名覆盖")
		}
	}
	return nil
}

// IllustNameInfo 是插画命名信息（RenderIllust 入参）。
type IllustNameInfo struct {
	// UserName 是作者名；空串时 {user} 回落 user_{uid}。
	UserName string
	// UserID 是作者 ID（{uid}）。
	UserID int64
	// Title 原样传入，渲染流程统一净化；净化后为空回退 {pid}。
	Title string
	// ID 是插画 ID（{pid}）。
	ID int64
}

// NovelNameInfo 是小说命名信息（RenderNovel 入参）。
type NovelNameInfo struct {
	// UserName 是作者名；空串时 {user} 回落 user_{uid}。
	UserName string
	// UserID 是作者 ID（{uid}）。
	UserID int64
	// Title 原样传入，渲染流程统一净化；净化后为空回退 {nid}。
	Title string
	// ID 是小说 ID（{nid}）。
	ID int64
	// SeriesID 是系列 ID（{sid}）；散篇 / 单篇为 nil，占位符按空值删除并吸收分隔符。
	SeriesID *int64
	// SeriesOrder 是系列话序（{order}）；非系列为 nil，同上。
	SeriesOrder *int64
	// PageCount 是系列总话数，决定 {order} 零填充宽度（≤99 → 2 位，否则 3 位）。
	PageCount int64
}

// RenderIllust 渲染插画文件名词干（不含扩展名）。
//
// ugoira=true 时先删除所有 {page} / {page1} 及其前导分隔符（_p 整体删除、
// _ / - 各删 1 个字符），净化后追加 _ugoira 后缀；调用方拼接 .gif 即得现行
// ugoira 文件名。ok=false 表示渲染结果为空，调用方应回落现行默认命名。
func RenderIllust(info IllustNameInfo, template string, page int, ugoira bool) (string, bool) {
	tokens, _ := scan(template)
	if ugoira {
		tokens = stripPageTokens(tokens)
	}
	rendered := fillTokens(tokens, func(ph placeholder) (string, bool) {
		switch ph {
		case phUser:
			return userValue(info.UserName, info.UserID), true
		case phUID:
			return strconv.FormatInt(info.UserID, 10), true
		case phTitle:
			return titleValue(info.Title, info.ID), true
		case phPid:
			return strconv.FormatInt(info.ID, 10), true
		case phPage:
			return strconv.Itoa(page), true
		case phPage1:
			return strconv.Itoa(page + 1), true
		default:
			// 非插画占位符按空值处理（删除 + 吸收分隔符）。
			return "", false
		}
	})
	return finish(rendered, ugoira)
}

// RenderNovel 渲染小说文件名词干（不含扩展名）。系列模板按 NovelNameInfo 是否
// 携带 SeriesOrder / SeriesID 取值。ok=false 表示渲染结果为空，调用方应回落
// 现行默认命名。
func RenderNovel(info NovelNameInfo, template string) (string, bool) {
	tokens, _ := scan(template)
	rendered := fillTokens(tokens, func(ph placeholder) (string, bool) {
		switch ph {
		case phUser:
			return userValue(info.UserName, info.UserID), true
		case phUID:
			return strconv.FormatInt(info.UserID, 10), true
		case phTitle:
			return titleValue(info.Title, info.ID), true
		case phNid:
			return strconv.FormatInt(info.ID, 10), true
		case phOrder:
			if info.SeriesOrder == nil {
				return "", false
			}
			return fmt.Sprintf("%0*d", orderWidth(info.PageCount), *info.SeriesOrder), true
		case phSid:
			if info.SeriesID == nil {
				return "", false
			}
			return strconv.FormatInt(*info.SeriesID, 10), true
		default:
			// 非小说占位符按空值处理（删除 + 吸收分隔符）。
			return "", false
		}
	})
	return finish(rendered, false)
}

func orderWidth(pageCount int64) int {
	if pageCount <= 99 {
		return 2
	}
	return 3
}

// userValue 取 {user}：作者名，为空回落 user_{uid}。
func userValue(userName string, userID int64) string {
	if userName == "" {
		return "user_" + strconv.FormatInt(userID, 10)
	}
	return userName
}

// titleValue 取 {title}：净化后为空 → 用作品 ID 兜底。
func titleValue(title string, id int64) string {
	if SanitizeFilename(title) == "" {
		return strconv.FormatInt(id, 10)
	}
	return title
}

// stripPageTokens 删除所有 {page} / {page1} token，并删除紧邻前导字面段末尾
// 的分隔符，避免残留 _p0 之类的悬挂页码。
func stripPageTokens(tokens []token) []token {
	for i := 0; i < len(tokens); {
		t := tokens[i]
		if t.kind == tokenPlaceholder && (t.ph == phPage || t.ph == phPage1) {
			if i > 0 && tokens[i-1].kind == tokenLiteral {
				tokens[i-1].text = stripSeparatorSuffix(tokens[i-1].text)
			}
			tokens = append(tokens[:i], tokens[i+1:]...)
			continue
		}
		i++
	}
	return tokens
}

// stripSeparatorSuffix 删除字面段末尾的 _p / _ / - 之一。
func stripSeparatorSuffix(lit string) string {
	for _, suffix := range []string{"_p", "_", "-"} {
		if strings.HasSuffix(lit, suffix) {
			return lit[:len(lit)-len(suffix)]
		}
	}
	return lit
}

// fillTokens 填充值并吸收空值占位符的前导分隔符（仅 _ / - 各吸收 1 个字符）。
func fillTokens(tokens []token, valueOf func(placeholder) (string, bool)) string {
	values := make([]string, len(tokens))
	has := make([]bool, len(tokens))
	for i, t := range tokens {
		if t.kind == tokenPlaceholder {
			values[i], has[i] = valueOf(t.ph)
		}
	}
	for i := range tokens {
		if tokens[i].kind == tokenPlaceholder && !has[i] && i > 0 && tokens[i-1].kind == tokenLiteral {
			tokens[i-1].text = absorbSeparatorChar(tokens[i-1].text)
		}
	}
	var out strings.Builder
	out.Grow(64)
	for i, t := range tokens {
		switch t.kind {
		case tokenLiteral:
			out.WriteString(t.text)
		case tokenPlaceholder:
			if has[i] {
				out.WriteString(values[i])
			}
		case tokenUnknown:
			out.WriteByte('{')
			out.WriteString(t.text)
			out.WriteByte('}')
		}
	}
	return out.String()
}

// absorbSeparatorChar 从字面段末尾吸收 1 个分隔字符（_ / -）。
func absorbSeparatorChar(lit string) string {
	if strings.HasSuffix(lit, "_") || strings.HasSuffix(lit, "-") {
		return lit[:len(lit)-1]
	}
	return lit
}

// finish 收尾：整体净化 → 为空返回 false → 动图追加 _ugoira 后缀。
func finish(rendered string, ugoira bool) (string, bool) {
	sanitized := SanitizeFilename(rendered)
	if sanitized == "" {
		return "", false
	}
	if ugoira {
		return sanitized + ugoiraSuffix, true
	}
	return sanitized, true
}

// isIllegalFilenameChar 对齐 Python re.sub(r'[<>:"/\\|?*\x00-\x1f]', '_', name)；
// 注意 DEL（0x7f）不在此列（Rust 净化同样只覆盖 C0）。
func isIllegalFilenameChar(c rune) bool {
	switch c {
	case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
		return true
	}
	return c <= 0x1f
}

// SanitizeFilename 把文件名非法字符替换为 _，再 strip 两侧的 _ . 与空格。
func SanitizeFilename(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, c := range name {
		if isIllegalFilenameChar(c) {
			b.WriteByte('_')
		} else {
			b.WriteRune(c)
		}
	}
	return strings.Trim(b.String(), "_. ")
}

// ExportMeta 是导出文件名决策所需的元数据。
type ExportMeta struct {
	// NovelID 是作品 ID（{nid}）；系列整包传 series_id。
	NovelID int64
	// Title 是作品标题（渲染时统一净化）。
	Title string
	// PageCount 决定 {order} 零填充宽度（≤99 → 2 位，否则 3 位）。
	PageCount int64
	// SeriesOrder 是系列话序；散篇 / 单篇为 nil。
	SeriesOrder *int64
	// UserName 是作者名（模板 {user}；拿不到为空串，渲染回落 user_{uid}）。
	UserName string
	// UserID 是作者 ID（{uid}）。
	UserID int64
	// SeriesID 是系列 ID（模板 {sid}）；散篇 / 单篇为 nil。
	SeriesID *int64
}

// novelNameInfo 把导出元数据映射为模板渲染入参。
func (m ExportMeta) novelNameInfo() NovelNameInfo {
	return NovelNameInfo{
		UserName:    m.UserName,
		UserID:      m.UserID,
		Title:       m.Title,
		ID:          m.NovelID,
		SeriesID:    m.SeriesID,
		SeriesOrder: m.SeriesOrder,
		PageCount:   m.PageCount,
	}
}

// MakeFilename 生成现行输出文件名：
//   - 有系列话序 → {zfill(order, pageCount≤99?2:3)}_{safe_title}.{ext}
//   - 无 → {safe_title}_{novel_id}.{ext}
func MakeFilename(meta ExportMeta, ext string) string {
	safeTitle := SanitizeFilename(meta.Title)
	if meta.SeriesOrder != nil {
		return fmt.Sprintf("%0*d_%s.%s", orderWidth(meta.PageCount), *meta.SeriesOrder, safeTitle, ext)
	}
	return safeTitle + "_" + strconv.FormatInt(meta.NovelID, 10) + "." + ext
}

// MakeFilenameWithTemplate 按模板生成输出文件名：成功返回 {词干}.{ext}；
// 模板为空串或渲染结果为空 → ok=false（调用方回落 MakeFilename）。
func MakeFilenameWithTemplate(meta ExportMeta, ext, template string) (string, bool) {
	if template == "" {
		return "", false
	}
	stem, ok := RenderNovel(meta.novelNameInfo(), template)
	if !ok {
		return "", false
	}
	return stem + "." + ext, true
}

// MakeTranslationFilename 生成译文导出文件名：词干不变，扩展名前插入
// _{suffix} 语言后缀（如 标题_12345_CN.txt、05_话_CN.md）。模板为空或渲染为空
// 时回落现行命名。
func MakeTranslationFilename(meta ExportMeta, ext, template, suffix string) string {
	base := MakeFilename(meta, ext)
	if template != "" {
		if rendered, ok := MakeFilenameWithTemplate(meta, ext, template); ok {
			base = rendered
		}
	}
	sep := "." + ext
	stem, ok := strings.CutSuffix(base, sep)
	if !ok {
		stem = base
	}
	return stem + "_" + suffix + "." + ext
}

// MakeBundleFilename 用模板生成系列整包文件名：渲染为空 → 回落 MakeFilename
// （整包场景调用方把 NovelID 传 series_id，即 {sanitize(系列标题)}_{sid}.{ext}）。
func MakeBundleFilename(meta ExportMeta, ext, template string) string {
	if rendered, ok := MakeFilenameWithTemplate(meta, ext, template); ok {
		return rendered
	}
	return MakeFilename(meta, ext)
}
