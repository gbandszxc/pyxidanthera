package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pixiv-tool/internal/agent"
	"github.com/gbandszxc/pixiv-tool/internal/browse"
	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/llm"
	"github.com/gbandszxc/pixiv-tool/internal/paths"
	"github.com/gbandszxc/pixiv-tool/internal/store"
	"github.com/gbandszxc/pixiv-tool/internal/translation"
)

// newTranslationFixture 组装离线领域服务：临时目录 + 固定 Key，不读写真实凭据
// 与用户数据。
func newTranslationFixture(t *testing.T, settings *config.Settings) (*Translation, paths.Paths) {
	t.Helper()
	appPaths := paths.Paths{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	if settings == nil {
		settings = config.Default()
	}
	key := "sk-test-only"
	service := translation.ForTests(appPaths, settings, nil, &key, nil)
	return NewTranslation(
		WithTranslationService(service),
		WithTranslationKeyReader(translation.NewFixedCredentials("")),
	), appPaths
}

// translationStartedSettings 返回能通过 Start 前置校验的设置（不发起网络请求）。
func translationStartedSettings() *config.Settings {
	settings := config.Default()
	settings.TranslationAPIURL = "https://api.example.com/v1"
	settings.TranslationModel = "test-model"
	settings.TranslationTargetLanguage = "zh-CN"
	settings.Language = "zh-CN"
	return settings
}

// TestTranslationUnassembled 保护「无参构造合法」契约：22 个方法都必须返回
// 统一的中文「尚未装配」错误，而不是 panic 或零值成功。
func TestTranslationUnassembled(t *testing.T) {
	service := NewTranslation()
	ctx := context.Background()
	novel := contract.NovelInput{}
	probe := contract.TranslationProbe{}
	checks := []struct {
		name string
		call func() error
	}{
		{"Start", func() error { _, err := service.Start(ctx, novel, false); return err }},
		{"Jobs", func() error { _, err := service.Jobs(ctx); return err }},
		{"Status", func() error { _, err := service.Status(ctx, "job"); return err }},
		{"Result", func() error { _, err := service.Result(ctx, 1); return err }},
		{"Export", func() error { _, err := service.Export(ctx, 1, []string{"txt"}); return err }},
		{"ExportSeries", func() error { _, err := service.ExportSeries(ctx, 1, []string{"txt"}); return err }},
		{"Confirm", func() error { return service.Confirm(ctx, "job", nil, "") }},
		{"Pause", func() error { return service.Pause(ctx, "job") }},
		{"Resume", func() error { return service.Resume(ctx, "job") }},
		{"SkipChunks", func() error { return service.SkipChunks(ctx, "job", nil) }},
		{"GrantBudget", func() error { _, err := service.GrantBudget(ctx, "job", 1); return err }},
		{"Cancel", func() error { return service.Cancel(ctx, "job") }},
		{"Delete", func() error { return service.Delete(ctx, "job") }},
		{"Preview", func() error { _, err := service.Preview(ctx, "job", "chunk"); return err }},
		{"Constraints", func() error { _, err := service.Constraints(ctx, "job"); return err }},
		{"Issues", func() error { _, err := service.Issues(ctx, "job"); return err }},
		{"SetDiagnostic", func() error { _, err := service.SetDiagnostic(ctx, true); return err }},
		{"DiagnosticStatus", func() error { _, err := service.DiagnosticStatus(ctx); return err }},
		{"Diagnostics", func() error { _, err := service.Diagnostics(ctx); return err }},
		{"Get", func() error { _, err := service.Get(ctx, novel); return err }},
		{"Models", func() error { _, err := service.Models(ctx, probe); return err }},
		{"Test", func() error { return service.Test(ctx, probe) }},
	}
	if len(checks) != 22 {
		t.Fatalf("契约方法数 = %d，期望 22", len(checks))
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			err := check.call()
			if err == nil {
				t.Fatal("未装配时返回 nil，期望「尚未装配」错误")
			}
			if err.Error() != "pixiv-tool：翻译服务尚未装配" {
				t.Fatalf("错误文案 = %q", err.Error())
			}
		})
	}
}

