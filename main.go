// nagare（流れ）—— 本地动漫播放 agent 入口。
// 单二进制：Go 服务 + go:embed 内嵌的 React UI，浏览器即遥控器。
//
// 双击启动（macOS 的 .app / Windows 的 -H windowsgui exe）时没有终端：
// 日志落到配置目录下的文件，菜单栏 / 托盘图标是用户看见它、退出它的地方（M4 阶段 A）。
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/api/sources"
	"github.com/nagare-project/nagare/internal/config"
	"github.com/nagare-project/nagare/internal/desktop"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/logfile"
	"github.com/nagare-project/nagare/internal/mpv"
	"github.com/nagare-project/nagare/internal/netproxy"
	"github.com/nagare-project/nagare/internal/player"
	"github.com/nagare-project/nagare/internal/rules"
	"github.com/nagare-project/nagare/internal/rulesync"
	"github.com/nagare-project/nagare/internal/selfupdate"
	"github.com/nagare-project/nagare/internal/sourceplugin"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
	"github.com/nagare-project/nagare/internal/tray"
	"github.com/nagare-project/nagare/internal/update"
)

// embeddedWeb 内嵌前端构建产物。all: 前缀确保带点号的文件（如 .gitkeep）也被收进来，
// 这样仓库里只有占位文件时依然能编译，运行时降级为 API-only 模式。
//
//go:embed all:web
var embeddedWeb embed.FS

// version 由 CI 通过 -ldflags "-X main.version=..." 注入，本地开发用默认值。
var version = "0.1.0-dev"

// shutdownGrace 是收到退出后等在途 HTTP 请求（如 /api/shutdown 自己的响应）完成的上限。
const shutdownGrace = 3 * time.Second

// flags 是命令行开关。
type flags struct {
	noBrowser bool // 启动时不自动开浏览器
	noTray    bool // headless：brew services / Linux 服务，不占主线程放托盘
	noWindow  bool // 有桌面窗口的构建里也用浏览器 + 独立的 mpv 窗口（见 desktop.go）
	update    bool // 装上最新版本后退出（无界面场景：systemd / brew services / 纯终端）
	// validateRules 是规则作者与规则仓库 CI 用的：校验一个目录里的规则并退出。
	validateRules string
}

// cliUpdateTimeout 是 -update 的总时限。Windows 包内置 mpv 有 120MB，
// 慢网络下几分钟很正常，给足余量；它只是防挂死的兜底。
const cliUpdateTimeout = 15 * time.Minute

// services 是主进程持有的全部业务对象。
type downloadService interface {
	sources.DownloadsAPI
	Close() error
}

type services struct {
	lists *animego.Client
	store *store.Store
	mpv   *mpv.Runtime
	// uiPreparer 串行缓存播放器界面配置目录，启动后在后台预热、起播时直接命中。
	uiPreparer *mpv.UIConfigPreparer
	// embeddedMPV：播放在桌面窗口的进程内 libmpv 上（desktop.go），设置页据此不再要命令行 mpv
	embeddedMPV bool
	// window：这次运行用桌面窗口（desktop.go）；windowFallback 是本来要用、但这台机器上用不了的原因
	window         bool
	windowFallback string
	auth           api.AnimegoAuth
	player         *player.Manager
	lib            *api.LibraryService
	// identify 在后台给媒体库里还没认出作品的分组补上作品与封面（随 run 的 ctx 起停）。
	identify *api.Identifier
	sources  *sources.SourcesService
	// sourcePlugin 始终存在；未配置时保持 disabled，不启动任何子进程。
	sourcePlugin *sources.SourcePluginService
	// torrent 为 nil 表示磁力引擎启动失败：其余功能照常，磁力端点整体返回 503，
	// 设置页据此显示降级原因（决议 CQ3：降级必须可见）。
	torrent         torrentstream.Runtime
	sharedV2Host    io.Closer
	torrentCacheDir string
	// downloads 是「下载」按钮：完整下到下载目录、下完进媒体库，与边下边播互不相干。
	downloads          downloadService
	defaultDownloadDir string
	// streamBase 是流地址前缀的延迟绑定，见 streamBaseHolder。
	streamBase *streamBaseHolder
	// episodeSpaces 是作品集号空间的查询（播放回写与选集界面共用一份缓存）。
	episodeSpaces *api.EpisodeSpaces
	// selfUpdate 为 nil 表示这个构建不带自更新（没配更新公钥，或构造失败）。
	selfUpdate *selfupdate.Updater
	// restartWanted 由 /api/update/apply 在装好新版本后置位：退出收尾跑完之后
	// 用新二进制替换本进程。不在 HTTP 处理器里直接 exec —— 那会跳过停播放与进度回写。
	restartWanted atomic.Bool
}

// streamBaseHolder 解决一个时序问题：磁力引擎必须在组装阶段就建好（它要清空缓存
// 目录、起 BT client），而流地址前缀依赖那时还不存在的监听端口与能力段。
// 引擎拿到的是一个取值函数，服务起来之后再把真值填进来。
type streamBaseHolder struct {
	mu   sync.RWMutex
	base string
}

func (h *streamBaseHolder) get() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.base
}

func (h *streamBaseHolder) set(v string) {
	h.mu.Lock()
	h.base = v
	h.mu.Unlock()
}

