// 响应解析：按 HTTP 状态 → header.status → results 的顺序归类，
// 字段读取全部宽松容错（类型不符 / 缺失都退回默认值），与 Rust
// `parse_response` / `parse_result` 逐条对应。
package saucenao

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// 错误分类文案（Rust 字面量的 Go 对照；Key 原文永不出现在这里）。
var (
	errRateLimited = errors.New("SauceNAO 请求过于频繁，请稍后再试")
	errInvalidKey  = errors.New("SauceNAO API Key 缺失或无效，请在设置中检查")
	errProtection  = errors.New("请求被 SauceNAO 的防护拦截，请稍后重试")
)

var (
	reIllustID = regexp.MustCompile(`illust_id=(\d+)`)
	reArtworks = regexp.MustCompile(`/artworks/(\d+)`)
	reMember   = regexp.MustCompile(`member\.php\?id=(\d+)`)
)

// parseResponse 按 HTTP 状态码 + body 形态归类错误，成功（200 且 header.status==0）
// 解析结果。解析顺序是红线：HTTP 状态优先于业务错误，业务错误优先于结果。
func parseResponse(httpStatus int, body string) (*SearchResponse, error) {
	if httpStatus != 200 {
		// 错误体也可能是 JSON（403 鉴权错误），先试解再归类。
		var parsed jsontext.Value
		isJSON := json.Unmarshal([]byte(body), &parsed) == nil
		return nil, statusError(httpStatus, parsed, isJSON)
	}
	var raw jsontext.Value
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return nil, errProtection
	}
	return parseSuccess(raw)
}

// statusError 映射非 200 状态：403 需区分「Key 无效」与「防护拦截」。
func statusError(httpStatus int, parsed jsontext.Value, isJSON bool) error {
	switch httpStatus {
	case 429:
		return errRateLimited
	case 403:
		authFailed := false
		if isJSON {
			headerStatus, ok := asInt64(objectOf(objectOf(parsed)["header"])["status"])
			authFailed = ok && headerStatus == -1
		}
		if authFailed {
			return errInvalidKey
		}
		// 403 非 JSON = Cloudflare 挑战页；其余 403 形态同归防护拦截。
		return errProtection
	default:
		return fmt.Errorf("SauceNAO 返回异常状态 %d", httpStatus)
	}
}

// parseSuccess 解析 200 响应：header.status != 0 → 业务错误；否则遍历 results。
func parseSuccess(raw jsontext.Value) (*SearchResponse, error) {
	values := objectOf(raw)
	headerValue, hasHeader := values["header"]
	header := objectOf(headerValue)
	if status, ok := asInt64(header["status"]); ok && status != 0 {
		message := "未知错误"
		if text, ok := asString(header["message"]); ok {
			message = text
		}
		return nil, fmt.Errorf("SauceNAO 返回错误：%s", message)
	}

	var quota *Quota
	if hasHeader {
		quota = &Quota{
			ShortLimit: looseStrOr(header["short_limit"], ""),
			LongLimit:  looseStrOr(header["long_limit"], ""),
		}
		if v, ok := asInt64(header["short_remaining"]); ok {
			quota.ShortRemaining = &v
		}
		if v, ok := asInt64(header["long_remaining"]); ok {
			quota.LongRemaining = &v
		}
	}

	items := arrayOf(values["results"])
	results := make([]Result, 0, len(items))
	for _, item := range items {
		results = append(results, parseResult(item))
	}
	return &SearchResponse{Results: results, Quota: quota}, nil
}

// parseResult 解析单条结果（宽容：字段缺失不致命，未知字段忽略）。
func parseResult(item jsontext.Value) Result {
	values := objectOf(item)
	header := objectOf(values["header"])
	data := objectOf(values["data"])

	indexID, _ := asInt64(header["index_id"])
	extURLs := make([]string, 0)
	for _, u := range arrayOf(data["ext_urls"]) {
		if text, ok := asString(u); ok {
			extURLs = append(extURLs, text)
		}
	}

	result := Result{
		IndexID:    indexID,
		IndexName:  stringOr(header["index_name"], ""),
		Similarity: parseSimilarity(header["similarity"]),
		Thumbnail:  stringOr(header["thumbnail"], ""),
		IsPixiv:    indexID == 5 || indexID == 6,
	}
	if id, ok := asInt64(data["pixiv_id"]); ok {
		result.PixivID = &id
	} else if id, ok := extractPixivID(extURLs); ok {
		result.PixivID = &id
	}
	if id, ok := asInt64(data["member_id"]); ok {
		result.MemberID = &id
	} else if id, ok := extractMemberID(extURLs); ok {
		result.MemberID = &id
	}
	if text, ok := looseStr(data["member_name"]); ok {
		result.MemberName = &text
	}
	if text, ok := looseStr(data["title"]); ok {
		result.Title = &text
	}
	if len(extURLs) > 0 {
		result.ExtURL = &extURLs[0]
	}
	return result
}