// TestTranslationStartAlreadyTargetLanguage 保护「原文已是目标语言」的空快照
// 形状：不创建 Job（job_id 空、seq 0），StartResponse 同时给出布尔标记。
func TestTranslationStartAlreadyTargetLanguage(t *testing.T) {
	service, _ := newTranslationFixture(t, translationStartedSettings())
	response, err := service.Start(context.Background(), contract.NovelInput{
		NovelID: 42,
		Title:   "测试小说",
		Tags:    []string{},
		Content: "第一页的内容。\n[newpage]\n第二页的内容。",
	}, false)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !response.AlreadyTargetLanguage || !response.Job.AlreadyTargetLanguage {
		t.Fatalf("already_target_language 未置位: %+v", response)
	}
	if response.Job.JobID != "" || response.Job.Seq != 0 {
		t.Fatalf("空快照形状错误: job_id=%q seq=%d", response.Job.JobID, response.Job.Seq)
	}
	if response.Job.State != contract.JobStateCompleted || response.Job.Phase != contract.PhasePublish {
		t.Fatalf("状态 = %s/%s，期望 completed/publish", response.Job.State, response.Job.Phase)
	}
	if response.Job.Message != "already_target_language" {
		t.Fatalf("message = %q", response.Job.Message)
	}
	if response.Job.TargetLanguage != "zh-CN" {
		t.Fatalf("target_language = %q", response.Job.TargetLanguage)
	}
	if response.Job.NovelID != 42 || response.Job.Counts.Pages != 2 {
		t.Fatalf("小说 / 页数 = %d/%d", response.Job.NovelID, response.Job.Counts.Pages)
	}
	raw, err := jsonv2.Marshal(response)
	if err != nil {
		t.Fatalf("序列化 StartResponse: %v", err)
	}
	if !strings.Contains(string(raw), `"job_id":""`) || !strings.Contains(string(raw), `"seq":0`) {
		t.Fatalf("线上形状缺少空 job_id / seq 0: %s", raw)
	}
}

