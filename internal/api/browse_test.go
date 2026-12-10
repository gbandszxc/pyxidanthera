package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/browse"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// stubBrowseCookies 是可切换的登录态读取器。
type stubBrowseCookies struct {
	cookies map[string]string
	err     error
}

func (s *stubBrowseCookies) Load() (map[string]string, error) { return s.cookies, s.err }

// stubBrowseAPI 是领域 API 的测试替身：只实现用例触达的方法，其余方法经嵌入的
// nil 接口调用即 panic（测试失败而非静默通过）。
type stubBrowseAPI struct {
	BrowseDomainAPI

	searchResult  json.RawMessage
	searchErr     error
	searchCalls   int
	userSearchRes json.RawMessage
	userSearchErr error
	userSearchCnt int

	followConfig    pixiv.RecaptchaPageConfig
	followConfigErr error
	followResponses []followResponse
	followCalls     []followCall
}

// followResponse 是 SetUserFollow 的排队返回值。
type followResponse struct {
	value json.RawMessage
	err   error
}

// followCall 记录一次 SetUserFollow 的入参与 token。
type followCall struct {
	id       int64
	followed bool
	restrict int64
	token    *string
}

func (s *stubBrowseAPI) Search(context.Context, string, string, *string, *string, *string, *string, int64, *string) (json.RawMessage, error) {
	s.searchCalls++
	return s.searchResult, s.searchErr
}

func (s *stubBrowseAPI) UserSearch(context.Context, string, *string, bool, int64) (json.RawMessage, error) {
	s.userSearchCnt++
	return s.userSearchRes, s.userSearchErr
}

func (s *stubBrowseAPI) FollowRecaptchaConfig(context.Context) (pixiv.RecaptchaPageConfig, error) {
	return s.followConfig, s.followConfigErr
}

func (s *stubBrowseAPI) SetUserFollow(_ context.Context, id int64, followed bool, restrict int64, token *string) (json.RawMessage, error) {
	s.followCalls = append(s.followCalls, followCall{id: id, followed: followed, restrict: restrict, token: token})
	if len(s.followResponses) == 0 {
		return nil, errors.New("意外的 SetUserFollow 调用")
	}
	response := s.followResponses[0]
	s.followResponses = s.followResponses[1:]
	return response.value, response.err
}

// stubBrowseMinter 是 reCAPTCHA 铸造器替身。
type stubBrowseMinter struct {
	token    string
	err      error
	siteKeys []string
}

func (s *stubBrowseMinter) MintFollowToken(_ context.Context, siteKey string) (string, error) {
	s.siteKeys = append(s.siteKeys, siteKey)
	return s.token, s.err
}

// badRequestErr 复刻 classifyStatus 的 HTTP 400（pixiv.IsBadRequest 唯一识别形态）。
func badRequestErr() error {
	return &pixiv.PixivError{Kind: pixiv.KindClient, Detail: "HTTP 400"}
}

func loggedInCookies() *stubBrowseCookies {
	return &stubBrowseCookies{cookies: map[string]string{"PHPSESSID": "sess"}}
}

func followOK() followResponse {
	return followResponse{value: json.RawMessage(`{"is_followed":true}`)}
}

// TestBrowseLoginGuardVerbatim 保护登录守卫文案逐字透传（前端以「登录」关键字
// 识别并弹登录窗）以及未登录不触达领域层。
func TestBrowseLoginGuardVerbatim(t *testing.T) {
	ctx := context.Background()
	stub := &stubBrowseAPI{}
	cases := []struct {
		name    string
		cookies *stubBrowseCookies
	}{
		{name: "凭据为空", cookies: &stubBrowseCookies{}},
		{name: "PHPSESSID 缺失", cookies: &stubBrowseCookies{cookies: map[string]string{"other": "x"}}},
		{name: "PHPSESSID 为空串", cookies: &stubBrowseCookies{cookies: map[string]string{"PHPSESSID": ""}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := NewBrowse(WithBrowseCookies(tc.cookies), WithBrowseAPI(stub))
			_, err := service.HomeFeed(ctx)
			if err == nil {
				t.Fatal("未登录应返回错误")
			}
			if err.Error() != browse.NotLoggedIn {
				t.Fatalf("错误文案 = %q，期望 %q", err.Error(), browse.NotLoggedIn)
			}
			if !strings.Contains(err.Error(), "登录") {
				t.Fatalf("错误文案缺少「登录」关键字（前端无法识别）: %q", err.Error())
			}
		})
	}

	// 凭据读取失败原样透传（Rust 用 `?` 返回凭据存储的中文错误）。
	service := NewBrowse(
		WithBrowseCookies(&stubBrowseCookies{err: errors.New("读取登录态失败: 存储损坏")}),
		WithBrowseAPI(stub),
	)
	if _, err := service.HomeFeed(ctx); err == nil || err.Error() != "读取登录态失败: 存储损坏" {
		t.Fatalf("凭据错误 = %v，期望原样透传", err)
	}

	// 未注入 Cookie 读取器：保留「尚未装配」。
	if _, err := NewBrowse().HomeFeed(ctx); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("无依赖 HomeFeed = %v，期望「尚未装配」", err)
	}
}

