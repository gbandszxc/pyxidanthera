package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

func testIllust(p0 string, metaPages []string, pageCount int64) pixiv.IllustData {
	return pixiv.IllustData{
		URLsOriginalP0:    p0,
		MetaPagesOriginal: metaPages,
		IllustType:        0,
		PageCount:         pageCount,
		UserID:            1,
		UserName:          "u",
		Title:             "t",
	}
}

// TestCollectPageURLsPrefersMetaPages 对应 Rust `collect_prefers_meta_pages`。
func TestCollectPageURLsPrefersMetaPages(t *testing.T) {
	data := testIllust("https://i.pximg.net/x_p0.jpg", []string{
		"https://i.pximg.net/m0.jpg", "https://i.pximg.net/m1.jpg",
	}, 2)
	got := collectPageURLs(data)
	if len(got) != 2 || got[0] != "https://i.pximg.net/m0.jpg" || got[1] != "https://i.pximg.net/m1.jpg" {
		t.Fatalf("meta.pages 应优先: %v", got)
	}
}

// TestCollectPageURLsDerivesFromP0 对应 Rust `collect_derives_from_p0_when_meta_missing`。
func TestCollectPageURLsDerivesFromP0(t *testing.T) {
	data := testIllust("https://i.pximg.net/img-original/img/x_p0.jpg", nil, 3)
	got := collectPageURLs(data)
	want := []string{
		"https://i.pximg.net/img-original/img/x_p0.jpg",
		"https://i.pximg.net/img-original/img/x_p1.jpg",
		"https://i.pximg.net/img-original/img/x_p2.jpg",
	}
	if len(got) != len(want) {
		t.Fatalf("页数不符: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 页不符: %v", i, got)
		}
	}
}

// TestCollectPageURLsSinglePageOnlyP0 对应 Rust `collect_single_page_only_p0`。
func TestCollectPageURLsSinglePageOnlyP0(t *testing.T) {
	for _, pageCount := range []int64{1, 0, -1} {
		got := collectPageURLs(testIllust("https://i.pximg.net/x_p0.png", nil, pageCount))
		if len(got) != 1 || got[0] != "https://i.pximg.net/x_p0.png" {
			t.Fatalf("pageCount=%d 应只有 p0: %v", pageCount, got)
		}
	}
}

// TestCollectPageURLsEmpty 对应 Rust `collect_empty_when_no_p0_no_meta`。
func TestCollectPageURLsEmpty(t *testing.T) {
	if got := collectPageURLs(testIllust("", nil, 3)); len(got) != 0 {
		t.Fatalf("无 p0 且无 meta 应为空: %v", got)
	}
}

// TestDerivePageURLKeepsHash 对应 Rust `derive_keeps_hash_and_extension`。
func TestDerivePageURLKeepsHash(t *testing.T) {
	p0 := "https://i.pximg.net/img-original/img/2026/01/01/00/00/00/147635069-499627f2abc_p0.png"
	got := derivePageURL(p0, 12)
	if want := "147635069-499627f2abc_p12.png"; len(got) < len(want) || got[len(got)-len(want):] != want {
		t.Fatalf("hash 前缀应保留且末段替换: %q", got)
	}
	if got := derivePageURL("https://x/img.jpg", 1); got != "https://x/img.jpg" {
		t.Fatalf("无 _p0 后缀应原样: %q", got)
	}
}