// main 只负责解析开关与决定退出码；真正的启动逻辑在 start 里，
// 这样日志文件的 defer 一定跑得到 —— log.Fatal 会 os.Exit，直接跳过 defer。
func main() {
	var f flags
	flag.BoolVar(&f.noBrowser, "no-browser", false, "启动时不自动打开浏览器")
	flag.BoolVar(&f.noTray, "no-tray", false, "不显示菜单栏/托盘图标（headless：brew services、Linux 服务）")
	flag.BoolVar(&f.noWindow, "no-window", false, "不用桌面窗口：浏览器 + 独立的 mpv 窗口（只对带桌面窗口的构建有意义）")
	flag.BoolVar(&f.update, "update", false, "下载并安装最新版本后退出（无界面场景用；不自动重启）")
	flag.StringVar(&f.validateRules, "validate-rules", "", "校验目录里的磁力源规则并退出（规则作者与规则仓库 CI 用）")
	showVersion := flag.Bool("version", false, "打印版本号并退出")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	// 校验规则不需要配置、状态、端口，什么都不用装配，直接跑完退出。
	if f.validateRules != "" {
		if err := validateRuleDir(f.validateRules); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := start(f); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

// start 走完整条启动路径：配置 → 日志文件 → 单实例判定 → 组装依赖 → 起服务。
func start(f flags) error {
	cfg, err := config.LoadOrInit()
	if err != nil {
		return fmt.Errorf("加载配置失败：%w", err)
	}
	configDir, err := config.Dir()
	if err != nil {
		return fmt.Errorf("定位配置目录失败：%w", err)
	}

	// 日志文件：双击启动没有控制台，这是唯一的诊断来源。打不开不致命，退回仅终端。
	if logF, err := logfile.Open(configDir); err != nil {
		log.Printf("打开日志文件失败（仅输出到终端）：%v", err)
	} else {
		defer logF.Close()
		log.SetOutput(logOutput(logF, os.Stderr)) // 先写文件：Windows 双击启动时没有控制台，见 logging.go
		panicsToLog(logF)
	}
	log.Printf("nagare %s 启动（%s/%s）", version, runtime.GOOS, runtime.GOARCH)

	// -update 是一次性动作，走完就退出：不起服务、不碰媒体库、不动播放状态。
	if f.update {
		return runCLIUpdate(configDir)
	}

	webFS, apiOnly := httpserver.SubWebFS(embeddedWeb)
	if apiOnly {
		log.Print("未找到内嵌 web 产物，进入 API-only 模式（先 cd frontend && bun run build 再重新编译）")
	}
	alreadyRunning, err := ensureSingleInstance(cfg, configDir, secondLaunchSurface(f, apiOnly))
	if err != nil {
		return err
	}
	if alreadyRunning {
		return nil
	}

	window, fallback := desktopDecision(f, apiOnly)
	svc, err := buildServices(configDir, window)
	if err != nil {
		return err
	}
	svc.windowFallback = fallback
	return run(cfg, configDir, svc, webFS, f, apiOnly)
}

// validateRuleDir 校验一个目录里的全部规则，把每条错误逐行打出来。
//
// 存在的理由：规则的权威校验器是引擎自己（internal/rules），而它是 internal 包，
// 独立的规则仓库 import 不了。手写一份 JSON Schema 放在那边必然与引擎漂移 ——
// 漂移的方向还特别糟：schema 说合法、引擎加载失败，规则作者查不出原因。
// 把校验做成一个开关，规则仓库的 CI 直接跑这个二进制，校验器与引擎永远是同一份代码。
func validateRuleDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("打不开规则目录 %s：%w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s 不是目录", dir)
	}

	loaded, loadErrs := rules.LoadDir(dir)
	for _, e := range loadErrs {
		fmt.Fprintf(os.Stderr, "  ✗ %v\n", e)
	}
	for _, r := range loaded {
		fmt.Printf("  ✓ %s（%s）\n", r.ID, r.Name)
	}
	if len(loadErrs) > 0 {
		return fmt.Errorf("%d 条规则有问题，%d 条通过", len(loadErrs), len(loaded))
	}
	fmt.Printf("%d 条规则全部通过校验\n", len(loaded))
	return nil
}

