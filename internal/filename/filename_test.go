package filename

import (
	"fmt"
	"strings"
	"testing"
)

func illustInfo(title string) IllustNameInfo {
	return IllustNameInfo{UserName: "作者名", UserID: 11, Title: title, ID: 2001}
}

func novelInfo(title string, seriesID, seriesOrder *int64, pageCount int64) NovelNameInfo {
	return NovelNameInfo{
		UserName:    "作者名",
		UserID:      11,
		Title:       title,
		ID:          12345,
		SeriesID:    seriesID,
		SeriesOrder: seriesOrder,
		PageCount:   pageCount,
	}
}

func exporterMeta(title string, pageCount int64, seriesOrder *int64) ExportMeta {
	return ExportMeta{NovelID: 12345, Title: title, PageCount: pageCount, SeriesOrder: seriesOrder}
}

// TestIllustDefaultTemplateMatchesCurrentNaming 对照现行 page_filename：
// {title}_{pid}_p{page}.{ext}（标题净化后为空时 {pid} 兜底）。
func TestIllustDefaultTemplateMatchesCurrentNaming(t *testing.T) {
	cases := []struct{ title, wantStem string }{
		{"東方作品名", "東方作品名_2001_p3"},
		{"作<品>名:测试", "作_品_名_测试_2001_p3"},
		{"___", "2001_2001_p3"},
	}
	for _, tc := range cases {
		got, ok := RenderIllust(illustInfo(tc.title), IllustFilenameTemplateDefault, 3, false)
		if !ok {
			t.Fatalf("title=%q：默认模板不应渲染为空", tc.title)
		}
		if got != tc.wantStem {
			t.Errorf("title=%q：得到 %q，期望 %q", tc.title, got, tc.wantStem)
		}
		if want := tc.wantStem + ".jpg"; want != got+".jpg" {
			t.Errorf("title=%q：拼接扩展名后 %q，期望现行命名 %q", tc.title, got+".jpg", want)
		}
	}
}

// TestUgoiraDefaultTemplateMatchesCurrentNaming 对照现行 ugoira_filename：
// 默认模板删除 {page} 与 _p 后追加 _ugoira（调用方再拼 .gif）。
func TestUgoiraDefaultTemplateMatchesCurrentNaming(t *testing.T) {
	for _, title := range []string{"東方作品名", "___"} {
		got, ok := RenderIllust(illustInfo(title), IllustFilenameTemplateDefault, 0, true)
		if !ok {
			t.Fatalf("title=%q：动图渲染不应为空", title)
		}
		want := SanitizeFilename(title)
		if want == "" {
			want = "2001"
		}
		if wantStem := want + "_2001_ugoira"; got != wantStem {
			t.Errorf("title=%q：得到 %q，期望 %q", title, got, wantStem)
		}
	}
	// {page1} 同样被删（含前导 _p 分隔符）。
	if got, _ := RenderIllust(illustInfo("t"), "{title}_{pid}_p{page1}", 5, true); got != "t_2001_ugoira" {
		t.Errorf("page1 动图：得到 %q", got)
	}
	// 模板中段的 page：_p 分隔符整体删除、- 删 1 字符。
	if got, _ := RenderIllust(illustInfo("t"), "{title}_p{page}_{pid}", 5, true); got != "t_2001_ugoira" {
		t.Errorf("中段 page：得到 %q", got)
	}
	if got, _ := RenderIllust(illustInfo("t"), "{title}-{page}", 0, true); got != "t_ugoira" {
		t.Errorf("连字符 page：得到 %q", got)
	}
	// 不含 page：仅追加后缀；page 参数不影响动图渲染。
	normal, _ := RenderIllust(illustInfo("t"), "{title}_{pid}", 0, false)
	ugoira, _ := RenderIllust(illustInfo("t"), "{title}_{pid}", 0, true)
	if want := normal + "_ugoira"; ugoira != want {
		t.Errorf("无 page 动图：得到 %q，期望 %q", ugoira, want)
	}
	atNine, _ := RenderIllust(illustInfo("t"), IllustFilenameTemplateDefault, 9, true)
	atZero, _ := RenderIllust(illustInfo("t"), IllustFilenameTemplateDefault, 0, true)
	if atNine != atZero {
		t.Errorf("动图渲染不应受 page 影响：%q vs %q", atNine, atZero)
	}
}