// TestBrowseValidationPrecedesLogin 保护参数粗校验先于登录守卫执行：未装配 /
// 未登录也必须先暴露参数错误，且文案与 Rust 逐字一致。
func TestBrowseValidationPrecedesLogin(t *testing.T) {
	ctx := context.Background()
	assertErr := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatalf("期望错误 %q，实际成功", want)
		}
		if err.Error() != want {
			t.Fatalf("错误文案 = %q，期望 %q", err.Error(), want)
		}
	}

	limitZero := int64(0)
	limit31 := int64(31)
	limit101 := int64(101)
	tooLong := strings.Repeat("字", 141)
	comment := "评论"
	blank := "   "
	badStamp := "abc"
	userID := int64(7)
	sixtyOne := make([]int64, 61)
	for i := range sixtyOne {
		sixtyOne[i] = int64(i + 1)
	}
	date := "2026-1-1"

	// 全部用零依赖服务：校验通过才会落到「尚未装配」分支。
	service := NewBrowse()
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"频道类型", func() error { _, err := service.Channel(ctx, "video", nil); return err }, "不支持的频道类型: video"},
		{"频道模式", func() error {
			mode := "safe"
			_, err := service.Channel(ctx, "illust", &mode)
			return err
		}, "不支持的频道模式: safe"},
		{"追更类型", func() error { _, err := service.Watchlist(ctx, "illust"); return err }, "不支持的追更类型: illust"},
		{"动态类型", func() error { _, err := service.FollowLatest(ctx, "manga", "all", 1); return err }, "不支持的类型: manga（仅 illust|novel）"},
		{"动态模式", func() error { _, err := service.FollowLatest(ctx, "illust", "normal", 1); return err }, "不支持的过滤模式: normal"},
		{"动态页码", func() error { _, err := service.FollowLatest(ctx, "illust", "all", 0); return err }, "页码必须从 1 开始"},
		{"搜索空词", func() error { _, err := service.Search(ctx, "illust", "  ", nil, nil, nil, nil, 1, nil); return err }, "搜索词不能为空"},
		{"搜索类型", func() error { _, err := service.Search(ctx, "video", "猫", nil, nil, nil, nil, 1, nil); return err }, "不支持的搜索类型: video"},
		{"搜索模式", func() error {
			mode := "normal"
			_, err := service.Search(ctx, "illust", "猫", nil, &mode, nil, nil, 1, nil)
			return err
		}, "不支持的过滤模式: normal"},
		{"搜索页码", func() error { _, err := service.Search(ctx, "illust", "猫", nil, nil, nil, nil, 0, nil); return err }, "页码必须从 1 开始"},
		{"用户搜索空词", func() error { _, err := service.UserSearch(ctx, " ", nil, nil, 1); return err }, "搜索词不能为空"},
		{"用户搜索页码", func() error { _, err := service.UserSearch(ctx, "画师", nil, nil, 0); return err }, "页码必须从 1 开始"},
		{"计数类型", func() error { _, err := service.WorkCounts(ctx, "video", []int64{1}); return err }, "不支持的搜索类型: video"},
		{"计数空表", func() error { _, err := service.WorkCounts(ctx, "illust", nil); return err }, "作品 ID 列表不能为空"},
		{"计数超限", func() error { _, err := service.WorkCounts(ctx, "illust", sixtyOne); return err }, "单次最多查询 60 个作品（收到 61）"},
		{"计数非法 id", func() error { _, err := service.WorkCounts(ctx, "illust", []int64{1, 0}); return err }, "作品 ID 必须为正整数"},
		{"排行类型", func() error { _, err := service.Ranking(ctx, "video", "daily", 1, nil); return err }, "不支持的排行榜类型: video"},
		{"排行模式", func() error { _, err := service.Ranking(ctx, "illust", "male", 1, nil); return err }, "不支持的排行榜模式: male"},
		{"排行日期", func() error { _, err := service.Ranking(ctx, "illust", "daily", 1, &date); return err }, "date 格式应为 yyyymmdd: 2026-1-1"},
		{"排行页码", func() error { _, err := service.Ranking(ctx, "illust", "daily", 0, nil); return err }, "页码必须从 1 开始"},
		{"详情类型", func() error { _, err := service.WorkDetail(ctx, "video", 1); return err }, "不支持的作品类型: video"},
		{"详情 id", func() error { _, err := service.WorkDetail(ctx, "illust", 0); return err }, "作品 ID 必须为正整数"},
		{"相关 id", func() error { _, err := service.Related(ctx, "illust", -1, nil); return err }, "作品 ID 必须为正整数"},
		{"相关 limit 下界", func() error { _, err := service.Related(ctx, "illust", 1, &limitZero); return err }, "limit 必须在 1~30 之间"},
		{"相关 limit 上界", func() error { _, err := service.Related(ctx, "illust", 1, &limit31); return err }, "limit 必须在 1~30 之间"},
		{"作者 id", func() error { _, err := service.UserProfile(ctx, 0); return err }, "用户 ID 必须为正整数"},
		{"关注 id", func() error { _, err := service.UserFollow(ctx, 0, true); return err }, "用户 ID 必须为正整数"},
		{"作者作品 id", func() error { _, err := service.UserWorks(ctx, 0, "illust", 1, nil); return err }, "用户 ID 必须为正整数"},
		{"作者作品类型", func() error { _, err := service.UserWorks(ctx, 1, "ugoira", 1, nil); return err }, "不支持的作品类型: ugoira"},
		{"作者作品页码", func() error { _, err := service.UserWorks(ctx, 1, "illust", 0, nil); return err }, "页码必须从 1 开始"},
		{"系列 id", func() error { _, err := service.NovelSeries(ctx, 0, nil); return err }, "系列 ID 必须为正整数"},
		{"系列游标", func() error {
			negative := int64(-1)
			_, err := service.NovelSeries(ctx, 1, &negative)
			return err
		}, "last_order 不能为负数"},
		{"插画系列页码", func() error { _, err := service.IllustSeries(ctx, 1, 0); return err }, "页码必须从 1 开始"},
		{"评论类型", func() error { _, err := service.WorkComments(ctx, "ugoira", 1, 0); return err }, "不支持的作品类型: ugoira"},
		{"评论 id", func() error { _, err := service.WorkComments(ctx, "illust", 0, 0); return err }, "作品 ID 必须为正整数"},
		{"评论 offset", func() error { _, err := service.WorkComments(ctx, "illust", 1, -1); return err }, "offset 不能为负数"},
		{"回复评论 id", func() error { _, err := service.CommentReplies(ctx, "illust", " ", 1); return err }, "评论 ID 不能为空"},
		{"回复页码", func() error { _, err := service.CommentReplies(ctx, "illust", "1", 0); return err }, "页码必须从 1 开始"},
		{"发评论缺正文", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, nil, nil, nil); return err }, "评论内容不能为空"},
		{"发评论空白正文", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, &blank, nil, nil); return err }, "评论内容不能为空"},
		{"发评论超长", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, &tooLong, nil, nil); return err }, "评论内容不能超过 140 字"},
		{"发评论二选一", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, &comment, &badStamp, nil); return err }, "评论内容与表情贴图只能二选一"},
		{"发评论贴图非法", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, nil, &badStamp, nil); return err }, "表情贴图 ID 无效"},
		{"发评论作者 id", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 0, &comment, nil, nil); return err }, "作者 ID 必须为正整数"},
		{"发评论回复目标", func() error { _, err := service.CommentAdd(ctx, "illust", 1, 2, &comment, nil, &blank); return err }, "回复目标评论 ID 不能为空"},
		{"收藏类型", func() error { _, err := service.BookmarkList(ctx, "manga", "show", nil, 0, nil, nil); return err }, "不支持的收藏类型: manga"},
		{"收藏可见范围", func() error { _, err := service.BookmarkList(ctx, "illust", "all", nil, 0, nil, nil); return err }, "不支持的可见范围: all"},
		{"收藏 offset", func() error { _, err := service.BookmarkList(ctx, "illust", "show", nil, -1, nil, nil); return err }, "offset 不能为负数"},
		{"收藏 limit 上界", func() error {
			_, err := service.BookmarkList(ctx, "illust", "show", nil, 0, &limit101, nil)
			return err
		}, "limit 必须在 1~100 之间"},
		{"他人私密收藏", func() error { _, err := service.BookmarkList(ctx, "illust", "hide", nil, 0, nil, &userID); return err }, "他人收藏仅支持 rest=show（私密收藏仅本人可见）"},
		{"收藏标签类型", func() error { _, err := service.BookmarkTags(ctx, "manga"); return err }, "不支持的收藏类型: manga"},
		{"添加收藏 id", func() error { _, err := service.BookmarkAdd(ctx, "illust", 0, 0, nil); return err }, "作品 ID 必须为正整数"},
		{"添加收藏 restrict", func() error { _, err := service.BookmarkAdd(ctx, "illust", 1, 2, nil); return err }, "restrict 只能是 0（公开）或 1（非公开）: 2"},
		{"取消收藏 id", func() error { _, err := service.BookmarkRemove(ctx, "illust", 1, " "); return err }, "收藏 ID 不能为空"},
		{"动图 id", func() error { _, err := service.UgoiraFrames(ctx, 0); return err }, "作品 ID 必须为正整数"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertErr(t, tc.call(), tc.want) })

		// 确保这些错误不是「尚未装配」。
		if err := tc.call(); err != nil && strings.Contains(err.Error(), "尚未装配") {
			t.Fatalf("%s: 参数校验未先于装配检查执行", tc.name)
		}
	}

	// 参数合法时零依赖服务回落到「尚未装配」。
	if _, err := service.Channel(ctx, "illust", nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("合法参数 Channel = %v，期望「尚未装配」", err)
	}
}

