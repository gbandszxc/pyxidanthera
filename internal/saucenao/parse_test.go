package saucenao

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"
)

// fixtureOK 是调研文档附录 A3 的真实成功响应片段（离线 fixture，不发网络）。
const fixtureOK = `{
  "header": {
    "user_id": 0,
    "account_type": 0,
    "short_limit": "4",
    "long_limit": "100",
    "long_remaining": 79,
    "short_remaining": 2,
    "status": 0,
    "results_requested": 6,
    "search_depth": "128",
    "minimum_similarity": 24.6,
    "query_image_display": "userdata/O3bQNenXC.gif.png",
    "query_image": "O3bQNenXC.gif",
    "results_returned": 6
  },
  "results": [
    {
      "header": {
        "similarity": "23.50",
        "thumbnail": "https://img1.saucenao.com/res/pixiv/493/4933944_s.jpg?auth=kwJTn57-P4LeASMM5JTIeQ&exp=1596483386",
        "index_id": 5,
        "index_name": "Index #5: Pixiv Images - 4933944_s.jpg"
      },
      "data": {
        "ext_urls": ["https://www.pixiv.net/member_illust.php?mode=medium&illust_id=4933944"],
        "title": "妖キャラをカリスマ化してみた。",
        "pixiv_id": 4933944,
        "member_name": "佳虫",
        "member_id": 724886
      }
    },
    {
      "header": {
        "similarity": "21.48",
        "thumbnail": "https://img1.saucenao.com/res/pixiv_historical/383/3836606_s.jpg?auth=yA_uYFsJWaH0QTpyFFWXig&exp=1596483386",
        "index_id": 6,
        "index_name": "Index #6: Pixiv Historical - 3836606_s.jpg"
      },
      "data": {
        "ext_urls": ["https://www.pixiv.net/member_illust.php?mode=medium&illust_id=3836606"]
      }
    },
    {
      "header": {
        "similarity": "23.60",
        "thumbnail": "https://img3.saucenao.com/dA/51571/515715132.jpg",
        "index_id": 34,
        "index_name": "Index #34: deviantArt - 515715132.jpg"
      },
      "data": {
        "ext_urls": ["https://deviantart.com/view/515715132"],
        "title": "Koshitantan + video link+stagedl",
        "da_id": 515715132,
        "author_name": "SliverRose0916",
        "author_url": "http://sliverrose0916.deviantart.com"
      }
    }
  ]
}`

func TestParseResponseFixtureMapsAllFields(t *testing.T) {
	resp, err := parseResponse(200, fixtureOK)
	if err != nil {
		t.Fatalf("parseResponse: %v", err)
	}
	if len(resp.Results) != 3 {
		t.Fatalf("results 长度 = %d，期望 3", len(resp.Results))
	}

	quota := resp.Quota
	if quota == nil {
		t.Fatal("顶层 header 存在 → quota 非 nil")
	}
	if quota.ShortLimit != "4" || quota.LongLimit != "100" {
		t.Errorf("quota limits = %q/%q", quota.ShortLimit, quota.LongLimit)
	}
	if quota.ShortRemaining == nil || *quota.ShortRemaining != 2 {
		t.Errorf("short_remaining = %v，期望 2", quota.ShortRemaining)
	}
	if quota.LongRemaining == nil || *quota.LongRemaining != 79 {
		t.Errorf("long_remaining = %v，期望 79", quota.LongRemaining)
	}

	first := resp.Results[0]
	if first.IndexID != 5 || !first.IsPixiv {
		t.Errorf("first index = %d/%v，期望 5/true", first.IndexID, first.IsPixiv)
	}
	if first.Similarity != 23.50 {
		t.Errorf("first similarity = %v，期望 23.5", first.Similarity)
	}
	if first.PixivID == nil || *first.PixivID != 4933944 {
		t.Errorf("first pixiv_id = %v", first.PixivID)
	}
	if first.MemberID == nil || *first.MemberID != 724886 {
		t.Errorf("first member_id = %v", first.MemberID)
	}
	if first.MemberName == nil || *first.MemberName != "佳虫" {
		t.Errorf("first member_name = %v", first.MemberName)
	}
	if first.Title == nil || *first.Title != "妖キャラをカリスマ化してみた。" {
		t.Errorf("first title = %v", first.Title)
	}
	if first.ExtURL == nil || *first.ExtURL != "https://www.pixiv.net/member_illust.php?mode=medium&illust_id=4933944" {
		t.Errorf("first ext_url = %v", first.ExtURL)
	}
	if !strings.Contains(first.Thumbnail, "img1.saucenao.com") {
		t.Errorf("first thumbnail = %q", first.Thumbnail)
	}

	second := resp.Results[1]
	if second.IndexID != 6 || !second.IsPixiv {
		t.Errorf("second index = %d/%v，期望 6/true（历史库仍判 pixiv）", second.IndexID, second.IsPixiv)
	}
	if second.PixivID == nil || *second.PixivID != 3836606 {
		t.Errorf("second pixiv_id = %v，期望 ext_urls 回退 3836606", second.PixivID)
	}
	if second.MemberID != nil || second.MemberName != nil {
		t.Errorf("second member = %v/%v，期望 nil/nil", second.MemberID, second.MemberName)
	}

	third := resp.Results[2]
	if third.IndexID != 34 || third.IsPixiv {
		t.Errorf("third index = %d/%v，期望 34/false", third.IndexID, third.IsPixiv)
	}
	if third.PixivID != nil || third.MemberID != nil {
		t.Errorf("third ids = %v/%v，期望 nil/nil", third.PixivID, third.MemberID)
	}
	if third.ExtURL == nil || *third.ExtURL != "https://deviantart.com/view/515715132" {
		t.Errorf("third ext_url = %v", third.ExtURL)
	}
}