// TestNovelDefaultTemplateMatchesCurrentNaming 对照现行 make_filename。
func TestNovelDefaultTemplateMatchesCurrentNaming(t *testing.T) {
	cases := []struct{ title, wantStem string }{
		{"小说标题", "小说标题_12345"},
		{"作<品>名:测试", "作_品_名_测试_12345"},
	}
	for _, tc := range cases {
		got, ok := RenderNovel(novelInfo(tc.title, nil, nil, 1), NovelFilenameTemplateDefault)
		if !ok {
			t.Fatalf("title=%q：默认模板不应渲染为空", tc.title)
		}
		if got != tc.wantStem {
			t.Errorf("title=%q：得到 %q，期望 %q", tc.title, got, tc.wantStem)
		}
	}
	// 系列零填充：page_count ≤99 → 2 位，否则 3 位；超宽不截断。
	seriesCases := []struct {
		title     string
		pageCount int64
		order     int64
		want      string
	}{
		{"话名", 10, 5, "05_话名"},
		{"话名", 100, 5, "005_话名"},
		{"话名", 99, 12, "12_话名"},
		{"话名", 5, 123, "123_话名"},
	}
	for _, tc := range seriesCases {
		got, _ := RenderNovel(novelInfo(tc.title, new(int64(999)), new(int64(tc.order)), tc.pageCount), NovelSeriesFilenameTemplateDefault)
		if got != tc.want {
			t.Errorf("order=%d page_count=%d：得到 %q，期望 %q", tc.order, tc.pageCount, got, tc.want)
		}
	}
}

// TestNovelEmptyTitleFallsBackToNID 是规格定稿：标题净化后为空 → 用 nid 兜底。
func TestNovelEmptyTitleFallsBackToNID(t *testing.T) {
	got, ok := RenderNovel(novelInfo("___", nil, nil, 1), NovelFilenameTemplateDefault)
	if !ok || got != "12345_12345" {
		t.Fatalf("得到 %q ok=%v，期望 12345_12345", got, ok)
	}
}

// TestEmptyPlaceholdersAbsorbSeparator 保护空值占位符的前导分隔符吸收。
func TestEmptyPlaceholdersAbsorbSeparator(t *testing.T) {
	info := novelInfo("小说标题", nil, nil, 1)
	cases := []struct{ template, want string }{
		{"{title}_{sid}_{nid}", "小说标题_12345"},
		{"{title}-{order}-{nid}", "小说标题-12345"},
		{"{title}_{sid}_{order}_{nid}", "小说标题_12345"},
		// 行首空占位符无可吸收：悬挂 _ 由整体净化剥离。
		{"{sid}_{nid}", "12345"},
	}
	for _, tc := range cases {
		got, ok := RenderNovel(info, tc.template)
		if !ok || got != tc.want {
			t.Errorf("template=%q：得到 %q ok=%v，期望 %q", tc.template, got, ok, tc.want)
		}
	}
	// 系列值非空时正常填充。
	series := novelInfo("小说标题", new(int64(999)), new(int64(2)), 10)
	if got, _ := RenderNovel(series, "{title}_{sid}_{order}"); got != "小说标题_999_02" {
		t.Errorf("系列填充：得到 %q", got)
	}
}