// runCLIUpdate 是无界面场景的一次性更新：查最新版本 → 装上 → 退出。
//
// 刻意【不】自动重启：这条路径的调用方是 systemd / brew services 之类的服务管理器，
// 它们自己记着进程账，我们擅自 exec 只会让它对不上账。装好就退出，由它决定何时重启。
func runCLIUpdate(configDir string) error {
	su, err := selfupdate.New(selfupdate.Options{
		CurrentVersion: version,
		PublicKey:      updatePublicKey,
	})
	if err != nil {
		return fmt.Errorf("自更新不可用：%w", err)
	}
	if c := su.Capability(); !c.Supported {
		return errors.New(c.Reason)
	}
	checker, err := update.New(update.Options{CurrentVersion: version, CacheDir: configDir})
	if err != nil {
		return fmt.Errorf("构造更新检查失败：%w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cliUpdateTimeout)
	defer cancel()
	v := checker.Check(ctx, true)
	if v.Error != "" {
		return errors.New(v.Error)
	}
	if !v.Available {
		fmt.Printf("已经是最新版本（%s）\n", version)
		return nil
	}

	fmt.Printf("正在更新 %s → %s …\n", version, v.Latest)
	if err := su.Apply(ctx, v.Latest); err != nil {
		return err
	}
	fmt.Printf("已更新到 %s。重新启动 nagare 即可生效。\n", v.Latest)
	return nil
}

// newAnimegoClient 还原已保存的会话，并挂上「会话一变就落盘」的回调。
//
// access token 15 分钟、refresh cookie 单次有效：任意一次鉴权调用都可能把两者
// 换成新的，不及时落盘就等于用户下次启动要重新登录。
//
// 落盘由客户端【主动通知】而不是由各调用点记得来取。后者漏过一次：
// 播放开始时的 match 会触发 401 刷新并轮换 cookie，而用户看一半停掉时
// 那条路径不落盘 —— 轮换后的 cookie 从没写进磁盘，下次启动静默掉线。
func newAnimegoClient(st *store.Store) *animego.Client {
	persist := func(cur animego.Session) {
		prev := st.AnimegoSession()
		if cur.AccessToken == prev.AccessToken && cur.RefreshCookie == prev.RefreshCookie {
			return
		}
		prev.AccessToken, prev.RefreshCookie = cur.AccessToken, cur.RefreshCookie
		if err := st.SetAnimegoSession(prev); err != nil {
			// 这里失败只能记日志：它跑在刷新链路里，没有用户面前的上下文。
			// 后果是下次启动要重新登录，界面上的登录态会如实反映。
			log.Printf("持久化 animego 会话失败：%v", err)
		}
	}
	client := animego.New(animego.Options{
		UserAgent:       "nagare/" + version,
		OnSessionChange: persist,
	})
	if sess := st.AnimegoSession(); sess.AccessToken != "" || sess.RefreshCookie != "" {
		client.RestoreSession(animego.Session{
			AccessToken:   sess.AccessToken,
			RefreshCookie: sess.RefreshCookie,
		})
	}
	return client
}

// buildServices 组装状态、mpv 探测、animego 客户端、播放编排、媒体库与磁力源规则。
// window 为真时播放交给桌面窗口（desktop.go）：macOS 是进程内 libmpv，Windows 是挂进窗口的 mpv.exe。
func buildServices(configDir string, window bool) (*services, error) {
	// 状态与运行时目录（弹幕 ASS、mpv socket）都收在配置目录下。
	st, err := store.Open(filepath.Join(configDir, "state.json"))
	if err != nil {
		return nil, fmt.Errorf("加载本地状态失败：%w", err)
	}
	runtimeDir := filepath.Join(configDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建运行时目录失败：%w", err)
	}
	// 清掉上次崩溃/被强杀时残留的弹幕 ASS 与 socket。
	player.SweepRuntimeDir(runtimeDir)

	// mpv 探测失败不阻断启动：库管理照常可用，设置页给安装指引，装好后可重探测（A5）。
	mpvRT := mpv.NewRuntime("")
	if info, err := mpvRT.Get(); err != nil {
		log.Printf("mpv 不可用：%v", err)
	} else {
		log.Printf("mpv %s（%s，来源：%s）", info.Version, info.Path, info.Source)
	}

	client := newAnimegoClient(st)

	// 磁力引擎：起不来不阻断启动（本地库与播放照常），磁力端点整体降级。
	streamBase := &streamBaseHolder{}
	cacheDir := filepath.Join(configDir, "cache", "torrent")
	dhtCacheDir := filepath.Join(configDir, "cache", "torrent-dht")
	exeDir, _ := nagareExecutableDir()
	var (
		engine       torrentstream.Runtime
		sharedV2Host io.Closer
	)
	if torrentDisabledForTest() {
		log.Print("（测试构建）不起磁力引擎：NAGARE_TEST_NO_TORRENT=1")
	} else if eng, host, engErr := newTorrentEngineWithHost(st, cacheDir, dhtCacheDir, runtimeDir, configDir, exeDir, streamBase); engErr != nil {
		log.Printf("磁力播放不可用（不影响本地文件播放）：%v", engErr)
	} else {
		engine = eng
		if host != nil {
			sharedV2Host = host
		}
		bi := engine.BackendInfo()
		if bi.FallbackReason != "" {
			log.Printf("磁力引擎：%s（从 rqbit 回落：%s）", bi.Engine, bi.FallbackReason)
		} else {
			log.Printf("磁力引擎：%s", bi.Engine)
		}
	}

	// 媒体库先建（扫描仍在下面）：播放要按它查作品关联与同组集号
	lib := api.NewLibraryService(st)
	// 「看完」回写前把跨季连续编号的集号换成作品集号（总集数 + 偏移，都来自 animego 元数据）
	spaces := api.NewEpisodeSpaces(client)
	var launch player.Launcher
	if window {
		launch = desktop.Launch
	}
	// 只有 macOS 的窗口是进程内 libmpv（不要 mpv 可执行文件）；Windows 的窗口里放的仍是内置的 mpv.exe
	inProcess := window && desktop.InProcess()
	var danmakuSpotlight func(ctx context.Context, req player.DanmakuSpotlightRequest) (player.DanmakuSpotlightPick, bool)
	if window && desktop.SupportsDanmakuSpotlight() {
		danmakuSpotlight = pickDanmakuSpotlight
	}
	danmakuRenderer := nativeDanmakuRenderer(window)
	uiPreparer := mpv.NewUIConfigPreparer(runtimeDir)
	mgr := player.New(player.Options{
		Launch:        launch,
		Store:         st,
		Client:        client,
		MPV:           mpvRT,
		RuntimeDir:    runtimeDir,
		Association:   lib.AssociationFor,
		GroupEpisodes: lib.GroupEpisodes,
		EpisodeSpace:  spaces.Lookup,
		LibraryItem:   lib.Item,
		// 同一个窗口里的上一集 / 下一集：本地文件在媒体库同一个作品分组里找邻居（api），
		// 磁力在同一个种子里找（api/sources 套在外面，先认磁力来源）
		Navigator: sources.NewTorrentNavigator(api.NewEpisodeNavigator(lib)),
		// 画质增强（Anime4K）：着色器写在运行时目录，每次起播按当前设置现取；准备失败就照常播放、不加载
		Shaders: func() []string {
			paths, err := mpv.Anime4KShaders(runtimeDir, st.PlayerConfig().Anime4K)
			if err != nil {
				log.Printf("画质增强的着色器没准备好（照常播放，不加载着色器）：%v", err)
				return nil
			}
			return paths
		},
		// 播放器界面（nagare 自己的 mpv 配置目录）由准备器串行缓存与探活
		UIConfigDir:      uiPreparer.Prepare,
		ScreenshotDir:    screenshotDir(),
		DanmakuSpotlight: danmakuSpotlight,
		DanmakuRenderer:  danmakuRenderer,
		// 桌面窗口：在窗口里放（播放从哪个网页发起都一样）；进程内 libmpv 时不要 mpv 可执行文件
		EmbeddedMPV: inProcess,
		// 用户直接关掉 mpv 窗口时没有任何 API 请求发生，没有这个回调，
		// 种子会一直挂在那里下载和上传（决议 M3-2 / M3-4：停播即停）。
		OnSessionEnd: func() {
			if engine != nil {
				engine.Stop()
			}
		},
	})

	// 自更新：公钥为空（未配置签名密钥）时 New 仍然成功，只是 Capability 报不支持
	// —— 失败关闭，界面如实说明而不是按钮点了没反应。构造失败同样不阻断启动。
	su, err := selfupdate.New(selfupdate.Options{
		CurrentVersion: version,
		PublicKey:      updatePublicKey,
	})
	if err != nil {
		log.Printf("自更新不可用（不影响其余功能）：%v", err)
		su = nil
	} else {
		su.SweepOldFiles() // 清掉上次更新留下的 .old 残留
	}

	// 作品识别要在第一次扫描之前接上：扫描完成就 kick 一次，Run 起来之后接着处理
	identify := api.NewIdentifier(lib, st, client)
	lib.SetIdentify(identify.Kick, identify.Status)
	lib.SetIdentifyRetry(identify.RetryIfUnavailable)
	// 首次扫描不在这里同步做：几百个视频要几秒，会把 HTTP 服务与桌面窗口一起拖慢。
	// run() 在服务起来之后于后台扫；GET /api/library 在它扫完之前会等（library_initial.go）。

	// 磁力下载：没有没下完的任务就不起 BT client；有的话接着下。下完的进媒体库。
	// 测试构建的 NAGARE_TEST_NO_TORRENT 同样不建它：手动检查里点「下载」也不能在用户的电脑上开 BT 监听、要 UPnP
	// （下载端点照常答 503「磁力下载未启用」，日志写明原因）。
	defaultDownloadDir := sources.DefaultDownloadDir(configDir)
	var downloads downloadService
	if torrentDisabledForTest() {
		log.Print("（测试构建）不起磁力下载：NAGARE_TEST_NO_TORRENT=1")
	} else {
		rootFn := func() string { return sources.DownloadDir(st.TorrentConfig(), defaultDownloadDir) }
		baseTrackersFn := func() []string {
			c := st.TorrentConfig()
			return torrentstream.EffectiveTrackers(!c.DisableDefaultTrackers, c.Trackers)
		}
		v2Host, _ := sharedV2Host.(*rqbit.V2RuntimeHost)
		isDual := rqbit.CurrentBTMode() == rqbit.BTModeDual && v2Host != nil
		v2TrackersFn := baseTrackersFn
		var closeV2Trackers func()
		if isDual {
			tsCtx, tsCancel := context.WithCancel(context.Background())
			v2TrackerSync := torrentstream.NewTrackerSyncer(tsCtx, filepath.Join(configDir, "cache", "torrent-trackers"))
			if !st.TorrentConfig().DisableAutoUpdateTrackers {
				v2TrackerSync.EnsureFresh()
			}
			closeV2Trackers = func() {
				tsCancel()
				v2TrackerSync.Wait()
			}
			v2TrackersFn = func() []string {
				c := st.TorrentConfig()
				base := torrentstream.EffectiveTrackers(!c.DisableDefaultTrackers, c.Trackers)
				if c.DisableAutoUpdateTrackers || v2TrackerSync == nil {
					return base
				}
				v2TrackerSync.EnsureFresh()
				synced := v2TrackerSync.Trackers()
				merged := make([]string, 0, len(base)+len(synced))
				merged = append(merged, base...)
				merged = append(merged, synced...)
				kept, _ := torrentstream.NormalizeTrackers(merged)
				return kept
			}
		}
		legacyDownloads := torrentstream.NewDownloader(torrentstream.DownloaderOptions{
			Store:              st,
			Root:               rootFn,
			Trackers:           v2TrackersFn,
			PortForwarding:     func() bool { return st.TorrentConfig().PortForwarding },
			OnComplete:         lib.IncludeDownloads,
			Version:            version,
			PeerFilterRuleURL:  st.TorrentConfig().PeerFilterRuleURL,
			CacheDir:           filepath.Join(configDir, "cache"),
			AutoUpdateTrackers: func() bool { return !isDual && !st.TorrentConfig().DisableAutoUpdateTrackers },
		})
		downloads = newDesktopDownloadService(
			configDir,
			legacyDownloads,
			v2Host,
			engine,
			rootFn,
			lib.IncludeDownloadsAndWait,
			v2TrackersFn,
			closeV2Trackers,
			func() bool { return !st.TorrentConfig().DisableSeedAfterDownload },
		)
	}

	// 磁力源规则：零内置，规则目录空就是空；来源由用户在设置里指定（A3 / 红线 1）。
	sourceClient := &http.Client{Timeout: 20 * time.Second, Transport: netproxy.NewSanitizingTransport()}
	ruleSources := sources.NewSourcesService(st,
		&rules.Fetcher{Client: sourceClient, UserAgent: "nagare/" + version},
		&rulesync.Syncer{Client: sourceClient, UserAgent: "nagare/" + version},
		filepath.Join(configDir, "rules"))
	if n, loadErrs := ruleSources.Load(); n > 0 || len(loadErrs) > 0 {
		log.Printf("磁力源规则：%d 条已加载，%d 个文件有问题", n, len(loadErrs))
		for _, e := range loadErrs {
			log.Printf("  规则错误：%s", e)
		}
	}

	// 统一来源插件同样默认关闭。只有 state.json 中保存了用户显式启用的
	// 绝对路径才会启动；失败只降级插件，不影响本地库与原有磁力规则。
	pluginService := sources.NewSourcePluginService(st, sourceplugin.NewManager(), version)
	// 安装包捆绑的插件（引擎 + 只含 BT 规则）：首次运行自动采用，之后照用户配置。
	if exeDir != "" {
		bundled, ok := sourceplugin.DetectBundled(exeDir)
		pluginService.SetBundled(bundled, ok)
		if ok {
			log.Printf("来源插件：检测到安装包捆绑的 Nagare Source（%s）", bundled.Executable)
		}
	}
	if err := pluginService.StartConfigured(); err != nil {
		log.Printf("来源插件未能启动（不影响本地播放）：%v", err)
	}

	return &services{
		store: st, mpv: mpvRT, uiPreparer: uiPreparer, auth: client, lists: client, player: mgr, lib: lib, identify: identify, sources: ruleSources, sourcePlugin: pluginService,
		torrent: engine, sharedV2Host: sharedV2Host, torrentCacheDir: cacheDir, streamBase: streamBase,
		downloads: downloads, defaultDownloadDir: defaultDownloadDir,
		selfUpdate: su, episodeSpaces: spaces, embeddedMPV: inProcess, window: window,
	}, nil
}

// syncRetryStartupDelay：启动后等一会儿再补发「看完」—— 让界面先起来；开机自启时网络也多半还没好。
const syncRetryStartupDelay = 5 * time.Second

// retryPendingSyncsSoon 在 syncRetryStartupDelay 之后补发一轮（ctx 先结束就不补）。
func retryPendingSyncsSoon(ctx context.Context, p *player.Manager) {
	t := time.NewTimer(syncRetryStartupDelay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return
	case <-t.C:
	}
	p.RetryPendingSyncs(ctx)
}

// nagareExecutableDir 返回可执行文件所在目录（解析符号链接：Homebrew 的 bin/ 里是指向
// Cellar 的链接），是捆绑资源（mpv、来源插件）的锚点。
func nagareExecutableDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe), nil
}