// TestURLExtHandlesQueryAndFragment 对应 Rust `url_ext_handles_query_and_fragment`。
func TestURLExtHandlesQueryAndFragment(t *testing.T) {
	cases := []struct{ url, want string }{
		{"https://i.pximg.net/a/b/x_p0.jpg", "jpg"},
		{"https://i.pximg.net/a/b/x_p0.jpg?v=2&m=3", "jpg"},
		{"https://i.pximg.net/a/b/x_p0.png#frag", "png"},
		{"https://i.pximg.net/a/noext", "bin"},
		{"https://i.pximg.net/a/trailing.", "bin"},
		{"https://i.pximg.net/a/image.jpg\\..\\private", "bin"},
		{"https://i.pximg.net/a/image.jpg:secret", "bin"},
		{"https://i.pximg.net/a/image.verylongextension", "bin"},
	}
	for _, tc := range cases {
		if got := urlExt(tc.url); got != tc.want {
			t.Errorf("urlExt(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

// TestFilenamesUseSafeTitleOrID 对应 Rust `filenames_use_safe_title_or_id`。
func TestFilenamesUseSafeTitleOrID(t *testing.T) {
	if got := safeTitleOrID("作品<名>", 42); got != "作品_名" {
		t.Fatalf("净化标题不符: %q", got)
	}
	if got := safeTitleOrID("___", 42); got != "42" {
		t.Fatalf("净化后为空应用 id: %q", got)
	}
	if got := pageFilename("safe", 1001, 0, "https://x/a_p0.jpg?x=1"); got != "safe_1001_p0.jpg" {
		t.Fatalf("普通页文件名不符: %q", got)
	}
	if got := ugoiraFilename("safe", 1001); got != "safe_1001_ugoira.gif" {
		t.Fatalf("ugoira 文件名不符: %q", got)
	}
}

func nameInfo() filename.IllustNameInfo {
	return filename.IllustNameInfo{UserName: "作者名", UserID: 11, Title: "作品", ID: 2001}
}

// TestTemplatePageFilenameCustomAndFallback 对应 Rust
// `template_page_filename_custom_and_fallback`。
func TestTemplatePageFilenameCustomAndFallback(t *testing.T) {
	info := nameInfo()
	url := "https://i.pximg.net/a/x_p0.jpg?x=1"
	if got := pageFilenameWithTemplate(info, "{user}_{pid}_p{page1}", 2, url); got != "作者名_2001_p3.jpg" {
		t.Fatalf("自定义模板不符: %q", got)
	}
	if got := pageFilenameWithTemplate(info, filename.IllustFilenameTemplateDefault, 3, url); got != pageFilename("作品", 2001, 3, url) {
		t.Fatalf("默认模板应与现行命名一致: %q", got)
	}
	if got := pageFilenameWithTemplate(info, "___", 0, url); got != pageFilename("作品", 2001, 0, url) {
		t.Fatalf("渲染为空应回落现行命名: %q", got)
	}
}

// TestTemplateUgoiraFilenameCustomAndFallback 对应 Rust
// `template_ugoira_filename_custom_and_fallback`。
func TestTemplateUgoiraFilenameCustomAndFallback(t *testing.T) {
	info := nameInfo()
	if got := ugoiraFilenameWithTemplate(info, "{user}_{pid}_p{page}"); got != "作者名_2001_ugoira.gif" {
		t.Fatalf("自定义 ugoira 模板不符: %q", got)
	}
	if got := ugoiraFilenameWithTemplate(info, filename.IllustFilenameTemplateDefault); got != ugoiraFilename("作品", 2001) {
		t.Fatalf("默认模板 ugoira 应一致: %q", got)
	}
	if got := ugoiraFilenameWithTemplate(info, "___"); got != ugoiraFilename("作品", 2001) {
		t.Fatalf("渲染为空应回落: %q", got)
	}
}

// TestSavedPairsZipsPagesAndPaths 对应 Rust `saved_pairs_zips_pages_and_paths`。
func TestSavedPairsZipsPagesAndPaths(t *testing.T) {
	pairs := savedPairs(`["/a","/b"]`, "[0,2]")
	if len(pairs) != 2 || pairs[0] != (savedPair{Page: 0, Path: "/a"}) || pairs[1] != (savedPair{Page: 2, Path: "/b"}) {
		t.Fatalf("saved_pairs 不符: %+v", pairs)
	}
	if got := savedPairs("bad", "bad"); len(got) != 0 {
		t.Fatalf("坏 JSON 应为空: %+v", got)
	}
	// 负数页被过滤后与路径按顺序 zip（Rust filter→zip 语义）。
	pairs = savedPairs(`["/a","/b","/c"]`, "[1,-1,2]")
	if len(pairs) != 2 || pairs[0] != (savedPair{Page: 1, Path: "/a"}) || pairs[1] != (savedPair{Page: 2, Path: "/b"}) {
		t.Fatalf("负数页过滤语义不符: %+v", pairs)
	}
}

// TestMergeSavedOrdersAndDedups 对应 Rust `merge_saved_orders_and_dedups`。
func TestMergeSavedOrdersAndDedups(t *testing.T) {
	pair := func(p int, s string) savedPair { return savedPair{Page: p, Path: s} }
	pages, paths := mergeSaved(nil, []savedPair{pair(2, "/c"), pair(0, "/a")})
	if len(pages) != 2 || pages[0] != 0 || pages[1] != 2 || paths[0] != "/a" || paths[1] != "/c" {
		t.Fatalf("空既有合并不符: %v %v", pages, paths)
	}
	pages, paths = mergeSaved(
		[]savedPair{pair(0, "/old0"), pair(1, "/old1")},
		[]savedPair{pair(1, "/new1"), pair(3, "/new3")},
	)
	wantPages := []int64{0, 1, 3}
	wantPaths := []string{"/old0", "/new1", "/new3"}
	if len(pages) != 3 {
		t.Fatalf("页数不符: %v", pages)
	}
	for i := range wantPages {
		if pages[i] != wantPages[i] || paths[i] != wantPaths[i] {
			t.Fatalf("部分重叠合并不符: %v %v", pages, paths)
		}
	}
	pages, paths = mergeSaved([]savedPair{pair(0, "/old")}, []savedPair{pair(0, "/new")})
	if len(pages) != 1 || pages[0] != 0 || paths[0] != "/new" {
		t.Fatalf("同页应以新增覆盖: %v %v", pages, paths)
	}
}

// TestParsePixivImageID 对应 Rust `pixivimage_and_stem_parsing` 的 id 部分。
func TestParsePixivImageID(t *testing.T) {
	cases := []struct {
		mark string
		id   int64
		page int
		ok   bool
	}{
		{"123", 123, 0, true},
		{"123-2", 123, 2, true},
		{" 456 - 1 ", 456, 1, true},
		{"abc", 0, 0, false},
		{"123-x", 0, 0, false},
	}
	for _, tc := range cases {
		id, page, ok := parsePixivImageID(tc.mark)
		if ok != tc.ok || (ok && (id != tc.id || page != tc.page)) {
			t.Errorf("parsePixivImageID(%q) = (%d,%d,%v), want (%d,%d,%v)", tc.mark, id, page, ok, tc.id, tc.page, tc.ok)
		}
	}
}

// TestEPUBImageStem 对应 Rust `pixivimage_and_stem_parsing` 的 stem 部分。
func TestEPUBImageStem(t *testing.T) {
	cases := []struct{ id, want string }{
		{"9001", "9001"},
		{"9001-2", "9001-2"},
		{"a b/c", "a_b_c"},
		{"", "_"},
	}
	for _, tc := range cases {
		if got := epubImageStem(tc.id); got != tc.want {
			t.Errorf("epubImageStem(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

// TestUserDirNameFallsBackToUserID 保护作者名取 name||account 与失败回退。
func TestUserDirNameFallsBackToUserID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ajax/user/11":
			writeAjax(w, http.StatusOK, map[string]any{"name": "", "account": "acct"})
		case "/ajax/user/12":
			writeAjax(w, http.StatusOK, map[string]any{"name": "作者/名", "account": "x"})
		case "/ajax/user/13":
			writeAjaxError(w, "boom")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api := newFakeAPI(t, srv, nil)
	if got := userDirName(context.Background(), api, 11); got != "acct_11" {
		t.Fatalf("account 兜底不符: %q", got)
	}
	if got := userDirName(context.Background(), api, 12); got != "作者_名_12" {
		t.Fatalf("name 优先并净化不符: %q", got)
	}
	if got := userDirName(context.Background(), api, 13); got != "user_13" {
		t.Fatalf("接口失败应退回 user_{uid}: %q", got)
	}
}