// TestTranslationGetLegacyBook 保护 v1 只读缓存读取：输入校验逐字文案、无缓存
// 时的空书形状（terms / pages 是空集合而非 null）、有缓存时的投影。
func TestTranslationGetLegacyBook(t *testing.T) {
	service, appPaths := newTranslationFixture(t, nil)
	ctx := context.Background()

	if _, err := service.Get(ctx, contract.NovelInput{NovelID: 0}); err == nil ||
		err.Error() != "小说翻译输入无效或过大" {
		t.Fatalf("非法输入未拒绝: %v", err)
	}
	if _, err := service.Get(ctx, contract.NovelInput{
		NovelID: 7,
		Tags:    []string{strings.Repeat("t", 1025)},
	}); err == nil || err.Error() != "小说翻译输入无效或过大" {
		t.Fatalf("超长标签未拒绝: %v", err)
	}

	book, err := service.Get(ctx, contract.NovelInput{NovelID: 7})
	if err != nil {
		t.Fatalf("Get 空缓存: %v", err)
	}
	raw, err := jsonv2.Marshal(book)
	if err != nil {
		t.Fatalf("序列化空书: %v", err)
	}
	if want := `{"bible":{"style":"","terms":[]},"pages":{}}`; string(raw) != want {
		t.Fatalf("空书形状 = %s，期望 %s", raw, want)
	}

	dir := filepath.Join(appPaths.DataDir, "translations", "7")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("创建 v1 缓存目录: %v", err)
	}
	bookJSON := `{"bible":{"style":"简明","terms":[{"source":"甲","translation":"A","kind":"name","aliases":["a"],"notes":""}]},"pages":{"2":[{"line":7,"text":"译文"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "abc.json"), []byte(bookJSON), 0o644); err != nil {
		t.Fatalf("写入 v1 缓存: %v", err)
	}
	book, err = service.Get(ctx, contract.NovelInput{NovelID: 7})
	if err != nil {
		t.Fatalf("Get 有缓存: %v", err)
	}
	if book.Bible.Style != "简明" || len(book.Bible.Terms) != 1 || book.Bible.Terms[0].Translation != "A" {
		t.Fatalf("bible 投影错误: %+v", book.Bible)
	}
	lines := book.Pages[2]
	if len(lines) != 1 || lines[0].Line != 7 || lines[0].Text != "译文" {
		t.Fatalf("pages 投影错误: %+v", book.Pages)
	}
}

// fakeTranslationSeriesExporter 记录调用并按预设返回系列导出结果（不联网）。
type fakeTranslationSeriesExporter struct {
	outcome     translation.SeriesExportOutcome
	err         error
	calls       int
	gotAPI      *browse.API
	gotSeriesID int64
	gotFormats  []string
}

func (f *fakeTranslationSeriesExporter) ExportSeries(
	ctx context.Context,
	api *browse.API,
	seriesID int64,
	formats []string,
) (translation.SeriesExportOutcome, error) {
	f.calls++
	f.gotAPI = api
	f.gotSeriesID = seriesID
	f.gotFormats = append([]string(nil), formats...)
	return f.outcome, f.err
}

// fakeCookieLoader 是登录态读取器的固定实现（测试不碰真实凭据）。
type fakeCookieLoader struct {
	cookies map[string]string
	err     error
}

func (f fakeCookieLoader) Load() (map[string]string, error) { return f.cookies, f.err }

// TestTranslationExportSeriesOutcomes 保护系列导出的两种成功通道形状：
// 已写出 → JSON 路径数组；不完整 → 结构化 translation_incomplete 载荷；
// 错误原样透传；未登录在联网前被拒绝。
func TestTranslationExportSeriesOutcomes(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	ctx := context.Background()

	written := &fakeTranslationSeriesExporter{outcome: translation.SeriesExportOutcome{
		Kind:  translation.SeriesExportWritten,
		Paths: []string{"/tmp/标题_88_CN.txt", "/tmp/标题_88_CN.md"},
	}}
	service.seriesExporter = written
	raw, err := service.ExportSeries(ctx, 88, []string{"txt", "md"})
	if err != nil {
		t.Fatalf("ExportSeries(Written): %v", err)
	}
	if want := `["/tmp/标题_88_CN.txt","/tmp/标题_88_CN.md"]`; string(raw) != want {
		t.Fatalf("Written 载荷 = %s，期望 %s", raw, want)
	}
	if written.calls != 1 || written.gotSeriesID != 88 ||
		len(written.gotFormats) != 2 || written.gotFormats[0] != "txt" || written.gotFormats[1] != "md" {
		t.Fatalf("领域调用参数错误: %+v", written)
	}

	incomplete := &fakeTranslationSeriesExporter{outcome: translation.SeriesExportOutcome{
		Kind:    translation.SeriesExportIncomplete,
		Message: "第 2 话缺少简体中文译文",
	}}
	service.seriesExporter = incomplete
	raw, err = service.ExportSeries(ctx, 88, []string{"txt"})
	if err != nil {
		t.Fatalf("ExportSeries(Incomplete): %v", err)
	}
	want := `{"error":{"code":"translation_incomplete","field":"seriesId","message":"第 2 话缺少简体中文译文"}}`
	if string(raw) != want {
		t.Fatalf("Incomplete 载荷 = %s，期望 %s", raw, want)
	}

	failed := &fakeTranslationSeriesExporter{err: errors.New("获取系列目录失败：网络不可用")}
	service.seriesExporter = failed
	if _, err := service.ExportSeries(ctx, 88, []string{"txt"}); err == nil ||
		err.Error() != "获取系列目录失败：网络不可用" {
		t.Fatalf("领域错误未透传: %v", err)
	}

	guarded := &fakeTranslationSeriesExporter{outcome: translation.SeriesExportOutcome{
		Kind:  translation.SeriesExportWritten,
		Paths: []string{"/tmp/never.txt"},
	}}
	service.seriesExporter = guarded
	service.cookies = fakeCookieLoader{cookies: map[string]string{"PHPSESSID": ""}}
	if _, err := service.ExportSeries(ctx, 88, []string{"txt"}); err == nil ||
		err.Error() != browse.NotLoggedIn {
		t.Fatalf("未登录未拒绝: %v", err)
	}
	if guarded.calls != 0 {
		t.Fatalf("未登录仍调用了领域导出 %d 次", guarded.calls)
	}

	// 浏览 API 提供者每次调用重新解析（登录 / 切号后不会用到过期客户端）。
	service.cookies = nil
	providerCalls := 0
	service.browseProvider = func() (*browse.API, error) {
		providerCalls++
		return nil, nil
	}
	service.seriesExporter = written
	written.calls = 0
	if _, err := service.ExportSeries(ctx, 88, []string{"txt"}); err != nil {
		t.Fatalf("ExportSeries(provider): %v", err)
	}
	if providerCalls != 1 || written.calls != 1 {
		t.Fatalf("provider / 领域调用次数 = %d/%d", providerCalls, written.calls)
	}
	service.browseProvider = func() (*browse.API, error) {
		return nil, errors.New("未登录或登录态已失效，请先登录")
	}
	if _, err := service.ExportSeries(ctx, 88, []string{"txt"}); err == nil ||
		err.Error() != browse.NotLoggedIn {
		t.Fatalf("provider 错误未透传: %v", err)
	}
}

// TestTranslationExportNaming 保护译文导出的离线命名解析（Rust 命令层逻辑）：
// novels 完整行 → 模板命名（page_count 缺省 1、作者名缺省空）；否则浏览历史
// 标题 → 现行命名；都没有 → nil（空标题兜底）。
func TestTranslationExportNaming(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	service.db = db

	if naming := service.exportNaming(ctx, 5); naming != nil {
		t.Fatalf("无本地记录时 = %+v，期望 nil", naming)
	}

	if err := db.RecordBrowseHistory(ctx, &store.BrowseHistoryEntry{
		Kind: "novel", WorkID: 5, Title: "浏览标题", AuthorID: 1,
		AuthorName: "作者", PageCount: 3, VisitedAt: "2026-01-01T00:00:00.000000Z",
	}); err != nil {
		t.Fatalf("写入浏览历史: %v", err)
	}
	naming := service.exportNaming(ctx, 5)
	if naming == nil || naming.Templated || naming.Meta.NovelID != 5 ||
		naming.Meta.Title != "浏览标题" || naming.Meta.PageCount != 1 {
		t.Fatalf("浏览历史命名 = %+v", naming)
	}

	row := store.NewNovelInsert()
	row.NovelID = 7
	row.Title = "文库标题"
	row.AuthorID = 9
	row.AuthorName = new("作者名")
	row.CapturedAt = "2026-01-02T00:00:00.000000Z"
	if err := db.InsertNovel(ctx, row); err != nil {
		t.Fatalf("写入文库记录: %v", err)
	}
	naming = service.exportNaming(ctx, 7)
	if naming == nil || !naming.Templated ||
		naming.Meta.NovelID != 7 || naming.Meta.Title != "文库标题" ||
		naming.Meta.PageCount != 1 || naming.Meta.UserName != "作者名" || naming.Meta.UserID != 9 {
		t.Fatalf("文库命名 = %+v", naming)
	}
}

// toggleTranslationSettings 是可变的设置快照来源，用于验证通知开关被实时读取。
type toggleTranslationSettings struct{ enabled bool }

func (s *toggleTranslationSettings) Snapshot() *config.Settings {
	return &config.Settings{NotificationsEnabled: s.enabled}
}

// TestTranslationEventSink 保护事件适配：只按序投递到注入的单一目标（不
// Broadcast），系统通知开关实时读设置，窗口未就绪时静默丢弃。
func TestTranslationEventSink(t *testing.T) {
	var events []contract.JobEvent
	var notifications []agent.SystemNotification
	settings := &toggleTranslationSettings{}
	sink := &TranslationEventSink{
		window:   func() *mygo.Window { return nil },
		settings: settings,
		deliver: func(event contract.JobEvent) error {
			events = append(events, event)
			return nil
		},
		notify: func(notification agent.SystemNotification) {
			notifications = append(notifications, notification)
		},
	}

	sink.Emit(contract.JobEvent{JobID: "job-1", Seq: 7, State: contract.JobStateRunning})
	sink.Emit(contract.JobEvent{JobID: "job-1", Seq: 9, State: contract.JobStateCompleted})
	if len(events) != 2 || events[0].Seq != 7 || events[1].Seq != 9 {
		t.Fatalf("事件顺序 / 载荷被改写: %+v", events)
	}
	if events[0].JobID != "job-1" || events[1].State != contract.JobStateCompleted {
		t.Fatalf("事件元数据丢失: %+v", events)
	}

	sink.Notify(agent.SystemNotification{Title: "翻译待确认", Body: "第 3 话"})
	if len(notifications) != 0 {
		t.Fatalf("通知开关关闭时仍发送: %+v", notifications)
	}
	settings.enabled = true
	sink.Notify(agent.SystemNotification{Title: "翻译待确认", Body: "第 3 话"})
	if len(notifications) != 1 || notifications[0].Title != "翻译待确认" || notifications[0].Body != "第 3 话" {
		t.Fatalf("通知内容错误: %+v", notifications)
	}

	// 窗口未就绪且没有测试投递面：事件与通知都静默丢弃，不 panic。
	plain := NewTranslationEventSink(func() *mygo.Window { return nil }, nil)
	plain.Emit(contract.JobEvent{Seq: 1})
	plain.Notify(agent.SystemNotification{Title: "未就绪"})
}

// TestTranslationDiagnostics 保护维护页诊断快照形状（无 Job 时 by_state 为空对象）。
func TestTranslationDiagnostics(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	raw, err := service.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	want := `{"generation":0,"active":0,"jobs":0,"by_state":{}}`
	if string(raw) != want {
		t.Fatalf("诊断快照 = %s，期望 %s", raw, want)
	}
}

// TestTranslationProbeValidation 保护设置草稿探测的参数校验顺序与逐字文案
// （不发起网络请求）。
func TestTranslationProbeValidation(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	ctx := context.Background()
	key := "sk-draft"
	validURL := "https://api.example.com/v1"
	cases := []struct {
		name   string
		probe  contract.TranslationProbe
		models bool
		want   string
	}{
		{
			name:   "协议无效",
			probe:  contract.TranslationProbe{APIURL: validURL, Format: "invalid", APIKey: &key},
			models: true,
			want:   "翻译接口协议无效，请在设置中选择",
		},
		{
			name:   "URL 非 HTTPS",
			probe:  contract.TranslationProbe{APIURL: "http://api.example.com", APIKey: &key},
			models: true,
			want:   "翻译 URL 须为 HTTPS（本机可用 HTTP），不能包含凭据、查询参数或片段",
		},
		{
			name:   "模型 ID 超长",
			probe:  contract.TranslationProbe{APIURL: validURL, Model: strings.Repeat("m", 257), APIKey: &key},
			models: true,
			want:   "翻译模型 ID 无效",
		},
		{
			name: "高级 JSON 非对象",
			probe: contract.TranslationProbe{
				APIURL: validURL, APIKey: &key, Extra: json.RawMessage(`[1]`),
			},
			models: true,
			want:   "翻译高级 JSON 必须是对象",
		},
		{
			name:   "Key 含控制字符",
			probe:  contract.TranslationProbe{APIURL: validURL, APIKey: new("\x01sk")},
			models: true,
			want:   "翻译 API Key 格式无效",
		},
		{
			name:   "未配置 Key",
			probe:  contract.TranslationProbe{APIURL: validURL},
			models: true,
			want:   "请先配置翻译 API Key",
		},
		{
			name:   "检测缺模型",
			probe:  contract.TranslationProbe{APIURL: validURL, APIKey: &key},
			models: false,
			want:   "请先填写或选择模型 ID",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var err error
			if test.models {
				_, err = service.Models(ctx, test.probe)
			} else {
				err = service.Test(ctx, test.probe)
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("错误 = %v，期望 %q", err, test.want)
			}
		})
	}
}

// fakeTranslationDoer 是探测请求的固定传输（不联网）。
type fakeTranslationDoer struct {
	respond func(*http.Request) (*http.Response, error)
}

func (f fakeTranslationDoer) Do(request *http.Request) (*http.Response, error) {
	return f.respond(request)
}

// TestTranslationModelsProbe 保护 /models 端点拼接、Bearer 鉴权、模型列表过滤
// 排序去重与非 2xx 文案。
func TestTranslationModelsProbe(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	ctx := context.Background()
	key := "sk-draft"

	var gotPath, gotAuth string
	service.httpClient = fakeTranslationDoer{respond: func(request *http.Request) (*http.Response, error) {
		gotPath = request.URL.Path
		gotAuth = request.Header.Get("authorization")
		body := `{"data":[{"id":"zeta"},{"id":"alpha"},{"id":"alpha"},{"id":""},{"id":"bad\u0001"},{"id":7}]}`
		return &http.Response{
			StatusCode: 200,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	}}
	models, err := service.Models(ctx, contract.TranslationProbe{
		APIURL: "https://models.example.com/v1",
		Format: "chat_completions",
		APIKey: &key,
	})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if gotPath != "/v1/models" {
		t.Fatalf("请求路径 = %q，期望 /v1/models", gotPath)
	}
	if gotAuth != "Bearer sk-draft" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if len(models) != 2 || models[0] != "alpha" || models[1] != "zeta" {
		t.Fatalf("模型列表 = %v", models)
	}

	service.httpClient = fakeTranslationDoer{respond: func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 401,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	}}
	_, err = service.Models(ctx, contract.TranslationProbe{
		APIURL: "https://models.example.com",
		Format: "anthropic",
		APIKey: &key,
	})
	want := "翻译服务返回 HTTP 401：请检查 API Key 是否有效；部分服务不提供 /models 列表，可手动填写模型 ID"
	if err == nil || err.Error() != want {
		t.Fatalf("HTTP 401 文案 = %v，期望 %q", err, want)
	}
}

// TestTranslationTestProbe 保护连接检测：真实生成请求的鉴权、SSE 文本累积与
// {"ok":true} 判定。
func TestTranslationTestProbe(t *testing.T) {
	service, _ := newTranslationFixture(t, nil)
	key := "sk-draft"
	var gotPath, gotAuth, gotBody string
	service.httpClient = fakeTranslationDoer{respond: func(request *http.Request) (*http.Response, error) {
		gotPath = request.URL.Path
		gotAuth = request.Header.Get("authorization")
		rawBody, _ := io.ReadAll(request.Body)
		gotBody = string(rawBody)
		stream := "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"ok\\\":true}\"}}]}\n\n" +
			"data: [DONE]\n\n"
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(stream)),
		}, nil
	}}
	err := service.Test(context.Background(), contract.TranslationProbe{
		APIURL:         "https://api.example.com/v1",
		Format:         "chat_completions",
		Model:          "test-model",
		APIKey:         &key,
		TimeoutSeconds: 120,
	})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer sk-draft" {
		t.Fatalf("请求路径 / 鉴权 = %q / %q", gotPath, gotAuth)
	}
	if !strings.Contains(gotBody, `"stream":true`) || !strings.Contains(gotBody, `"model":"test-model"`) {
		t.Fatalf("请求体缺少流式 / 模型字段: %s", gotBody)
	}
	if !strings.Contains(gotBody, "这是连接检测") {
		t.Fatalf("请求体缺少检测提示词: %s", gotBody)
	}
}

// TestTranslationParseModelJSON 保护模型输出围栏剥离与失败文案。
func TestTranslationParseModelJSON(t *testing.T) {
	value, err := parseTranslationModelJSON("```json\n{\"ok\":true}\n```")
	if err != nil {
		t.Fatalf("围栏解析失败: %v", err)
	}
	object, _ := value.(map[string]any)
	if ok, _ := object["ok"].(bool); !ok {
		t.Fatalf("ok 判定失败: %+v", value)
	}
	if _, err := parseTranslationModelJSON("```json\n{\"ok\":true"); err == nil ||
		err.Error() != "模型 JSON 代码块不完整" {
		t.Fatalf("不完整围栏错误 = %v", err)
	}
	if _, err := parseTranslationModelJSON("not json"); err == nil ||
		err.Error() != "模型未返回合法 JSON，请重试或更换模型" {
		t.Fatalf("非法 JSON 错误 = %v", err)
	}
}

// 编译期确保测试辅助结构没有脱离真实接口。
var (
	_ CookieLoader              = fakeCookieLoader{}
	_ translationSeriesExporter = (*fakeTranslationSeriesExporter)(nil)
	_ llm.Doer                  = fakeTranslationDoer{}
	_ agent.EventSink           = (*TranslationEventSink)(nil)
	_ TranslationKeyReader      = translation.NewFixedCredentials("")
)