// closeTorrentAfterTeardown 在主收尾完成后关闭磁力引擎，最后关闭共享的 v2 宿主。
func closeTorrentAfterTeardown(teardownDone <-chan struct{}, engine torrentstream.Runtime, sharedClosers ...io.Closer) <-chan struct{} {
	if engine == nil && len(sharedClosers) == 0 {
		return teardownDone
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-teardownDone
		if engine != nil {
			if err := engine.Close(); err != nil {
				log.Printf("关闭磁力引擎：%v", err)
			}
		}
		for _, c := range sharedClosers {
			if c != nil {
				if err := c.Close(); err != nil {
					log.Printf("关闭共享磁力宿主：%v", err)
				}
			}
		}
	}()
	return done
}

// run 起 HTTP 服务、放托盘、等退出。
//
// 三个退出入口（信号 / 托盘「退出」/ POST /api/shutdown）都收敛到同一个 cancel，
// 收尾路径只有一条：停播放（触发最终进度回写）→ 优雅关 HTTP → Serve 返回 → 函数返回。
func run(cfg *config.Config, configDir string, svc *services, webFS fs.FS, f flags, apiOnly bool) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	window := svc.window
	mode := backgroundMode(f.noTray, apiOnly, window)
	apiHandler, sourcesHandler, updater := buildHandlers(configDir, svc, cancel, mode)

	artLn, artPort := listenArtServer(artSameOriginEnabled(), httpserver.ListenArt)
	artOrigin := ""
	if artLn != nil {
		artOrigin = fmt.Sprintf("http://127.0.0.1:%d", artPort)
	}

	srv, ln, port, err := listenAndBuild(cfg, configDir, webFS, apiHandler, sourcesHandler, updater, windowShower(window), artOrigin)
	if err != nil {
		if artLn != nil {
			_ = artLn.Close()
		}
		return err
	}
	defer httpserver.ClearInstance(configDir)
	// 带 token 的首启 URL 只交给浏览器、窗口与托盘；日志（会落盘）里只打端口，token 到配置文件里取。
	url := launchURL(port, cfg.Token)
	// 窗口的地址要在服务开始接请求之前交给它：第二次启动的「显示窗口」一来就要建窗口，那时得知道载入哪里。
	if window {
		desktop.Init(desktop.Options{
			URL:         url,
			Origin:      fmt.Sprintf("http://127.0.0.1:%d", port),
			DataDir:     configDir,
			CacheDir:    desktopCacheDir(configDir),
			OpenBrowser: openBrowserLogged,
			Quit:        cancel,
		})
	}

	// 流端点接上磁力引擎，并把地址前缀回填给它（能力段与端口到这一步才确定）。
	// 能力段等同凭证：只交给引擎用于拼给 mpv 的地址，不进日志。
	if svc.torrent != nil {
		svc.streamBase.set(fmt.Sprintf("http://127.0.0.1:%d/stream/%s", port, srv.StreamCapability()))
		srv.SetStreamHandler(svc.torrent.Handler())
	}

	// 封面端点与封面缓存（artcache.go）。起不来只是界面没图，不阻断启动。
	artSrv, artStopped := setupArtCache(ctx, configDir, srv, artLn, artPort, apiHandler, svc)

	// 本地媒体流（浏览器内播放）。决议 A5 原本不做这件事，用户 2026-09-03
	// 要求接上；正常播放路径仍是 mpv，这条只是补一个「手边没有 mpv 时」的出路。
	srv.SetMediaHandler(api.NewMediaHandler(svc.lib))
	svc.lib.SetMediaPrefix("/media/" + srv.MediaCapability())

	// 后台检查随 ctx 退出；关闭时不需要额外等待（只有一个 HTTP GET）。
	if updater != nil {
		updater.Start(ctx)
	}
	// 作品识别同理：只读文件头、发匹配请求，退出时不必等它（结果按文件逐个落盘）
	go svc.identify.Run(ctx)
	// 上次没记到账号的「看完」（回写途中被强退、断网、关机）：媒体库与作品关联此时已经就绪，
	// 稍等片刻在后台补发，不拖住启动与界面；退出时随 ctx 停下，没补完的下次再补
	go retryPendingSyncsSoon(ctx, svc.player)

	// 首次扫描放到后台：服务与窗口先起来，扫完媒体库页的轮询 / 重扫会拿到结果
	svc.lib.RescanInBackground(func(stats api.Stats) {
		if stats.Videos > 0 {
			log.Printf("媒体库就绪：%d 个视频，%d 个剧集簇", stats.Videos, stats.Clusters)
		}
	})
	if svc.uiPreparer != nil {
		go svc.uiPreparer.Warm()
	}

	go watchSignals(ctx, cancel)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
		cancel() // 服务意外退出时也要让托盘 / 主循环收工
	}()
	// 收尾完成 = 播放、磁力等停好之后，封面缓存的索引也刷完（最多等 artCacheFlushWait）。
	// macOS ⌘Q 走 NSTerminateLater 时 tray.Run 不返回，进程在 Done 关闭后由系统结束，所以要并进同一个信号
	teardownDone := teardownOnCancel(ctx, srv, artSrv, svc.player, nil, svc.downloads, svc.sourcePlugin)
	stopped := afterArtCache(closeTorrentAfterTeardown(teardownDone, svc.torrent, svc.sharedV2Host), artStopped)

	configPath, _ := config.Path()
	log.Printf("nagare %s 已启动：http://127.0.0.1:%d/（token 见 %s）", version, port, configPath)
	if window {
		log.Print("桌面窗口：播放在 nagare 自己的窗口里")
	} else if !f.noBrowser && !apiOnly {
		openBrowserLogged(url)
	}

	// 托盘必须占着主 goroutine（macOS 要求 Cocoa 事件循环在主线程）；HTTP 服务已在后台。
	if mode == tray.ModeNone {
		<-ctx.Done()
	} else {
		log.Printf("后台形态：%s", mode)
		trayOpts := tray.Options{
			URL:     url,
			Address: baseURL(port),
			Version: version,
			OnOpen:  func() { openBrowserLogged(url) },
			OnAbout: func() { openBrowserLogged(aboutURL(port, cfg.Token)) },
			OnQuit: func() {
				log.Print("用户从托盘 / Dock 退出")
				cancel()
			},
			// macOS ⌘Q / 注销 / 关机：系统等我们答复，收尾（进度回写）完成才放行。
			Done:   stopped,
			Notice: backgroundNotice(configDir, mode),
		}
		if window {
			trayOpts = withDesktop(trayOpts, url, aboutURL(port, cfg.Token), !f.noBrowser)
			// Windows：托盘、窗口、WebView2 共用主线程上的一个消息循环；它等收尾完成（stopped）才返回
			trayOpts.Loop = desktop.MainLoop(stopped)
		}
		tray.Run(ctx, trayOpts)
	}

	<-stopped
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("HTTP 服务异常退出：%w", err)
	}
	// 自更新装好之后才走到这里：收尾已经跑完（播放停了、进度写了、磁力引擎关了），
	// 现在才能安全地把自己换成新版本。Restart 正常情况下不返回。
	if svc.restartWanted.Load() && svc.selfUpdate != nil {
		log.Print("以新版本重启…")
		if err := svc.selfUpdate.Restart(); err != nil {
			return fmt.Errorf("以新版本重启失败（新版本已经装好，手动重新打开 nagare 即可）：%w", err)
		}
	}
	log.Print("已退出")
	return nil
}