// SearchResponse 的线上形状：results 恒为数组，quota 缺省为 null。
func TestSearchResponseJSONShape(t *testing.T) {
	resp, err := parseResponse(200, `{"header":{"status":0},"results":[{"header":{"index_id":34}}]}`)
	if err != nil {
		t.Fatalf("parseResponse: %v", err)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"results":[{"index_id":34`) {
		t.Errorf("results 形状 = %s", raw)
	}
	if !strings.Contains(string(raw), `"pixiv_id":null`) || !strings.Contains(string(raw), `"member_name":null`) {
		t.Errorf("缺失可选字段应输出 null: %s", raw)
	}

	empty, err := parseResponse(200, `{"results":[]}`)
	if err != nil {
		t.Fatalf("parseResponse(empty): %v", err)
	}
	raw, err = json.Marshal(empty)
	if err != nil {
		t.Fatalf("json.Marshal(empty): %v", err)
	}
	if got, want := string(raw), `{"results":[],"quota":null}`; got != want {
		t.Errorf("空响应 JSON = %s，期望 %s", got, want)
	}
}

func TestParseResponseErrorClassification(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "403 匿名错误体 → Key 文案",
			status: 403,
			body:   `{"header":{"status":-1,"message":"The anonymous account type does not permit API usage."}}`,
			want:   "SauceNAO API Key 缺失或无效，请在设置中检查",
		},
		{
			name:   "403 非 JSON → 防护文案",
			status: 403,
			body:   "<html>Just a moment...</html>",
			want:   "请求被 SauceNAO 的防护拦截，请稍后重试",
		},
		{
			name:   "403 JSON 但非鉴权错误 → 防护文案",
			status: 403,
			body:   `{"error":"forbidden"}`,
			want:   "请求被 SauceNAO 的防护拦截，请稍后重试",
		},
		{
			name:   "429 → 限流文案",
			status: 429,
			body:   "rate limited",
			want:   "SauceNAO 请求过于频繁，请稍后再试",
		},
		{
			name:   "502 → 异常状态",
			status: 502,
			body:   "bad gateway",
			want:   "SauceNAO 返回异常状态 502",
		},
		{
			name:   "500 空体 → 异常状态",
			status: 500,
			body:   "",
			want:   "SauceNAO 返回异常状态 500",
		},
		{
			name:   "200 非 JSON → 防护文案",
			status: 200,
			body:   "XML not yet implemented.",
			want:   "请求被 SauceNAO 的防护拦截，请稍后重试",
		},
		{
			name:   "200 header.status 非零透传 message",
			status: 200,
			body:   `{"header":{"status":-3,"message":"Search failed: image too small"},"results":[]}`,
			want:   "SauceNAO 返回错误：Search failed: image too small",
		},
		{
			name:   "200 header.status 非零且无 message → 未知错误",
			status: 200,
			body:   `{"header":{"status":-2},"results":[]}`,
			want:   "SauceNAO 返回错误：未知错误",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseResponse(tc.status, tc.body)
			if err == nil {
				t.Fatal("期望错误，得到成功")
			}
			if err.Error() != tc.want {
				t.Errorf("错误 = %q，期望 %q", err.Error(), tc.want)
			}
		})
	}
}

func TestParseResponseMissingHeaderAndScalarBody(t *testing.T) {
	resp, err := parseResponse(200, `{"results":[]}`)
	if err != nil {
		t.Fatalf("parseResponse: %v", err)
	}
	if resp.Quota != nil {
		t.Errorf("无顶层 header → quota = %+v，期望 nil", resp.Quota)
	}
	if resp.Results == nil || len(resp.Results) != 0 {
		t.Errorf("results = %v，期望非 nil 空切片（序列化为 []）", resp.Results)
	}

	// 顶层不是对象：serde Value 合法但没有 header/results，得到空成功响应。
	resp, err = parseResponse(200, `[]`)
	if err != nil {
		t.Fatalf("parseResponse([]): %v", err)
	}
	if resp.Quota != nil || len(resp.Results) != 0 {
		t.Errorf("scalar body 解析 = %+v，期望空响应", resp)
	}

	// header 键存在但为 null：Rust `header.map(...)` 仍产出默认 quota。
	resp, err = parseResponse(200, `{"header":null,"results":[]}`)
	if err != nil {
		t.Fatalf("parseResponse(header null): %v", err)
	}
	if resp.Quota == nil {
		t.Fatal("header 键存在 → quota 非 nil（字段全默认）")
	}
	if resp.Quota.ShortLimit != "" || resp.Quota.ShortRemaining != nil {
		t.Errorf("默认 quota = %+v", resp.Quota)
	}
}

func TestParseResultToleratesWrongTypesAndMissingFields(t *testing.T) {
	body := `{"results":[
      {"header":{"index_id":"5","similarity":"n/a","thumbnail":12},
       "data":{"ext_urls":["https://www.pixiv.net/artworks/42",7]}},
      5,
      {"header":null,"data":null}
    ]}`
	resp, err := parseResponse(200, body)
	if err != nil {
		t.Fatalf("parseResponse: %v", err)
	}
	if len(resp.Results) != 3 {
		t.Fatalf("results 长度 = %d，期望 3", len(resp.Results))
	}

	first := resp.Results[0]
	if first.IndexID != 0 || first.IsPixiv {
		t.Errorf("字符串 index_id 应忽略，得到 %d/%v", first.IndexID, first.IsPixiv)
	}
	if first.Similarity != 0 || first.Thumbnail != "" || first.IndexName != "" {
		t.Errorf("头字段容错 = %+v", first)
	}
	if first.PixivID == nil || *first.PixivID != 42 {
		t.Errorf("pixiv_id = %v，期望 ext_urls 回退 42", first.PixivID)
	}
	if first.ExtURL == nil || *first.ExtURL != "https://www.pixiv.net/artworks/42" {
		t.Errorf("ext_url = %v（非字符串项应被过滤）", first.ExtURL)
	}

	for i, item := range resp.Results[1:] {
		if item.IndexID != 0 || item.IsPixiv || item.ExtURL != nil {
			t.Errorf("条目 %d 应全为默认值，得到 %+v", i+1, item)
		}
	}
}

func TestExtURLFallbackChainRules(t *testing.T) {
	if id, ok := extractPixivID([]string{
		"https://www.pixiv.net/member_illust.php?mode=medium&illust_id=76100412",
	}); !ok || id != 76100412 {
		t.Errorf("旧式 illust_id 提取 = %d/%v", id, ok)
	}
	if id, ok := extractPixivID([]string{
		"https://www.pixiv.net/en/artworks/8868617",
	}); !ok || id != 8868617 {
		t.Errorf("新式 /artworks/ 提取 = %d/%v", id, ok)
	}
	// 旧式优先于新式（正则顺序 = 回退链顺序）。
	if id, ok := extractPixivID([]string{
		"https://www.pixiv.net/artworks/111",
		"https://www.pixiv.net/member_illust.php?illust_id=222",
	}); !ok || id != 222 {
		t.Errorf("回退链顺序 = %d/%v，期望 222", id, ok)
	}
	if _, ok := extractPixivID([]string{"https://deviantart.com/view/515715132"}); ok {
		t.Error("非 pixiv URL 不应提取到 id")
	}
	if _, ok := extractPixivID(nil); ok {
		t.Error("空 ext_urls 不应提取到 id")
	}
	if id, ok := extractMemberID([]string{"https://www.pixiv.net/member.php?id=17473379"}); !ok || id != 17473379 {
		t.Errorf("member_id 提取 = %d/%v", id, ok)
	}
	if _, ok := extractMemberID([]string{"https://www.pixiv.net/artworks/1"}); ok {
		t.Error("无 member.php 不应提取到 member_id")
	}
}

func TestParseSimilarityStringAndFallbacks(t *testing.T) {
	cases := []struct {
		raw  jsontext.Value
		want float64
	}{
		{jsontext.Value(`"93.5"`), 93.5},
		{jsontext.Value(`" 21.48 "`), 21.48},
		{jsontext.Value(`"n/a"`), 0},
		{jsontext.Value(`77.2`), 77.2},
		{jsontext.Value(`null`), 0},
		{jsontext.Value(``), 0},
	}
	for _, tc := range cases {
		if got := parseSimilarity(tc.raw); got != tc.want {
			t.Errorf("parseSimilarity(%s) = %v，期望 %v", tc.raw, got, tc.want)
		}
	}
}

func TestLooseStrNumbersAndStrings(t *testing.T) {
	var object map[string]jsontext.Value
	if err := json.Unmarshal([]byte(`{"s":"4","i":100,"f":1.5,"b":true,"n":null}`), &object); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	cases := []struct {
		key    string
		want   string
		wantOK bool
	}{
		{"s", "4", true},
		{"i", "100", true},
		{"f", "1.5", true},
		{"b", "", false},
		{"n", "", false},
		{"missing", "", false},
	}
	for _, tc := range cases {
		got, ok := looseStr(object[tc.key])
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("looseStr(%s) = %q/%v，期望 %q/%v", tc.key, got, ok, tc.want, tc.wantOK)
		}
	}
}