// parseSimilarity 解析相似度：字符串 trim 后 parseFloat 失败置 0；
// 数字原样；其他 0。
func parseSimilarity(value jsontext.Value) float64 {
	switch value.Kind() {
	case jsontext.KindString:
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return 0
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return 0
		}
		return parsed
	case jsontext.KindNumber:
		var parsed float64
		if err := json.Unmarshal(value, &parsed); err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

// extractPixivID 是 pixiv_id 回退链：旧式 `illust_id=(\d+)` 优先 →
// 新式 `/artworks/(\d+)`；正则顺序即回退链顺序。
func extractPixivID(extURLs []string) (int64, bool) {
	for _, re := range []*regexp.Regexp{reIllustID, reArtworks} {
		for _, url := range extURLs {
			match := re.FindStringSubmatch(url)
			if match == nil {
				continue
			}
			id, err := strconv.ParseInt(match[1], 10, 64)
			if err == nil {
				return id, true
			}
		}
	}
	return 0, false
}

// extractMemberID 是作者 uid 回退：`member.php?id=(\d+)`。
func extractMemberID(extURLs []string) (int64, bool) {
	for _, url := range extURLs {
		match := reMember.FindStringSubmatch(url)
		if match == nil {
			continue
		}
		id, err := strconv.ParseInt(match[1], 10, 64)
		if err == nil {
			return id, true
		}
	}
	return 0, false
}

// --- 宽松 JSON 取值助手（只在 jsontext 原始值上操作，区分字符串 / 数字 / 其他）---

// objectOf 把 JSON 对象视图转为子值映射；非对象返回 nil（nil map 读取安全）。
func objectOf(value jsontext.Value) map[string]jsontext.Value {
	if value.Kind() != jsontext.KindBeginObject {
		return nil
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(value, &object); err != nil {
		return nil
	}
	return object
}

// arrayOf 把 JSON 数组视图转为子值切片；非数组返回 nil。
func arrayOf(value jsontext.Value) []jsontext.Value {
	if value.Kind() != jsontext.KindBeginArray {
		return nil
	}
	var items []jsontext.Value
	if err := json.Unmarshal(value, &items); err != nil {
		return nil
	}
	return items
}

// asString 严格取字符串（数字 / 布尔 / null 都失败）。
func asString(value jsontext.Value) (string, bool) {
	if value.Kind() != jsontext.KindString {
		return "", false
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return "", false
	}
	return text, true
}

// stringOr 取字符串，缺失 / 类型不符回退默认值。
func stringOr(value jsontext.Value, fallback string) string {
	if text, ok := asString(value); ok {
		return text
	}
	return fallback
}

// asInt64 严格取整数（等价 serde_json 的 as_i64：浮点 / 字符串都失败）。
func asInt64(value jsontext.Value) (int64, bool) {
	if value.Kind() != jsontext.KindNumber {
		return 0, false
	}
	var number int64
	if err := json.Unmarshal(value, &number); err != nil {
		return 0, false
	}
	return number, true
}

// looseStr 宽容字符串化：字符串原样、数字转字符串、缺失 / 其他失败
// （quota limit 契约是字符串，防御服务端字段类型漂移）。
func looseStr(value jsontext.Value) (string, bool) {
	switch value.Kind() {
	case jsontext.KindString:
		return asString(value)
	case jsontext.KindNumber:
		text := strings.TrimSpace(string(value))
		if !strings.ContainsAny(text, ".eE") {
			return text, true
		}
		var number float64
		if err := json.Unmarshal(value, &number); err != nil {
			return "", false
		}
		return strconv.FormatFloat(number, 'g', -1, 64), true
	default:
		return "", false
	}
}

// looseStrOr 取值失败时回退默认值。
func looseStrOr(value jsontext.Value, fallback string) string {
	if text, ok := looseStr(value); ok {
		return text
	}
	return fallback
}