// buildHandlers 构造业务处理器（api 与磁力 / 来源插件 / 规则的 api/sources）与更新检查器。
//
// 更新检查构造失败不阻断启动 —— 播放是主线功能，少一个「有新版本」提示
// 不该让用户打不开 nagare；此时返回的 updater 为 nil，端点自然缺席。
func buildHandlers(configDir string, svc *services, cancel context.CancelFunc, mode tray.Mode) (*api.Handler, *sources.Handler, *update.Checker) {
	sh := sources.New(sourcesDeps(svc))
	deps := api.Deps{
		Store:           svc.store,
		Lib:             svc.lib,
		Player:          svc.player,
		Auth:            svc.auth,
		Lists:           svc.lists,
		Catalog:         svc.lists,
		RemoteArt:       api.NewRemoteArt(animego.DefaultBaseURL, 4096),
		AnimegoBaseURL:  animego.DefaultBaseURL,
		CatalogCacheDir: filepath.Join(configDir, "cache", "catalog"),
		MPV:             svc.mpv,
		EmbeddedMPV:     svc.embeddedMPV,
		Desktop:         desktopStatus(svc.window, svc.windowFallback),
		Version:         version,
		TorrentSettings: sh.TorrentSettings,
		Shutdown:        cancel,
		DataDir:         configDir,
		LogPath:         logfile.Path(configDir),
		BackgroundMode:  string(mode),
		EpisodeSpaces:   svc.episodeSpaces,
		PickDir: func(ctx context.Context, prompt, initialDir string) (api.PickDirResult, bool, error) {
			path, cancelled, ok, err := tray.PickDir(ctx, prompt, initialDir)
			if !ok {
				return api.PickDirResult{}, false, nil
			}
			if err != nil {
				return api.PickDirResult{}, true, err
			}
			return api.PickDirResult{Supported: true, Cancelled: cancelled, Path: path}, true, nil
		},
	}
	h := api.New(deps)
	updater, err := update.New(update.Options{
		CurrentVersion: version,
		CacheDir:       configDir,
		SelfUpdate:     svc.selfUpdate,
		// 装好新版本后不直接 exec：置位并触发根 cancel，让退出收尾（停播放、
		// 回写进度、关 HTTP、停磁力引擎）照常跑完，收尾之后 run 再 exec 新二进制。
		OnRestart: func() {
			svc.restartWanted.Store(true)
			cancel()
		},
		// 更新前把占着文件的东西停掉：mpv 进程（Windows 上会锁住内置的 mpv\），
		// 以及磁力会话（它在缓存目录里持续写盘）。
		BeforeApply: func() {
			svc.player.Stop()
			if svc.torrent != nil {
				svc.torrent.Stop()
			}
		},
	})
	if err != nil {
		log.Printf("更新检查不可用（不影响其余功能）：%v", err)
		return h, sh, nil
	}
	return h, sh, updater
}