// TestCustomTemplatesRender 保护自定义模板组合与未校验模板的宽松渲染。
func TestCustomTemplatesRender(t *testing.T) {
	info := illustInfo("作品")
	if got, _ := RenderIllust(info, "{user}_{title}_{pid}_p{page1}", 0, false); got != "作者名_作品_2001_p1" {
		t.Errorf("插画自定义模板：得到 %q", got)
	}
	if got, _ := RenderIllust(info, "{page1}_{title}", 2, false); got != "3_作品" {
		t.Errorf("page1 前置：得到 %q", got)
	}
	novel := novelInfo("小说标题", new(int64(999)), new(int64(5)), 10)
	if got, _ := RenderNovel(novel, "{user}_{uid}_{order}_{title}_{sid}"); got != "作者名_11_05_小说标题_999" {
		t.Errorf("小说自定义模板：得到 %q", got)
	}
	// {uid} 总有值；白名单外占位符按字面保留，不 panic。
	if got, _ := RenderIllust(info, "{uid}_{pid}", 0, false); got != "11_2001" {
		t.Errorf("uid：得到 %q", got)
	}
	if got, _ := RenderIllust(info, "{foo}_{pid}", 0, false); got != "{foo}_2001" {
		t.Errorf("未知占位符应原样保留：得到 %q", got)
	}
	// 含 / 的模板是校验拒绝的范畴；渲染路径将其净化为 _。
	if got, _ := RenderIllust(info, "{title}/{pid}", 0, false); got != "作品_2001" {
		t.Errorf("斜杠净化：得到 %q", got)
	}
}

// TestValidateAcceptsDefaultsAndValidTemplates 保护合法模板不被误拒。
func TestValidateAcceptsDefaultsAndValidTemplates(t *testing.T) {
	cases := []struct {
		template string
		kind     TemplateKind
	}{
		{IllustFilenameTemplateDefault, KindIllust},
		{NovelFilenameTemplateDefault, KindNovel},
		{NovelSeriesFilenameTemplateDefault, KindNovelSeries},
		// order / sid 在小说单篇模板中同样合法。
		{"{title}_{nid}_{sid}", KindNovel},
		// 恰好 200 字符（上限内）。
		{"{title}_{pid}_p{page}" + strings.Repeat("x", 179), KindIllust},
		{"{page1}", KindIllust},
	}
	for _, tc := range cases {
		if err := ValidateTemplate(tc.template, tc.kind); err != nil {
			t.Errorf("应接受 template=%q kind=%v：%v", tc.template, tc.kind, err)
		}
	}
}

