package translate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"
)

// legacyFixtureBook 返回一份有内容的 v1 旧缓存模型。
func legacyFixtureBook() TranslationBook {
	return TranslationBook{
		Bible: LegacyStoryBible{Style: "直译", Terms: []LegacyTerm{}},
		Pages: map[uint64][]LegacyLine{
			1: {{Line: 2, Text: "旧译文"}},
		},
	}
}

// writeLegacyBook 在指定目录写一份 v1 旧缓存文件（payload 为原始 JSON）。
func writeLegacyBook(t *testing.T, dir, name string, payload []byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
	return path
}

func TestToPartialResultAlwaysPartialAndMapsLines(t *testing.T) {
	book := legacyFixtureBook()
	result, ok := ToPartialResult(7, "zh-CN", book)
	if !ok {
		t.Fatal("有内容的旧缓存应可投影")
	}
	if result.Status != PublishStatusPartial {
		t.Fatalf("v1 结果不得冒充已完成，得到 %s", result.Status)
	}
	if result.TargetLanguage != "zh-CN" || result.NovelID != 7 || result.JobID != "" || result.Unresolved != 0 {
		t.Fatalf("投影标量字段不对：%+v", result)
	}
	if len(result.Pages[1]) != 1 || result.Pages[1][0].Line != 2 || result.Pages[1][0].Text != "旧译文" {
		t.Fatalf("行号 / 文本映射不对：%+v", result.Pages)
	}

	if _, ok := ToPartialResult(7, "zh-CN", TranslationBook{}); ok {
		t.Fatal("空记录不得投影")
	}
}

func TestToPartialResultSkipsOutOfRangeNumbers(t *testing.T) {
	book := TranslationBook{
		Bible: LegacyStoryBible{Style: "", Terms: []LegacyTerm{}},
		Pages: map[uint64][]LegacyLine{
			// 页号超出 u32：整页跳过。
			uint64(^uint32(0)) + 1: {{Line: 0, Text: "越界页"}},
			2: {
				{Line: uint64(^uint32(0)) + 1, Text: "越界行"},
				{Line: 3, Text: "正常行"},
			},
		},
	}
	result, ok := ToPartialResult(1, "zh-CN", book)
	if !ok {
		t.Fatal("仍应有可投影内容")
	}
	if _, present := result.Pages[uint32(0)]; present {
		t.Fatal("越界页不得出现")
	}
	if len(result.Pages[2]) != 1 || result.Pages[2][0].Line != 3 {
		t.Fatalf("越界行应跳过、其余保留：%+v", result.Pages[2])
	}
}

func TestReadLatestBookReadsNewestAndSkipsBrokenFiles(t *testing.T) {
	dataDir := t.TempDir()
	novelDir := filepath.Join(dataDir, "translations", "42")

	// 先写一个可读文件，再写更新的坏文件：坏文件应被跳过，读到较旧的好文件。
	good, err := jsonv2.Marshal(legacyFixtureBook())
	if err != nil {
		t.Fatalf("序列化 fixture 失败：%v", err)
	}
	goodPath := writeLegacyBook(t, novelDir, "good.json", good)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(goodPath, old, old); err != nil {
		t.Fatalf("设置修改时间失败：%v", err)
	}
	writeLegacyBook(t, novelDir, "broken.json", []byte("not json"))

	loaded, ok, err := ReadLatestBook(dataDir, 42)
	if err != nil {
		t.Fatalf("坏文件不应导致错误：%v", err)
	}
	if !ok {
		t.Fatal("应读到旧缓存")
	}
	if loaded.Pages[1][0].Text != "旧译文" {
		t.Fatalf("读到内容不对：%+v", loaded)
	}
	if loaded.Bible.Style != "直译" {
		t.Fatalf("bible.style 应保留：%+v", loaded.Bible)
	}

	// 没有目录时返回 none。
	if _, ok, err := ReadLatestBook(dataDir, 99); err != nil || ok {
		t.Fatalf("没有目录应返回 (none, nil)，得到 ok=%v err=%v", ok, err)
	}
}

func TestReadLatestBookPrefersNewestReadableFile(t *testing.T) {
	dataDir := t.TempDir()
	novelDir := filepath.Join(dataDir, "translations", "5")

	older := TranslationBook{
		Bible: LegacyStoryBible{Style: "", Terms: []LegacyTerm{}},
		Pages: map[uint64][]LegacyLine{1: {{Line: 0, Text: "旧版"}}},
	}
	newer := TranslationBook{
		Bible: LegacyStoryBible{Style: "", Terms: []LegacyTerm{}},
		Pages: map[uint64][]LegacyLine{1: {{Line: 0, Text: "新版"}}},
	}
	oldRaw, _ := jsonv2.Marshal(older)
	newRaw, _ := jsonv2.Marshal(newer)
	oldPath := writeLegacyBook(t, novelDir, "a.json", oldRaw)
	newPath := writeLegacyBook(t, novelDir, "b.json", newRaw)
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatalf("设置旧文件时间失败：%v", err)
	}
	_ = os.Chtimes(newPath, time.Now(), time.Now())

	book, ok, err := ReadLatestBook(dataDir, 5)
	if err != nil || !ok {
		t.Fatalf("应读到文件：ok=%v err=%v", ok, err)
	}
	if book.Pages[1][0].Text != "新版" {
		t.Fatalf("应优先读最新文件，得到 %q", book.Pages[1][0].Text)
	}

	// BookFiles 只返回 .json 文件且按修改时间倒序。
	files := BookFiles(dataDir, 5)
	if len(files) != 2 || files[0] != newPath || files[1] != oldPath {
		t.Fatalf("BookFiles 顺序不对：%v", files)
	}
	if files := BookFiles(dataDir, 6); files != nil {
		t.Fatalf("不存在的目录应返回 nil，得到 %v", files)
	}
}