// sourcesDeps 组装磁力 / 来源插件 / 规则端点的依赖。
func sourcesDeps(svc *services) sources.Deps {
	deps := sources.Deps{
		Store:           svc.store,
		Player:          svc.player,
		Sources:         svc.sources,
		SourcePlugin:    svc.sourcePlugin,
		TorrentCacheDir: svc.torrentCacheDir,

		DefaultDownloadDir: svc.defaultDownloadDir,
	}
	// 只在引擎真的建起来时赋值：把一个 nil 的 *Engine 装进接口字段会得到
	// 「非 nil 接口包着 nil 指针」，降级判断会失效并在调用时 panic。
	if svc.torrent != nil {
		deps.Torrent = svc.torrent
	}
	if svc.downloads != nil {
		deps.Downloads = svc.downloads
	}
	return deps
}

// registerRoutes 是挂进 /api/* 鉴权链的全部业务路由：api、磁力 / 来源插件 / 规则（api/sources）、更新检查。
func registerRoutes(apiHandler *api.Handler, sourcesHandler *sources.Handler, updater *update.Checker) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		apiHandler.Register(mux)
		// 磁力 / 来源插件 / 规则的端点：只有桌面版注册（internal/api 自己不依赖这些包）
		sourcesHandler.Register(mux)
		// 更新检查构造失败时 updater 为 nil，三个端点自然缺席（前端有对应错误态）。
		if updater != nil {
			updater.Register(mux)
		}
	}
}

