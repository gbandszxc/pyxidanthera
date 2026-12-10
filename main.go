package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/api"
	hostapp "github.com/gbandszxc/pyxidanthera/internal/app"
	authdom "github.com/gbandszxc/pyxidanthera/internal/auth"
	"github.com/gbandszxc/pyxidanthera/internal/browse"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/crawl"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/imgproxy"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/pyxidanthera/internal/saucenao"
	settingsdom "github.com/gbandszxc/pyxidanthera/internal/settings"
	"github.com/gbandszxc/pyxidanthera/internal/store"
	syncdom "github.com/gbandszxc/pyxidanthera/internal/sync"
	"github.com/gbandszxc/pyxidanthera/internal/translation"
	"github.com/gbandszxc/pyxidanthera/internal/ugoira"
	"github.com/gbandszxc/pyxidanthera/internal/update"
)

func main() {
	// `mygo generate` / `mygo dev` / `mygo build` 以 MYGO_GENERATE 运行应用，
	// 只写 TypeScript 客户端后退出。此时不打开数据库、不读设置文件，直接按契约
	// 桩绑定 13 个服务，保证生成结果与生产装配的方法集一致。
	if os.Getenv("MYGO_GENERATE") != "" {
		bindContractServices()
		if err := mygo.App.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// bindContractServices 绑定契约桩阶段的 13 个无参服务，仅供客户端生成使用。
func bindContractServices() {
	mygo.Bind(
		api.NewTranslation(),
		api.NewAuth(),
		api.NewBrowse(),
		api.NewTasks(),
		api.NewSettings(),
		api.NewMaintenance(),
		api.NewSync(),
		api.NewSaucenao(),
		api.NewHistory(),
		api.NewBrowseHistory(),
		api.NewLibrary(),
		api.NewApp(),
		api.NewUpdate(),
	)
}

func run() error {
	dev := mygo.IsDev()
	if !dev && !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var finished chan error
	mygo.App.WhenReady(func() {
		finished = make(chan error, 1)
		go func() {
			err := runSession(ctx, dev)
			finished <- err
			if err != nil {
				mygo.App.Quit()
			}
		}()
	})
	err := mygo.App.Run()
	cancel()
	if finished != nil {
		err = errors.Join(err, <-finished)
	}
	return err
}

// runSession 在宿主就绪后完成可选导入，再打开日志、设置和数据库并装配主窗口。
func runSession(ctx context.Context, dev bool) error {
	appPaths := paths.AppPaths(dev)
	if !dev {
		if err := hostapp.OfferLegacyImport(ctx, appPaths); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}

	logOutput, err := hostapp.NewLogOutput(appPaths.LogsDir, dev)
	flushLogs := func() {}
	if err != nil {
		log.Printf("初始化日志失败，改用 stderr: %v", err)
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	} else {
		slog.SetDefault(logOutput.Logger)
		flushLogs = logOutput.Flush
		defer func() { _ = logOutput.Close() }()
	}

	version := hostapp.ResolveVersion()
	mygo.App.SetName("Pyxidanthera")
	mygo.App.SetVersion(version)

	// 设置快照：磁盘由 settings.Service 保存，内存由 SettingsStore 原子替换。
	loadedSettings := hostapp.LoadSettings(appPaths.ConfigDir)
	settingsState := hostapp.NewSettingsStore(loadedSettings)

	cookieStore := creds.NewCookieStore()
	accounts := creds.NewAccountManager(appPaths.ConfigDir)
	syncKeys := creds.NewSyncKeys()
	translationKey := creds.NewTranslationKey()

	db, err := store.Open(ctx, appPaths.DBFile())
	if err != nil {
		return fmt.Errorf("初始化数据库: %w", err)
	}
	defer func() { _ = db.Close() }()

	settingsService := settingsdom.NewService(
		settingsdom.WithPaths(appPaths.ConfigDir, appPaths.DataDir),
		settingsdom.WithSettingsSnapshot(settingsState.Snapshot),
		settingsdom.WithSettingsReplace(settingsState.Replace),
		settingsdom.WithTranslationKeyStore(translationKey),
		settingsdom.WithSyncKeyStore(syncKeys),
	)

	// 图片缓存上限在设置保存成功后原子更新：图片协议是高频路径，不每次复制
	// 整份设置快照；监听在落盘成功后执行，与实时读取语义一致。
	var imageCacheMaxBytes atomic.Int64
	imageCacheMaxBytes.Store(imgproxy.MaxCacheBytes(loadedSettings.ImageCacheMaxMib))
	settingsService.RegisterListener("image-cache-limit", nil, func(_ context.Context, _, next *config.Settings) error {
		if next != nil {
			imageCacheMaxBytes.Store(imgproxy.MaxCacheBytes(next.ImageCacheMaxMib))
		}
		return nil
	})

	// 30 分钟会话缓存必须由认证与浏览共用：登录 / 切号 / 登出后由认证服务失效。
	session := pixiv.NewSessionCache(pixiv.SessionTTL)
	// 图片代理使用无 cookie 客户端（CDN 不需要凭据，且不得携带登录态）。
	imageClient, err := pixiv.NewClient(nil)
	if err != nil {
		slog.Warn("创建图片下载客户端失败，图片代理将惰性重试", "err", err)
	}
	imageProxyOptions := []imgproxy.Option{
		imgproxy.WithDataDir(appPaths.DataDir),
		imgproxy.WithMaxBytes(imageCacheMaxBytes.Load),
	}
	if imageClient != nil {
		imageProxyOptions = append(imageProxyOptions, imgproxy.WithClient(imageClient))
	}
	imageProxy := imgproxy.New(imageProxyOptions...)
	ugoiraService := ugoira.New(filepath.Join(appPaths.DataDir, "cache", "img"))

	generation := agent.NewCacheGeneration(0)

	var host *hostapp.Host
	// 事件出口只发给主窗口；窗口在 WhenReady 中创建，此前事件静默丢弃。
	sink := api.NewTranslationEventSink(func() *mygo.Window {
		if host == nil {
			return nil
		}
		return host.Window()
	}, settingsService)
	translationService := translation.WithSink(appPaths, settingsService, generation, sink)
	translationGate := hostapp.TranslationCacheGate{Service: translationService}
	if logOutput != nil {
		// Rust 的 set_diagnostic 在 Info / Debug 之间切全局门限；这里按翻译服务的
		// 会话开关放行 / 拦截 agent target 的 DEBUG 记录。
		logOutput.SetAgentDebug(translationService.Diagnostic)
	}

	authService := authdom.New(
		authdom.WithPaths(appPaths),
		authdom.WithCookies(cookieStore),
		authdom.WithAccounts(accounts),
		authdom.WithSessionCache(session),
		authdom.WithTaskLister(db),
	)

	taskManager := crawl.NewTaskManager(
		db,
		appPaths.DataDir,
		crawl.WithAPIFactory(func(cookies map[string]string) (*pixiv.API, error) {
			client, err := pixiv.NewClient(cookies)
			if err != nil {
				return nil, err
			}
			return pixiv.NewAPI(client), nil
		}),
	)

	syncService := syncdom.NewService(
		syncdom.WithDB(db),
		syncdom.WithAccounts(accounts),
		syncdom.WithCookieStore(cookieStore),
		syncdom.WithSyncKeys(syncKeys),
		syncdom.WithSettings(settingsService),
		syncdom.WithSessionInvalidator(session.Invalidate),
	)

	saucenaoService := saucenao.New(
		saucenao.WithSettings(settingsService),
		saucenao.WithDB(db),
	)

	// 浏览类命令每次按当前 Cookie 重建客户端（与 Rust build_browse_api 一致），
	// 但始终复用同一个会话缓存；翻译系列导出同样走这条登录守卫。
	browseProvider := func() (*browse.API, error) {
		cookies, err := cookieStore.Load()
		if err != nil {
			return nil, err
		}
		if cookies["PHPSESSID"] == "" {
			return nil, errors.New(browse.NotLoggedIn)
		}
		client, err := pixiv.NewClient(cookies)
		if err != nil {
			return nil, fmt.Errorf("创建 pixiv 客户端失败: %w", err)
		}
		return browse.New(client, session), nil
	}

	updateService := update.New(
		update.WithCurrentVersion(func() string { return version }),
		update.WithRelaunch(func() {
			if host != nil {
				host.Relaunch()
			}
		}),
	)

	host = hostapp.New(hostapp.Config{
		Settings:    settingsService,
		Translation: translationService,
		ImageProxy:  imageProxy,
		Ugoira:      ugoiraService,
		Update:      updateService,
		FlushLogs:   flushLogs,
		ConfirmExit: func(window *mygo.Window) {
			_ = api.AppConfirmExit.Emit(window, contract.ConfirmExit{})
		},
	})

	settingsValue := func() config.Settings {
		if snapshot := settingsService.Snapshot(); snapshot != nil {
			return *snapshot
		}
		return *config.Default()
	}

	mygo.Bind(
		api.NewTasks(
			api.WithTasksManager(taskManager),
			api.WithTasksCookies(cookieStore),
			api.WithTasksSettings(settingsValue),
			api.WithTasksWindowSource(host.Window),
		),
		api.NewTranslation(
			api.WithTranslationService(translationService),
			api.WithTranslationBrowseProvider(browseProvider),
			api.WithTranslationCookies(cookieStore),
			api.WithTranslationDB(db),
			api.WithTranslationKeyReader(translationKey),
		),
		api.NewAuth(api.WithAuthService(authService)),
		api.NewBrowse(
			api.WithBrowseCookies(cookieStore),
			api.WithBrowseSession(session),
			api.WithBrowseUgoira(ugoiraService),
			api.WithBrowseDB(db),
			api.WithBrowseTokenMinter(authService),
		),
		api.NewSettings(api.WithSettingsService(settingsService)),
		api.NewMaintenance(
			api.WithMaintenancePaths(appPaths),
			api.WithTranslationCacheGate(translationGate),
			api.WithMaintenanceSensitiveValues(func() []string {
				snapshot := settingsService.Snapshot()
				if snapshot == nil || snapshot.SaucenaoAPIKey == "" {
					return nil
				}
				return []string{snapshot.SaucenaoAPIKey}
			}),
			api.WithLogFlush(flushLogs),
		),
		api.NewSync(api.WithSyncService(syncService)),
		api.NewSaucenao(api.WithSaucenaoService(saucenaoService), api.WithSaucenaoLocalImages(imageProxy.AllowLocalImage)),
		api.NewHistory(api.WithHistoryDB(db), api.WithHistoryLocalImages(imageProxy.AllowLocalImage)),
		api.NewBrowseHistory(api.WithBrowseHistoryDB(db)),
		api.NewLibrary(
			api.WithLibraryDB(db),
			api.WithLibraryPaths(appPaths),
			api.WithLibraryCookies(cookieStore),
			api.WithLibrarySettings(settingsValue),
		),
		api.NewApp(
			api.WithAppVersionSource(func() string { return version }),
			api.WithAppWindowSource(host.Window),
			api.WithAppLocalImages(imageProxy.AllowLocalImage),
			api.WithAppExit(host.Exit),
		),
		api.NewUpdate(api.WithUpdateService(updateService)),
	)

	if err := host.Install(); err != nil {
		return fmt.Errorf("安装宿主能力失败: %w", err)
	}

	mygo.App.WhenReady(func() {
		if ctx.Err() != nil {
			return
		}
		host.CreateMainWindow()
		// 主窗口就绪后恢复未结束的翻译任务为 interrupted。
		host.StartRecovery(ctx)
		slog.Info("Pyxidanthera 启动完成", "dev", dev, "version", version)
	})

	<-ctx.Done()
	return nil
}