func TestDecodeLegacyBookMatchesSerdeShape(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		ok      bool
	}{
		{
			name:    "完整形状",
			payload: `{"bible":{"style":"s","terms":[]},"pages":{"1":[{"line":2,"text":"t"}]}}`,
			ok:      true,
		},
		{
			name:    "顶层未知成员忽略",
			payload: `{"bible":{"style":"s","terms":[]},"pages":{},"extra":1}`,
			ok:      true,
		},
		{
			name:    "缺 bible",
			payload: `{"pages":{}}`,
			ok:      false,
		},
		{
			name:    "缺 pages",
			payload: `{"bible":{"style":"s","terms":[]}}`,
			ok:      false,
		},
		{
			name:    "bible 未知成员",
			payload: `{"bible":{"style":"s","terms":[],"x":1},"pages":{}}`,
			ok:      false,
		},
		{
			name:    "term 完整",
			payload: `{"bible":{"style":"s","terms":[{"source":"a","translation":"b","kind":"k","aliases":[],"notes":""}]},"pages":{}}`,
			ok:      true,
		},
		{
			name:    "term 缺 aliases",
			payload: `{"bible":{"style":"s","terms":[{"source":"a","translation":"b","kind":"k","notes":""}]},"pages":{}}`,
			ok:      false,
		},
		{
			name:    "term 未知字段",
			payload: `{"bible":{"style":"s","terms":[{"source":"a","translation":"b","kind":"k","aliases":[],"notes":"","x":1}]},"pages":{}}`,
			ok:      false,
		},
		{
			name:    "行缺 text",
			payload: `{"bible":{"style":"s","terms":[]},"pages":{"1":[{"line":0}]}}`,
			ok:      false,
		},
		{
			name:    "行未知字段",
			payload: `{"bible":{"style":"s","terms":[]},"pages":{"1":[{"line":0,"text":"t","x":1}]}}`,
			ok:      false,
		},
		{
			name:    "页号非十进制",
			payload: `{"bible":{"style":"s","terms":[]},"pages":{"x":[]}}`,
			ok:      false,
		},
		{
			name:    "pages 为 null",
			payload: `{"bible":{"style":"s","terms":[]},"pages":null}`,
			ok:      false,
		},
		{
			name:    "数组不是对象",
			payload: `[]`,
			ok:      false,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, ok := decodeLegacyBook([]byte(testCase.payload))
			if ok != testCase.ok {
				t.Fatalf("decodeLegacyBook = %v，期望 %v（%s）", ok, testCase.ok, testCase.payload)
			}
		})
	}
}

func TestToContractBookProjectsPagesAndBible(t *testing.T) {
	book := TranslationBook{
		Bible: LegacyStoryBible{Style: "口语", Terms: []LegacyTerm{{
			Source: "あ", Translation: "啊", Kind: "term", Aliases: []string{}, Notes: "",
		}}},
		Pages: map[uint64][]LegacyLine{
			uint64(^uint32(0)) + 1: {{Line: 0, Text: "越界页"}},
			1: {
				{Line: uint64(^uint32(0)) + 1, Text: "越界行"},
				{Line: 4, Text: "保留行"},
			},
		},
	}
	got := book.ToContractBook()
	if got.Bible.Style != "口语" || len(got.Bible.Terms) != 1 || got.Bible.Terms[0].Source != "あ" {
		t.Fatalf("bible 投影不对：%+v", got.Bible)
	}
	if len(got.Pages) != 1 || len(got.Pages[1]) != 1 || got.Pages[1][0].Line != 4 {
		t.Fatalf("pages 投影不对：%+v", got.Pages)
	}

	// 空 bible.terms 应投影为 []（线上 JSON 是数组，不是 null）。
	empty := TranslationBook{}
	if terms := empty.ToContractBook().Bible.Terms; terms == nil || len(terms) != 0 {
		t.Fatalf("空 terms 应为非 nil 空切片，得到 %#v", terms)
	}
}

func TestReadLatestBookUsesRealV1Cache(t *testing.T) {
	// 用用户真实数据的形状（无信封、页号为字符串键）验证端到端读取。
	dataDir := t.TempDir()
	payload := `{"bible":{"style":"口语","terms":[{"source":"彼女","translation":"她","kind":"term","aliases":["女朋友"],"notes":"口语"}]},` +
		`"pages":{"1":[{"line":0,"text":"第一行"},{"line":2,"text":"第三行"}],"2":[{"line":0,"text":"次页"}]}}`
	writeLegacyBook(t, filepath.Join(dataDir, "translations", "12"), "abcd.json", []byte(payload))

	book, ok, err := ReadLatestBook(dataDir, 12)
	if err != nil || !ok {
		t.Fatalf("应读到旧缓存：ok=%v err=%v", ok, err)
	}
	result, ok := ToPartialResult(12, "zh-TW", book)
	if !ok {
		t.Fatal("应可投影")
	}
	if result.Status != PublishStatusPartial || result.TargetLanguage != "zh-TW" {
		t.Fatalf("投影字段不对：%+v", result)
	}
	if len(result.Pages[1]) != 2 || result.Pages[1][1].Line != 2 || result.Pages[1][1].Text != "第三行" {
		t.Fatalf("页 1 行不对：%+v", result.Pages[1])
	}
	if len(result.Pages[2]) != 1 || result.Pages[2][0].Text != "次页" {
		t.Fatalf("页 2 行不对：%+v", result.Pages[2])
	}
	if book.Bible.Terms[0].Source != "彼女" {
		t.Fatalf("bible.terms 应保留：%+v", book.Bible.Terms)
	}
}