// listenAndBuild 挂路由、监听端口、写实例标记，返回可服务的 Server 与 listener。
//
// 更新端点必须挂在 /api/* 的鉴权链之内（Host 白名单 + token + CSRF 头）；
// 挂到根路由上会绕开这三层防护。
func listenAndBuild(
	cfg *config.Config,
	configDir string,
	webFS fs.FS,
	apiHandler *api.Handler,
	sourcesHandler *sources.Handler,
	updater *update.Checker,
	showWindow httpserver.ShowWindowFunc,
	artOrigin string,
) (*httpserver.Server, net.Listener, int, error) {
	registerAPI := registerRoutes(apiHandler, sourcesHandler, updater)

	ln, port, err := httpserver.Listen(cfg.Port)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("无法监听本地端口：%w", err)
	}
	if port != cfg.Port {
		log.Printf("端口 %d 被占用，改用 %d", cfg.Port, port)
		cfg.Port = port
		if err := cfg.Save(); err != nil {
			// 回写失败不致命：下次启动会重新探测，只是少了端口稳定性。
			log.Printf("回写实际端口到配置失败：%v", err)
		}
	}

	// 标记「我方实例已占住这个端口」：下次启动据此决定能否做带 token 的探测。
	if err := httpserver.MarkInstance(configDir); err != nil {
		log.Printf("写入实例标记失败（下次启动会多做一次端口探测）：%v", err)
	}

	return httpserver.New(httpserver.Options{
		Token:       cfg.Token,
		Port:        port,
		WebFS:       webFS,
		Version:     version,
		RegisterAPI: registerAPI,
		ShowWindow:  showWindow,
		ArtOrigin:   artOrigin,
	}), ln, port, nil
}