// TestBrowseUserFollowOrchestration 保护 ADR 0055 的关注编排状态机：
// 配置要求 / 400 回退重试 / 铸 token 失败与重试仍 400 的引导文案。
func TestBrowseUserFollowOrchestration(t *testing.T) {
	ctx := context.Background()
	guidance := browse.UserFollowRecaptchaGuidanceError().Error()
	requiresToken := true
	notRequired := false

	cases := []struct {
		name        string
		followed    bool
		config      pixiv.RecaptchaPageConfig
		configErr   error
		responses   []followResponse
		mintToken   string
		mintErr     error
		wantErr     string
		wantCalls   int
		wantTokened []bool
		wantMinted  int
	}{
		{
			name:      "配置要求先铸 token 直发成功",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{SiteKey: "site-key", FollowRequiresToken: &requiresToken},
			responses: []followResponse{followOK()},
			mintToken: "tok-1",
			wantCalls: 1, wantTokened: []bool{true}, wantMinted: 1,
		},
		{
			name:      "配置获取失败不阻塞直发",
			followed:  true,
			configErr: errors.New("配置获取失败"),
			responses: []followResponse{followOK()},
			wantCalls: 1, wantTokened: []bool{false},
		},
		{
			name:      "400 后铸 token 重试成功",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{SiteKey: "site-key", FollowRequiresToken: &notRequired},
			responses: []followResponse{{err: badRequestErr()}, followOK()},
			mintToken: "tok-2",
			wantCalls: 2, wantTokened: []bool{false, true}, wantMinted: 1,
		},
		{
			name:      "重试仍 400 回退引导文案",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{FollowRequiresToken: &notRequired},
			responses: []followResponse{{err: badRequestErr()}, {err: badRequestErr()}},
			mintToken: "tok-3",
			wantErr:   guidance,
			wantCalls: 2, wantTokened: []bool{false, true}, wantMinted: 1,
		},
		{
			name:      "首次 400 铸 token 失败回退引导文案",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{FollowRequiresToken: &notRequired},
			responses: []followResponse{{err: badRequestErr()}},
			mintErr:   errors.New("人机验证窗口已关闭"),
			wantErr:   guidance,
			wantCalls: 1, wantTokened: []bool{false}, wantMinted: 1,
		},
		{
			name:      "配置要求但铸 token 失败回退引导文案",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{SiteKey: "site-key", FollowRequiresToken: &requiresToken},
			mintErr:   errors.New("无法从 pixiv 页面解析 recaptcha site key"),
			wantErr:   guidance,
			wantCalls: 0, wantMinted: 1,
		},
		{
			name:      "非 400 错误原样透传",
			followed:  true,
			config:    pixiv.RecaptchaPageConfig{FollowRequiresToken: &notRequired},
			responses: []followResponse{{err: &pixiv.PixivError{Kind: pixiv.KindServer}}},
			wantErr:   (&pixiv.PixivError{Kind: pixiv.KindServer}).Error(),
			wantCalls: 1, wantTokened: []bool{false},
		},
		{
			name:      "取消关注不铸 token 不取配置",
			followed:  false,
			responses: []followResponse{{value: json.RawMessage(`{"type":"bookuser"}`)}},
			wantCalls: 1, wantTokened: []bool{false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubBrowseAPI{
				followConfig:    tc.config,
				followConfigErr: tc.configErr,
				followResponses: append([]followResponse(nil), tc.responses...),
			}
			minter := &stubBrowseMinter{token: tc.mintToken, err: tc.mintErr}
			service := NewBrowse(
				WithBrowseCookies(loggedInCookies()),
				WithBrowseAPI(stub),
				WithBrowseTokenMinter(minter),
			)
			value, err := service.UserFollow(ctx, 42, tc.followed)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("错误 = %v，期望 %q", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("UserFollow 失败: %v", err)
				}
				if len(value) == 0 {
					t.Fatal("成功应返回 JSON")
				}
			}
			if len(stub.followCalls) != tc.wantCalls {
				t.Fatalf("SetUserFollow 调用 %d 次，期望 %d 次: %+v", len(stub.followCalls), tc.wantCalls, stub.followCalls)
			}
			for i, call := range stub.followCalls {
				if call.id != 42 || call.followed != tc.followed || call.restrict != 0 {
					t.Fatalf("第 %d 次调用参数 = %+v", i+1, call)
				}
				if (call.token != nil) != tc.wantTokened[i] {
					t.Fatalf("第 %d 次调用带 token = %v，期望 %v", i+1, call.token != nil, tc.wantTokened[i])
				}
			}
			if len(minter.siteKeys) != tc.wantMinted {
				t.Fatalf("铸造 %d 次，期望 %d 次", len(minter.siteKeys), tc.wantMinted)
			}
		})
	}

	// 测试钩子：强制铸造跳过首次直发。
	t.Setenv("PIXIV_TOOL_FORCE_RECAPTCHA_MINT", "1")
	stub := &stubBrowseAPI{
		followConfig:    pixiv.RecaptchaPageConfig{FollowRequiresToken: &notRequired},
		followResponses: []followResponse{followOK()},
	}
	minter := &stubBrowseMinter{token: "tok-forced"}
	service := NewBrowse(WithBrowseCookies(loggedInCookies()), WithBrowseAPI(stub), WithBrowseTokenMinter(minter))
	if _, err := service.UserFollow(ctx, 7, true); err != nil {
		t.Fatalf("强制铸造关注失败: %v", err)
	}
	if len(stub.followCalls) != 1 || stub.followCalls[0].token == nil || *stub.followCalls[0].token != "tok-forced" {
		t.Fatalf("强制铸造应首跳直发并带 token: %+v", stub.followCalls)
	}
}

