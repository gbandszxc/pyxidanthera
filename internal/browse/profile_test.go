package browse

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

func TestParseUserWorksOrderFallback(t *testing.T) {
	cases := []struct {
		raw  *string
		want UserWorksOrder
	}{
		{nil, UserWorksDesc},
		{new("desc"), UserWorksDesc},
		{new("ASC"), UserWorksDesc},
		{new("时间"), UserWorksDesc},
		{new(""), UserWorksDesc},
		{new("asc"), UserWorksAsc},
	}
	for _, tc := range cases {
		if got := ParseUserWorksOrder(tc.raw); got != tc.want {
			t.Fatalf("ParseUserWorksOrder(%v) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestSliceUserWorksIDsAscAndDesc(t *testing.T) {
	ids := []int64{5, 3, 9, 1, 7}
	batch, total, hasMore := sliceUserWorksIDs(append([]int64(nil), ids...), UserWorksDesc, 1)
	if want := []int64{9, 7, 5, 3, 1}; !reflect.DeepEqual(batch, want) {
		t.Fatalf("desc 批 = %v, want %v", batch, want)
	}
	if total != 5 || hasMore {
		t.Fatalf("total=%d has_more=%v", total, hasMore)
	}
	batch, total, _ = sliceUserWorksIDs(append([]int64(nil), ids...), UserWorksAsc, 1)
	if want := []int64{1, 3, 5, 7, 9}; !reflect.DeepEqual(batch, want) {
		t.Fatalf("asc 批 = %v, want %v", batch, want)
	}
	if total != 5 {
		t.Fatalf("total = %d", total)
	}
	// page 从 1 起：page=0 等价 page=1。
	batch, _, _ = sliceUserWorksIDs(append([]int64(nil), ids...), UserWorksDesc, 0)
	if want := []int64{9, 7, 5, 3, 1}; !reflect.DeepEqual(batch, want) {
		t.Fatalf("page=0 应等价首页: %v", batch)
	}
}

func TestUserWorksPagesSortedBeforeSlicing(t *testing.T) {
	// 确定性乱序的 130 个 id：1..=130 降序后把首 10 个挪到末尾。
	ids := make([]int64, 0, 130)
	for i := int64(130); i >= 1; i-- {
		ids = append(ids, i)
	}
	head := append([]int64(nil), ids[:10]...)
	ids = append(ids[10:], head...)
	all := append([]int64(nil), ids...)
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })

	pages := func(order UserWorksOrder) [][]int64 {
		result := make([][]int64, 0, 3)
		for page := int64(1); page <= 3; page++ {
			batch, _, _ := sliceUserWorksIDs(append([]int64(nil), ids...), order, page)
			result = append(result, batch)
		}
		return result
	}

	desc := pages(UserWorksDesc)
	descAll := make([]int64, 0, 130)
	for i := len(all) - 1; i >= 0; i-- {
		descAll = append(descAll, all[i])
	}
	if !reflect.DeepEqual(desc[0], descAll[:60]) || !reflect.DeepEqual(desc[1], descAll[60:120]) ||
		!reflect.DeepEqual(desc[2], descAll[120:]) {
		t.Fatalf("desc 分批不等于全局降序切片")
	}
	if len(desc[2]) != 10 {
		t.Fatalf("desc 第 3 批 len = %d", len(desc[2]))
	}
	union := append(append(append([]int64(nil), desc[0]...), desc[1]...), desc[2]...)
	sort.Slice(union, func(i, j int) bool { return union[i] < union[j] })
	if !reflect.DeepEqual(union, all) {
		t.Fatalf("desc 各批并集不等于全集")
	}

	asc := pages(UserWorksAsc)
	if !reflect.DeepEqual(asc[0], all[:60]) || !reflect.DeepEqual(asc[1], all[60:120]) ||
		!reflect.DeepEqual(asc[2], all[120:]) {
		t.Fatalf("asc 分批不等于全局升序切片")
	}
	hasMore := func(page int64) bool {
		_, total, more := sliceUserWorksIDs(append([]int64(nil), ids...), UserWorksDesc, page)
		if total != 130 {
			t.Fatalf("total = %d", total)
		}
		return more
	}
	if !hasMore(1) || !hasMore(2) || hasMore(3) {
		t.Fatalf("has_more 边界错误")
	}
}

func TestOrderUserWorksBatch(t *testing.T) {
	entryValue := func(id int64) string {
		return fmt.Sprintf(`{"id":"%d","illustType":0,"userId":"1"}`, id)
	}
	objectBody := "{" + fmt.Sprintf(`"123":%s,"45":%s,"9":%s,"777":%s`,
		entryValue(123), entryValue(45), entryValue(9), entryValue(777)) + "}"
	items := parseUserWorksBatch(bwTestJSON(t, objectBody), "illust")
	before := make([]int64, len(items))
	for i, item := range items {
		before[i] = item.ID
	}
	// 对象形按 key 字符串字典序迭代："123" < "45" < "777" < "9"。
	if want := []int64{123, 45, 777, 9}; !reflect.DeepEqual(before, want) {
		t.Fatalf("对象形解析顺序 = %v, want %v", before, want)
	}
	batch := []int64{123, 45, 9}
	ordered := orderUserWorksBatch(items, batch)
	after := make([]int64, len(ordered))
	for i, item := range ordered {
		after[i] = item.ID
	}
	if want := []int64{123, 45, 9, 777}; !reflect.DeepEqual(after, want) {
		t.Fatalf("重排后 = %v, want %v", after, want)
	}
	if got := orderUserWorksBatch(nil, batch); len(got) != 0 {
		t.Fatalf("空列表应保持空")
	}
	single := []BrowseWorkItem{{ID: 5}}
	if got := orderUserWorksBatch(single, nil); len(got) != 1 || got[0].ID != 5 {
		t.Fatalf("空请求列表应保留条目: %+v", got)
	}

	// 对象形与数组形经重排后顺序逐项相同。
	arrayBody := "[" + entryValue(123) + "," + entryValue(45) + "," + entryValue(9) + "]"
	fromObject := orderUserWorksBatch(parseUserWorksBatch(bwTestJSON(t, objectBody), "illust"), batch)
	fromArray := orderUserWorksBatch(parseUserWorksBatch(bwTestJSON(t, arrayBody), "illust"), batch)
	for i := range batch {
		if fromObject[i].ID != fromArray[i].ID {
			t.Fatalf("两种响应形状重排后不一致: %v vs %v", fromObject[i].ID, fromArray[i].ID)
		}
	}
}

func TestParseUserWorksBatchShapes(t *testing.T) {
	obj := bwTestJSON(t, `{
		"1":{"id":"1","illustType":0,"title":"A"},
		"2":{"id":"2","illustType":1,"title":"B"}
	}`)
	if items := parseUserWorksBatch(obj, "illust"); len(items) != 2 || items[1].Kind != "manga" {
		t.Fatalf("对象形 = %+v", items)
	}
	arr := bwTestJSON(t, `[
		{"id":"9","type":"novel","title":"N","textCount":500},
		{"title":"缺 id 跳过"}
	]`)
	items := parseUserWorksBatch(arr, "novel")
	if len(items) != 1 || items[0].Kind != "novel" || items[0].TextLength == nil || *items[0].TextLength != 500 {
		t.Fatalf("数组形 = %+v", items)
	}
	if items := parseUserWorksBatch(bwTestJSON(t, `"junk"`), "illust"); len(items) != 0 {
		t.Fatalf("非对象/数组应为空: %v", items)
	}
}

func TestParseUserProfileFields(t *testing.T) {
	body := bwTestJSON(t, `{
		"userId":"28640","name":"作者","account":"account_id",
		"image":"https://i.pximg.net/u_50.jpg","imageBig":"https://i.pximg.net/u_170.jpg",
		"commentHtml":"<p>简介</p>","background":"https://i.pximg.net/bg.jpg",
		"following":42,"mypixivCount":7,"isFollowed":true
	}`)
	p := parseUserProfile(28640, body)
	if p.ID != 28640 || p.Name != "作者" || p.PixivID != "account_id" {
		t.Fatalf("profile = %+v", p)
	}
	if p.ProfileImg != "https://i.pximg.net/u_170.jpg" {
		t.Fatalf("imageBig 应优先: %q", p.ProfileImg)
	}
	if p.CommentHTML == nil || *p.CommentHTML != "<p>简介</p>" ||
		p.Background == nil || *p.Background != "https://i.pximg.net/bg.jpg" {
		t.Fatalf("可选字段 = %+v", p)
	}
	if p.FollowingCount == nil || *p.FollowingCount != 42 ||
		p.MypixivCount == nil || *p.MypixivCount != 7 {
		t.Fatalf("计数 = %+v", p)
	}
	if p.IsFollowed == nil || !*p.IsFollowed {
		t.Fatalf("is_followed = %v", p.IsFollowed)
	}
	fallback := parseUserProfile(1, bwTestJSON(t, `{"userId":"1","image":"https://i.pximg.net/u_50.jpg"}`))
	if fallback.ProfileImg != "https://i.pximg.net/u_50.jpg" || fallback.Name != "" || fallback.Background != nil {
		t.Fatalf("回退/缺字段 = %+v", fallback)
	}
	if fallback.IsFollowed != nil {
		t.Fatalf("缺 isFollowed 应为 nil")
	}
	// isFollowed 是严格 bool（字符串形态不识别，对齐 serde Value::as_bool）。
	if p := parseUserProfile(1, bwTestJSON(t, `{"isFollowed":"true"}`)); p.IsFollowed != nil {
		t.Fatalf("字符串 isFollowed 应为 nil: %v", p.IsFollowed)
	}
}

func TestParseProfileAllIDs(t *testing.T) {
	illusts, manga, novels := parseProfileAllIDs(bwTestJSON(t, `{
		"novels":{"111":null,"abc":null,"222":null},
		"illusts":{"1":null,"2":null},
		"manga":{"9":null},
		"novelSeries":[{"id":55,"title":"S1"}]
	}`))
	if want := []int64{1, 2}; !reflect.DeepEqual(illusts, want) {
		t.Fatalf("illusts = %v, want %v", illusts, want)
	}
	if want := []int64{9}; !reflect.DeepEqual(manga, want) {
		t.Fatalf("manga = %v, want %v", manga, want)
	}
	if want := []int64{111, 222}; !reflect.DeepEqual(novels, want) {
		t.Fatalf("novels 非法键应跳过: %v, want %v", novels, want)
	}
	illusts, manga, novels = parseProfileAllIDs(bwTestJSON(t, `{}`))
	if len(illusts) != 0 || len(manga) != 0 || len(novels) != 0 {
		t.Fatalf("空 body 应为空列表")
	}
}