// nativeDanmakuRenderer 只在桌面窗口启用时注入原生高帧率弹幕渲染层；
// 浏览器模式 / --no-window 走外部独立 mpv，必须保持 nil 以回落到 ASS 字幕轨。
func nativeDanmakuRenderer(window bool) player.DanmakuRenderer {
	if !window {
		return nil
	}
	return desktop.NativeDanmaku()
}

// pickDanmakuSpotlight 把 player 的 Spotlight 请求适配给 desktop 原生毛玻璃选番卡片。
func pickDanmakuSpotlight(ctx context.Context, req player.DanmakuSpotlightRequest) (player.DanmakuSpotlightPick, bool) {
	initial := make([]desktop.DanmakuSpotlightAnime, 0, len(req.InitialResults))
	for _, it := range req.InitialResults {
		initial = append(initial, desktop.DanmakuSpotlightAnime{
			Title:         it.Title,
			DandanAnimeID: it.DandanAnimeID,
			BgmID:         it.BgmID,
			Episodes:      it.Episodes,
		})
	}
	dReq := desktop.DanmakuSpotlightRequest{
		InitialQuery:     req.InitialQuery,
		InitialResults:   initial,
		CurrentEpisodeID: req.CurrentEpisodeID,
		Search: func(sCtx context.Context, keyword string) ([]desktop.DanmakuSpotlightAnime, error) {
			if req.Search == nil {
				return nil, nil
			}
			items, err := req.Search(sCtx, keyword)
			if err != nil {
				return nil, err
			}
			out := make([]desktop.DanmakuSpotlightAnime, 0, len(items))
			for _, it := range items {
				out = append(out, desktop.DanmakuSpotlightAnime{
					Title:         it.Title,
					DandanAnimeID: it.DandanAnimeID,
					BgmID:         it.BgmID,
					Episodes:      it.Episodes,
				})
			}
			return out, nil
		},
		Episodes: func(eCtx context.Context, anime desktop.DanmakuSpotlightAnime) ([]desktop.DanmakuSpotlightEpisode, error) {
			if req.Episodes == nil {
				return nil, nil
			}
			eps, err := req.Episodes(eCtx, player.DanmakuSpotlightAnime{
				Title:         anime.Title,
				DandanAnimeID: anime.DandanAnimeID,
				BgmID:         anime.BgmID,
				Episodes:      anime.Episodes,
			})
			if err != nil {
				return nil, err
			}
			out := make([]desktop.DanmakuSpotlightEpisode, 0, len(eps))
			for _, ep := range eps {
				out = append(out, desktop.DanmakuSpotlightEpisode{
					ID:    ep.ID,
					Num:   ep.Num,
					Title: ep.Title,
				})
			}
			return out, nil
		},
	}

	pick, ok := desktop.PickDanmakuSource(ctx, dReq)
	if !ok {
		return player.DanmakuSpotlightPick{}, false
	}
	eps := make([]player.DanmakuSpotlightEpisode, 0, len(pick.Episodes))
	for _, ep := range pick.Episodes {
		eps = append(eps, player.DanmakuSpotlightEpisode{
			ID:    ep.ID,
			Num:   ep.Num,
			Title: ep.Title,
		})
	}
	return player.DanmakuSpotlightPick{
		Anime: player.DanmakuSpotlightAnime{
			Title:         pick.Anime.Title,
			DandanAnimeID: pick.Anime.DandanAnimeID,
			BgmID:         pick.Anime.BgmID,
			Episodes:      pick.Anime.Episodes,
		},
		Episodes:  eps,
		EpisodeID: pick.EpisodeID,
	}, true
}