// TestBrowseSearchHistoryRecording 保护第一页成功才记录搜索历史（翻页、失败不
// 记录），以及落库字段（trim、默认 s_mode、creatorOnly 缺省 true）。
func TestBrowseSearchHistoryRecording(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	stub := &stubBrowseAPI{
		searchResult:  json.RawMessage(`{"items":[]}`),
		userSearchRes: json.RawMessage(`{"items":[]}`),
	}
	service := NewBrowse(
		WithBrowseCookies(loggedInCookies()),
		WithBrowseAPI(stub),
		WithBrowseDB(db),
	)

	mode := "safe"
	if _, err := service.Search(ctx, "illust", "  猫  ", nil, &mode, nil, nil, 1, nil); err != nil {
		t.Fatalf("Search: %v", err)
	}
	rows, err := db.ListBrowseSearchHistory(ctx, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("第一页成功应记录 1 条: rows=%+v err=%v", rows, err)
	}
	row := rows[0]
	if row.Word != "猫" || row.Kind != "illust" || row.Mode != "safe" || row.Order != "" ||
		row.SMode != "" || row.UsersIRI != "" || !row.CreatorOnly {
		t.Fatalf("作品搜索历史字段错误: %+v", row)
	}

	// 翻页与失败都不记录。
	if _, err := service.Search(ctx, "illust", "猫", nil, &mode, nil, nil, 2, nil); err != nil {
		t.Fatalf("第二页 Search: %v", err)
	}
	stub.searchErr = &pixiv.PixivError{Kind: pixiv.KindServer}
	if _, err := service.Search(ctx, "illust", "狗", nil, nil, nil, nil, 1, nil); err == nil {
		t.Fatal("失败搜索应返回错误")
	}
	stub.searchErr = nil
	if rows, err = db.ListBrowseSearchHistory(ctx, 10); err != nil || len(rows) != 1 {
		t.Fatalf("翻页 / 失败不应记录: rows=%+v err=%v", rows, err)
	}

	// 用户搜索：s_mode 缺省 s_usr，creator_only 缺省 true。
	if _, err := service.UserSearch(ctx, " 画师 ", nil, nil, 1); err != nil {
		t.Fatalf("UserSearch: %v", err)
	}
	rows, err = db.ListBrowseSearchHistory(ctx, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("用户搜索应记录: rows=%+v err=%v", rows, err)
	}
	userRow := rows[0]
	if userRow.Word != "画师" || userRow.Kind != "user" || userRow.SMode != "s_usr" || !userRow.CreatorOnly {
		t.Fatalf("用户搜索历史字段错误: %+v", userRow)
	}

	// 显式 creator_only=false 与 s_mode 覆写。
	explicitMode := "s_usr_full"
	creatorOnly := false
	if _, err := service.UserSearch(ctx, "画师2", &explicitMode, &creatorOnly, 1); err != nil {
		t.Fatalf("UserSearch(显式): %v", err)
	}
	rows, err = db.ListBrowseSearchHistory(ctx, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if rows[0].SMode != "s_usr_full" || rows[0].CreatorOnly {
		t.Fatalf("显式用户搜索字段错误: %+v", rows[0])
	}
}

// TestBrowseUgoiraFramesGuard 保护动图帧命令的登录守卫与依赖顺序（id 校验 →
// 登录守卫 → 帧管线）。
func TestBrowseUgoiraFramesGuard(t *testing.T) {
	ctx := context.Background()
	service := NewBrowse(WithBrowseCookies(loggedInCookies()))
	if _, err := service.UgoiraFrames(ctx, 5); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("未注入帧管线 = %v，期望「尚未装配」", err)
	}

	unlogged := NewBrowse(WithBrowseCookies(&stubBrowseCookies{}))
	if _, err := unlogged.UgoiraFrames(ctx, 5); err == nil || err.Error() != browse.NotLoggedIn {
		t.Fatalf("未登录 = %v，期望登录守卫文案", err)
	}
}

// TestBrowseLoginGuardPassesThroughToDomain 保护已登录时领域层的原始返回与错误
// 透传（绑定层不做二次包装）。
func TestBrowseLoginGuardPassesThroughToDomain(t *testing.T) {
	ctx := context.Background()
	raw := json.RawMessage(`{"bookmarkId":"1"}`)
	stub := &stubBrowseAPI{}
	stub.searchResult = raw
	service := NewBrowse(WithBrowseCookies(loggedInCookies()), WithBrowseAPI(stub))
	value, err := service.Search(ctx, "illust", "猫", nil, nil, nil, nil, 1, nil)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if string(value) != string(raw) {
		t.Fatalf("返回 = %s，期望原样透传 %s", value, raw)
	}
}