// TestValidateErrorMessages 精确断言各规则的中文文案（前端按关键字识别）。
func TestValidateErrorMessages(t *testing.T) {
	cases := []struct {
		template string
		kind     TemplateKind
		want     string
	}{
		{"", KindIllust, "模板不能为空"},
		{strings.Repeat("x", 201), KindIllust, "模板长度 201 超过上限 200 个字符"},
		{"a< b_{pid}_p{page}", KindIllust, "模板包含不允许的字符：<"},
		{`a\b_{pid}_p{page}`, KindIllust, `模板包含不允许的字符：\`},
		{"a\ab_{pid}_p{page}", KindIllust, "模板包含不允许的控制字符"},
		{"a\x7fb_{pid}_p{page}", KindIllust, "模板包含不允许的控制字符"},
		{"{foo}_{pid}_p{page}", KindIllust, "未知占位符：{foo}（插画模板可用：{user} {uid} {title} {pid} {page} {page1}）"},
		{"{}", KindIllust, "未知占位符：{}（插画模板可用：{user} {uid} {title} {pid} {page} {page1}）"},
		{"{title", KindIllust, "花括号不配对：请检查占位符的 { 与 } 是否成对"},
		{"ti}tle_{pid}_p{page}", KindIllust, "花括号不配对：请检查占位符的 { 与 } 是否成对"},
		{"{title}_{pid}", KindIllust, "插画模板必须包含 {page} 或 {page1}，避免多页文件同名覆盖"},
		{"{title}_{nid}", KindNovelSeries, "系列模板必须包含 {order}，避免各话文件同名覆盖"},
		{"{pid}", KindNovel, "占位符 {pid} 不适用于小说模板（可用：{user} {uid} {title} {nid} {order} {sid}）"},
		{"{nid}", KindIllust, "占位符 {nid} 不适用于插画模板（可用：{user} {uid} {title} {pid} {page} {page1}）"},
		{"{page}", KindNovel, "占位符 {page} 不适用于小说模板（可用：{user} {uid} {title} {nid} {order} {sid}）"},
	}
	for _, tc := range cases {
		if err := ValidateTemplate(tc.template, tc.kind); err == nil || err.Error() != tc.want {
			t.Errorf("template=%q：得到 %v，期望 %q", tc.template, err, tc.want)
		}
	}
}

// TestValidateRejectsEveryIllegalChar 逐一覆盖非法字符集合。
func TestValidateRejectsEveryIllegalChar(t *testing.T) {
	for _, c := range []rune{'<', '>', ':', '"', '/', '\\', '|', '?', '*'} {
		template := fmt.Sprintf("a%cb_{pid}_p{page}", c)
		want := "模板包含不允许的字符：" + string(c)
		if err := ValidateTemplate(template, KindIllust); err == nil || err.Error() != want {
			t.Errorf("字符 %q：得到 %v，期望 %q", c, err, want)
		}
	}
}

// TestEmptyRenderReturnsFalse 保护「渲染为空 → 调用方回落现行命名」的信号。
func TestEmptyRenderReturnsFalse(t *testing.T) {
	if _, ok := RenderIllust(illustInfo("t"), "___", 0, false); ok {
		t.Error("纯非法字面模板应渲染为空")
	}
	if _, ok := RenderIllust(illustInfo("t"), "___", 0, true); ok {
		t.Error("动图判空应先于 _ugoira 后缀")
	}
	if _, ok := RenderNovel(novelInfo("t", nil, nil, 1), "{sid}"); ok {
		t.Error("仅剩空值占位符应渲染为空")
	}
	// 空作者名回落 user_{uid}，不会为空。
	info := illustInfo("t")
	info.UserName = ""
	if got, ok := RenderIllust(info, "{user}", 0, false); !ok || got != "user_11" {
		t.Errorf("得到 %q ok=%v，期望 user_11", got, ok)
	}
}

// TestSanitizeFilename 对齐 Python re.sub + strip 口径。
func TestSanitizeFilename(t *testing.T) {
	cases := []struct{ in, want string }{
		{`a<b>c:d"e/f\g|h?i*j`, "a_b_c_d_e_f_g_h_i_j"},
		{"a\x00b\x1fc", "a_b_c"},
		{"a\x01b", "a_b"},
		{"_. 标题 ._", "标题"},
		{"  名字  ", "名字"},
		{"___", ""},
		{"a.b c_d", "a.b c_d"},
		// DEL 不在 Python / Rust 的净化集合内（只覆盖 C0）。
		{"a\x7fb", "a\x7fb"},
	}
	for _, tc := range cases {
		if got := SanitizeFilename(tc.in); got != tc.want {
			t.Errorf("SanitizeFilename(%q)=%q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestMakeFilename 对齐 exporter::make_filename。
func TestMakeFilename(t *testing.T) {
	cases := []struct {
		title     string
		pageCount int64
		order     *int64
		ext       string
		want      string
	}{
		{"小说", 1, nil, "txt", "小说_12345.txt"},
		// 标题净化后为空 → 前缀只剩 "_"。
		{"___", 1, nil, "md", "_12345.md"},
		{"话", 10, new(int64(5)), "txt", "05_话.txt"},
		{"话", 99, new(int64(12)), "txt", "12_话.txt"},
		{"话", 100, new(int64(5)), "txt", "005_话.txt"},
		{"话", 250, new(int64(120)), "txt", "120_话.txt"},
		{"话", 5, new(int64(123)), "txt", "123_话.txt"},
	}
	for _, tc := range cases {
		meta := exporterMeta(tc.title, tc.pageCount, tc.order)
		if got := MakeFilename(meta, tc.ext); got != tc.want {
			t.Errorf("title=%q order=%v：得到 %q，期望 %q", tc.title, tc.order, got, tc.want)
		}
	}
}

// TestMakeFilenameWithTemplate 保护模板命名、作者回落与失效回落。
func TestMakeFilenameWithTemplate(t *testing.T) {
	meta := exporterMeta("小说", 1, nil)
	meta.UserName = "作者名"
	meta.UserID = 11
	if got, ok := MakeFilenameWithTemplate(meta, "txt", "{user}_{nid}"); !ok || got != "作者名_12345.txt" {
		t.Errorf("得到 %q ok=%v", got, ok)
	}
	meta.UserName = ""
	if got, ok := MakeFilenameWithTemplate(meta, "txt", "{user}_{nid}"); !ok || got != "user_11_12345.txt" {
		t.Errorf("空作者名：得到 %q ok=%v", got, ok)
	}
	series := exporterMeta("话名", 10, new(int64(5)))
	series.SeriesID = new(int64(999))
	if got, ok := MakeFilenameWithTemplate(series, "txt", "{order}_{sid}_{title}"); !ok || got != "05_999_话名.txt" {
		t.Errorf("系列：得到 %q ok=%v", got, ok)
	}
	// 非系列（sid / order 为 nil）→ 空值吸收分隔符，无悬挂 _。
	if got, ok := MakeFilenameWithTemplate(exporterMeta("小说", 1, nil), "txt", "{title}_{sid}_{nid}"); !ok || got != "小说_12345.txt" {
		t.Errorf("非系列：得到 %q ok=%v", got, ok)
	}
	// 模板为空串 / 渲染结果为空 → ok=false，调用方回落现行命名。
	if got, ok := MakeFilenameWithTemplate(meta, "txt", ""); ok || got != "" {
		t.Errorf("空模板：得到 %q ok=%v", got, ok)
	}
	if got, ok := MakeFilenameWithTemplate(meta, "txt", "___"); ok || got != "" {
		t.Errorf("非法模板：得到 %q ok=%v", got, ok)
	}
}

// TestTranslationFilename 保护语言后缀插入位置。
func TestTranslationFilename(t *testing.T) {
	cases := []struct {
		meta     ExportMeta
		ext      string
		template string
		suffix   string
		want     string
	}{
		{exporterMeta("小说", 1, nil), "txt", "", "CN", "小说_12345_CN.txt"},
		{exporterMeta("话", 10, new(int64(5))), "md", "", "CN", "05_话_CN.md"},
		{ExportMeta{NovelID: 12345, Title: "标题", PageCount: 1, UserName: "作者", UserID: 7}, "txt", "{user}_{nid}", "EN", "作者_12345_EN.txt"},
		{ExportMeta{NovelID: 12345, Title: "标题", PageCount: 1, UserName: "作者", UserID: 7}, "txt", "___", "EN", "标题_12345_EN.txt"},
	}
	for _, tc := range cases {
		if got := MakeTranslationFilename(tc.meta, tc.ext, tc.template, tc.suffix); got != tc.want {
			t.Errorf("ext=%q template=%q：得到 %q，期望 %q", tc.ext, tc.template, got, tc.want)
		}
	}
}

// TestMakeBundleFilename 保护系列整包命名与回落（整包 NovelID = series_id）。
func TestMakeBundleFilename(t *testing.T) {
	meta := ExportMeta{NovelID: 777, Title: "系列标题", PageCount: 5, SeriesID: new(int64(777))}
	if got := MakeBundleFilename(meta, "epub", "{order}_{sid}"); got != "777.epub" {
		t.Errorf("模板整包命名：得到 %q", got)
	}
	if got := MakeBundleFilename(meta, "epub", "___"); got != "系列标题_777.epub" {
		t.Errorf("渲染空回落：得到 %q", got)
	}
	if got := MakeBundleFilename(meta, "txt", ""); got != "系列标题_777.txt" {
		t.Errorf("空模板回落：得到 %q", got)
	}
}
