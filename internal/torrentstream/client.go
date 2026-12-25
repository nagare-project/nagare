// Package torrentstream 是磁力边下边播引擎（里程碑 M3）。
//
// 它把用户提供的一条磁力链接变成一个可以拖进度条的本机视频流，交给 mpv 播放。
// 本体不内置任何磁力源，也不内置任何 tracker —— 两者都只来自用户配置。
//
// 生命周期：New → (Prepare → Stop)* → Close。同一时刻只有一个播放会话，
// 这样种子、缓存目录与优先级窗口都只有一份，不必做多路生命周期记账。
package torrentstream

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	errs "github.com/nagare-project/nagare/internal/errors"
)

// cacheDirPerm 是缓存目录权限：里面是用户正在看的内容，同机其他用户没有理由读得到。
const cacheDirPerm fs.FileMode = 0o700

// 两段等待的上限做成变量而非常量：失败路径（没人分享、缓冲上不来）的集成测试
// 要能把它们调短，否则一条用例就要干等一分钟。生产路径不改这两个值。
var (
	// metadataTimeout 是「等种子信息」的上限。没有上限的话，一条没人分享的磁力
	// 会让界面永远停在「查找分享者」，用户无法区分「在找」与「卡死」。
	//
	// 150 秒而不是 60 秒：tracker 不认识的种子只能靠 DHT 找，实测要 50–125 秒
	// （CHANGELOG 0.3.0）—— 60 秒的上限会把这些本来找得到的磁力判成「没人分享」。
	// 等待期间界面一直显示实时分享者数，15 秒连不上就提示换资源，用户随时可以取消，
	// 放宽上限只是不替用户提前放弃。
	metadataTimeout = 150 * time.Second
	// bufferTimeout 是「等起播缓冲」的上限。
	bufferTimeout = 120 * time.Second
)

const (
	// bufferStartBytes 是起播门槛：头部这么多字节到齐就可以启动 mpv（mpv 自己
	// 还有一层缓存）。它比 startupHeadBytes（16MB，弹幕匹配哈希的取样长度）小是
	// 有意的分工 —— 起播不等哈希，哈希在后台由钉住的头部补齐。
	bufferStartBytes = 8 * 1024 * 1024
	// statusPollInterval 是等待期间刷新状态与复查就绪的间隔。
	statusPollInterval = 250 * time.Millisecond
	// gatePollInterval 是起播缓冲期间复查门槛的间隔。缓冲期只有门槛可请求（见 session.openGate）：
	// 门槛最后一块到了之后，每个 peer 都没有可请求的块、整个 swarm 闲着等这一次复查 ——
	// 按 statusPollInterval 查的话会白白空等最多四分之一秒。只查门槛这几片，开销很小。
	gatePollInterval = 40 * time.Millisecond
	// cacheStatInterval 是缓存占用的重算节流。Status 会被界面按秒轮询，
	// 每次都走一遍全盘会把「看一眼状态」变成一次 IO 负担。
	cacheStatInterval = 2 * time.Second

	// maxUnverifiedBytes 是 anacrolix 同时「在下、还没校验」的分片总量上限
	// （ClientConfig.MaxUnverifiedBytes，默认 64MB）。可请求的分片按档位从高到低累计，
	// 到这个数就截止，预算外的低档分片根本不会被请求。
	//
	// 128MB 是按优先级窗口算出来的：一个 reader 的四档窗口约 67MB，16MB 分片下按整片
	// 取整最多占 6 片（96MB），再加启动期钉住的头尾各一片，正好 128MB。默认的 64MB 在
	// 大分片合集里只够 4 片 —— Readahead 档永远轮不到，弹幕哈希的 reader 与 mpv 的
	// reader 还会互相挤掉对方的 Next 档。抬高预算只会在每个 peer 按档位排好的请求队列
	// 【末尾】多排一些低档请求，高档请求永远排在前面。
	maxUnverifiedBytes = 128 << 20
)

// 播放阶段。界面按它显示分阶段状态条（决议 M3-8）。
const (
	PhaseIdle      = "idle"
	PhaseMetadata  = "metadata"
	PhaseSelecting = "selecting"
	PhaseBuffering = "buffering"
	PhaseReady     = "ready"
)

// Config 是用户可调的配置（与 store.TorrentConfig 字段一一对应）。
type Config struct {
	// Seeding：停止播放后是否继续做种，默认关。
	//
	// 它映射到 anacrolix 的 ClientConfig.Seed。关掉【不等于】播放期间不上传：
	// PeerConn.uploadAllowed 在 t.seeding() 为假时仍会走互惠分支，只是把上传
	// 限制在「不超过已下载量 + 100KiB」；下载停止后对端不再有我们想要的分片，
	// 上传自然收敛到零。也就是播放期间正常参与交换（协议必需），停播即停做种，
	// 正是决议 M3-2 要的语义。
	Seeding bool
	// Trackers 只对【公开】种子补充，默认空、不硬编码。
	Trackers []string
	// AutoUpdateTrackers enables automatic public tracker updates when supported by the backend.
	AutoUpdateTrackers bool
	// PeerFilterRuleURL specifies an optional remote peer-filter rule list URL.
	PeerFilterRuleURL string
	// PortForwarding：UPnP/NAT-PMP 自动端口映射。
	PortForwarding bool
	// ListenPort 是 BT 监听端口；0 表示交由系统分配。
	ListenPort int
}

// normalized 返回清洗过的副本：Trackers 深拷贝并过滤非法地址，
// 避免调用方之后改动切片影响引擎，也避免非法地址流到 AddTrackers。
func (c Config) normalized() Config {
	c.Trackers, _ = NormalizeTrackers(c.Trackers)
	return c
}

// needsNewClient 判断两份配置的差异是否只能靠重建 torrent client 生效。
// 这三项都是 ClientConfig 的构造期参数，运行时改字段是数据竞争（anacrolix
// 全仓无锁读 config），-race 会抓到，不能走那条路。
func (c Config) needsNewClient(other Config) bool {
	return c.Seeding != other.Seeding ||
		c.ListenPort != other.ListenPort ||
		c.PortForwarding != other.PortForwarding
}

// Options 是构造引擎的输入。
type Options struct {
	FocusedStartup bool
	// CacheDir 是分片落盘目录，调用方给 <配置目录>/cache/torrent。
	// 不用系统临时目录：那里可能被系统在播放中途清理掉。
	CacheDir string
	// DHTCacheDir is the directory for persisted DHT routing state when supported.
	DHTCacheDir string
	// Version is the application version string exposed to torrent user agents.
	Version string
	// StreamBase 返回 "http://127.0.0.1:<port>/stream/<capability>"（不带尾斜杠）。
	// 用函数而不是字符串：能力段每进程轮换，取值必须是调用时的最新值。
	StreamBase func() string
	Config     Config
}

// BackendInfo identifies the active torrent runtime implementation.
type BackendInfo struct {
	Engine         string `json:"engine"`                   // "rqbit" or "anacrolix"
	FallbackReason string `json:"fallbackReason,omitempty"` // populated if rqbit fell back to anacrolix
}

// Runtime is the common interface implemented by torrentstream engines.
type Runtime interface {
	Prepare(ctx context.Context, req PrepareRequest) (PrepareResult, error)
	Stop()
	Status() Status
	CacheBytes() int64
	ClearCache() error
	SetConfig(c Config) (bool, error)
	RestartRequired() bool
	Handler() http.Handler
	Close() error
	BackendInfo() BackendInfo
}

var _ Runtime = (*Engine)(nil)

// Engine 是磁力播放引擎。方法可并发调用。
type Engine struct {
	focused    bool
	cacheDir   string
	version    string
	streamBase func() string

	// rootCtx 跟随 New/Close，是所有会话 ctx 的父。
	// 会话【绝不能】挂在 Prepare 传进来的 ctx 上：那是 HTTP 请求的 ctx，
	// 响应一返回就被取消，mpv 会在刚起来的瞬间断流。
	rootCtx    context.Context
	rootCancel context.CancelFunc

	dhtStore    *dhtNodeStore
	blocklist   *TTLIPBlocklist
	peerFilter  *PeerFilter
	trackerSync *trackerSyncer
	bgWg        sync.WaitGroup

	// prepMu 串行化 Prepare 与 client 重建：一次只播一个种子，
	// 两次准备没有并行的意义，重建期间也不能有人来开播。
	prepMu    sync.Mutex
	cleanupMu sync.Mutex

	mu  sync.Mutex
	cfg Config
	// liveCfg 是当前这个 client 实际是用哪份配置建起来的。
	// 它与 cfg 的差异就是「还没生效、要重启才生效」的精确定义 ——
	// 比记一个粘性布尔值准：改回去之后差异自动消失，不需要谁来清标志。
	liveCfg Config
	client  *torrent.Client
	sess    *session
	closed  bool
	// fetchMetaInfo 只在 Plugin API 返回 torrentUrl 且没有 magnet/infoHash 时使用。
	// 字段留作注入点，让端到端测试不需要访问真实网络。
	fetchMetaInfo func(context.Context, string) (*metainfo.MetaInfo, error)
	// rebuildErr 记「client 重建失败且回滚也失败」的死态，
	// 让后续调用拿到明确错误而不是对着 nil client panic。
	rebuildErr error

	cacheMu    sync.Mutex
	cacheBytes int64
	cacheAt    time.Time
}

// New 建立引擎：清空并重建缓存目录，然后起 torrent client。
func New(opts Options) (*Engine, error) {
	if strings.TrimSpace(opts.CacheDir) == "" {
		return nil, errs.New(errs.CategoryInternal, "torrentstream.new",
			"磁力缓存目录未配置", "这是 nagare 自身的问题，请反馈")
	}
	cacheDir := filepath.Clean(opts.CacheDir)
	base := opts.StreamBase
	if base == nil {
		base = func() string { return "" }
	}
	cfg := opts.Config.normalized()

	rootCtx, rootCancel := context.WithCancel(context.Background())
	dhtDir := defaultDHTCacheDir(cacheDir, opts.DHTCacheDir)
	rulesDir := filepath.Join(filepath.Dir(dhtDir), "torrent-rules")
	trackerDir := filepath.Join(filepath.Dir(cacheDir), "torrent-trackers")

	dhtStore := newDHTNodeStore(dhtDir)
	blocklist := NewTTLIPBlocklist(rootCtx, defaultBlocklistTTL, defaultBlocklistMaxEntries)
	peerFilter := NewPeerFilter(rootCtx, blocklist, rulesDir)
	if cfg.PeerFilterRuleURL != "" {
		if err := peerFilter.SetRuleURL(cfg.PeerFilterRuleURL); err != nil {
			log.Printf("torrent/peerfilter: 忽略无效的规则 URL：%v", err)
		}
	}
	trackerSync := newTrackerSyncer(rootCtx, trackerDir)
	if cfg.AutoUpdateTrackers {
		trackerSync.EnsureFresh()
	}

	engine := &Engine{
		focused:       opts.FocusedStartup,
		cacheDir:      cacheDir,
		version:       normalizeClientVersion(opts.Version),
		streamBase:    base,
		cfg:           cfg,
		fetchMetaInfo: fetchTorrentMetaInfo,
		rootCtx:       rootCtx,
		rootCancel:    rootCancel,
		dhtStore:      dhtStore,
		blocklist:     blocklist,
		peerFilter:    peerFilter,
		trackerSync:   trackerSync,
	}
	// 启动即清空（决议 M3-4）：分片完成状态只在内存里，残留文件对下一次播放
	// 没有任何价值。先删后建，「磁盘被逐次播放写满」这类故障在结构上消失，
	// 也就不需要 LRU 记账。
	if err := engine.purgeCache(); err != nil {
		engine.shutdownBackground()
		return nil, err
	}
	client, err := engine.createClient(cfg)
	if err != nil {
		engine.shutdownBackground()
		return nil, err
	}
	engine.client = client
	engine.liveCfg = cfg
	engine.startDHTFlushLoop()
	return engine, nil
}

type clientHardeningOptions struct {
	version    string
	dhtStore   *dhtNodeStore
	blocklist  *TTLIPBlocklist
	peerFilter *PeerFilter
}

func (e *Engine) clientHardeningOpts() clientHardeningOptions {
	return clientHardeningOptions{
		version:    e.version,
		dhtStore:   e.dhtStore,
		blocklist:  e.blocklist,
		peerFilter: e.peerFilter,
	}
}

func (e *Engine) createClient(cfg Config) (*torrent.Client, error) {
	if reflect.ValueOf(newClient).Pointer() == reflect.ValueOf(newTorrentClient).Pointer() {
		return newTorrentClientWithOptions(e.cacheDir, cfg, e.clientHardeningOpts())
	}
	return newClient(e.cacheDir, cfg)
}

func (e *Engine) startDHTFlushLoop() {
	if e.dhtStore == nil {
		return
	}
	e.bgWg.Add(1)
	go func() {
		defer e.bgWg.Done()
		ticker := time.NewTicker(dhtFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-e.rootCtx.Done():
				return
			case <-ticker.C:
				e.flushDHTNodes()
			}
		}
	}()
}

func (e *Engine) flushDHTNodes() {
	if e.dhtStore == nil {
		return
	}
	e.mu.Lock()
	client := e.client
	e.mu.Unlock()
	if client == nil {
		return
	}
	if err := e.dhtStore.SaveFromClient(client); err != nil {
		log.Printf("torrent/dht: 定时持久化节点失败：%v", err)
	}
}

func (e *Engine) shutdownBackground() {
	if e.rootCancel != nil {
		e.rootCancel()
	}
	e.bgWg.Wait()
	if e.peerFilter != nil {
		e.peerFilter.Close()
	}
	if e.trackerSync != nil {
		e.trackerSync.Wait()
	}
	if e.blocklist != nil {
		<-e.blocklist.gcDone
	}
}

// newClient 是 torrent client 的构造点。做成变量是为了让集成测试注入一个
// 完全不出网的 client —— 默认配置带公共 DHT bootstrap 节点，跑测试不该发包出去。
var newClient = newTorrentClient

// newTorrentClient 按配置组装 anacrolix client。
func newTorrentClient(cacheDir string, cfg Config) (*torrent.Client, error) {
	return newTorrentClientWithOptions(cacheDir, cfg, clientHardeningOptions{})
}

func newTorrentClientWithOptions(cacheDir string, cfg Config, opts clientHardeningOptions) (*torrent.Client, error) {
	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = cacheDir
	// 分片完成状态放内存（NewMapPieceCompletion）：磁盘上只剩媒体文件本身，
	// 于是 os.RemoveAll(cacheDir) 既安全又彻底 —— 没有一个需要保住的状态库。
	tc.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   cacheDir,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	tc.NoDefaultPortForwarding = !cfg.PortForwarding
	tc.ListenPort = cfg.ListenPort
	// 边下边播在国内网络下经常遇到不可达海外节点，缩短拨号/握手超时并扩大半开槽位，
	// 避免死节点占满默认 25 槽长达 20 秒拖慢 metadata 与起播缓冲。
	tc.NominalDialTimeout = 8 * time.Second
	tc.MinDialTimeout = 3 * time.Second
	tc.HandshakesTimeout = 4 * time.Second
	// DHT 与 PEX 保持默认开启：本体不内置 tracker，peer 发现全靠这两者。
	//
	// ⚠️ 私有种子（BEP 27）：anacrolix 从 v1.62.0 起会在【拿到 info 之后】对私有种子
	// 停掉 DHT 宣告、PEX 与本地发现（torrent.go 的 isPrivate）。但 private 标记只存在于
	// info 字典里，磁力要先靠 DHT（和挂上的公共 tracker）找 peer 才拿得到 info —— 等它能
	// 判断时 infohash 已经公开查询过了，上游这一步在磁力这条路上来不及。
	// 处理办法见 session.go：拿到 info 后一旦发现是私有种子就立刻中止会话并明确
	// 告知用户（见 errPrivateTorrent）。
	tc.DisableWebseeds = true   // 磁力的 ws= 参数会被当 webseed 执行：等于让用户粘的链接指使 nagare 对任意 URL 发 HTTP 请求
	tc.DisableWebtorrent = true // WebRTC 对等体不在设计范围内，开着还会牵出 ICE/STUN 的第三方出站
	// 每个 peer 只挂它 1.5 秒送得完的请求：做种的人少或网络 QoS 突降时，慢 peer 手上挂着的
	// 一大批请求里只要有一块是播放位置的下一块，mpv 就要干等它整批发完（见 pacer.go）。
	installRequestPacer(tc)
	hOpts := hardeningOptions{
		Version:    opts.version,
		Seeding:    cfg.Seeding,
		PeerFilter: opts.peerFilter,
	}
	if opts.blocklist != nil {
		hOpts.IPBlocklist = opts.blocklist
	}
	applyTorrentHardening(tc, hOpts)
	if opts.dhtStore != nil {
		opts.dhtStore.ConfigureClient(tc)
	}

	// anacrolix 默认把大量调试日志刷到 stderr，会淹掉 nagare 自己的日志；
	// 而 tracker/peer 地址里可能带 passkey 一类凭证，也不该落盘。整条丢弃。
	// 只设 Slogger 就够：Logger 为零值时，anacrolix 会把模拟日志接到
	// Slogger 的 handler 上（client.go getLoggers），不会再回落到 stderr。
	tc.Slogger = slog.New(slog.DiscardHandler)

	client, err := torrent.NewClient(tc)
	if err != nil {
		return nil, errs.Wrap(errs.CategoryTorrent, "torrentstream.client",
			"磁力引擎启动失败", "在设置里换一个 BT 监听端口后重试（当前端口可能被占用）", err)
	}
	return client, nil
}

// Handler 返回流端点处理器，由 httpserver 在校验完能力段后转发进来。
func (e *Engine) Handler() http.Handler { return streamHandler{src: e} }

// BackendInfo returns metadata describing the active torrent engine.
func (e *Engine) BackendInfo() BackendInfo {
	return BackendInfo{Engine: "anacrolix"}
}

// SetConfig 更新配置。
//
// Trackers 立即生效（下一次补 tracker 时读新值）。Seeding / ListenPort /
// PortForwarding 是 client 的构造期参数：没有活动会话时就地重建 client，
// 因此也立即生效；正在播时不重建（会把这一集掐掉），返回 restartRequired = true。
func (e *Engine) SetConfig(c Config) (bool, error) {
	c = c.normalized()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return false, errEngineClosed()
	}
	old := e.cfg
	e.cfg = c
	rebuild := c.needsNewClient(old)
	active := e.sess != nil
	ruleURLChanged := c.PeerFilterRuleURL != old.PeerFilterRuleURL
	autoTrackersEnabled := c.AutoUpdateTrackers && !old.AutoUpdateTrackers
	e.mu.Unlock()

	if ruleURLChanged && e.peerFilter != nil {
		if err := e.peerFilter.SetRuleURL(c.PeerFilterRuleURL); err != nil {
			log.Printf("torrent/peerfilter: 忽略无效的规则 URL：%v", err)
		}
	}
	if autoTrackersEnabled && e.trackerSync != nil {
		e.trackerSync.EnsureFresh()
	}

	switch {
	case !rebuild:
		return false, nil
	case active:
		return true, nil
	default:
		return e.rebuildClient(c, old)
	}
}

// rebuildClient 就地换掉 torrent client。
//
// BT 监听端口是独占的，必须先关掉旧 client 才能重建，所以没有「保住旧 client」
// 这个选项：新配置起不来就回滚到旧配置再起一次，让用户至少能继续用改动前那套；
// 连回滚都失败才把引擎标成不可用。
func (e *Engine) rebuildClient(next, prev Config) (bool, error) {
	e.prepMu.Lock()
	defer e.prepMu.Unlock()
	e.cleanupMu.Lock()
	defer e.cleanupMu.Unlock()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return false, errEngineClosed()
	}
	if e.sess != nil {
		// 刚才那一瞬间有人开播了：不掐掉正在播的这一集。
		e.mu.Unlock()
		return true, nil
	}
	old := e.client
	e.client = nil
	e.mu.Unlock()

	if e.dhtStore != nil && old != nil {
		if err := e.dhtStore.SaveFromClient(old); err != nil {
			log.Printf("torrent/dht: 重建前持久化节点失败：%v", err)
		}
	}
	closeClient(old)
	if err := e.purgeCache(); err != nil {
		log.Printf("torrent: 重建磁力引擎时清理缓存失败：%v", err)
	}

	client, err := e.createClientAfterRelease(next)
	if err == nil {
		e.mu.Lock()
		if e.closed {
			// Close 现在也要 prepMu，正常走不到这里；留着是纵深防御 ——
			// 万一将来有人加了一条不持锁的关闭路径，也不至于留下一个没人关的 client。
			e.mu.Unlock()
			closeClient(client)
			return false, errEngineClosed()
		}
		e.client, e.liveCfg, e.rebuildErr = client, next, nil
		e.mu.Unlock()
		return false, nil
	}

	// 这两条失败都要落日志：返回值只到得了那一次设置保存的响应里，而回滚失败
	// 的后果（引擎死态）要到用户下一次点播放才暴露，那时没有任何线索可查。
	log.Printf("torrent: 按新配置重建磁力引擎失败，回滚到旧配置：%v", err)
	fallback, rollbackErr := e.createClientAfterRelease(prev)
	e.mu.Lock()
	e.client = fallback           // 回滚也失败时是 nil
	e.cfg, e.liveCfg = prev, prev // 生效的是旧配置，存的也必须是旧配置
	if rollbackErr != nil {
		log.Printf("torrent: 回滚旧配置也失败，磁力引擎不可用直到重启：%v", rollbackErr)
		e.rebuildErr = errs.Wrap(errs.CategoryTorrent, "torrentstream.rebuild",
			"磁力引擎重启失败", "重启 nagare 后重试", rollbackErr)
	}
	e.mu.Unlock()
	return false, err
}

// 重建 client 时等旧监听端口释放的上限与探测间隔。
//
// anacrolix 的 Client.Close 把每个 socket 的 Close 丢进 goroutine 就返回
// （v1.62.0 client.go:466 `go s.Close()`），所以 closeClient 返回那一刻端口多半还被
// 占着；紧接着在同一端口上起新 client 会撞 EADDRINUSE，回滚走同一端口再撞一次，
// 引擎就被标成死态。真机上第一次切换做种开关就复现了。等的只是我们自己刚关掉的
// socket，正常几十毫秒内放开；三秒还占着就真是别的程序占了端口，照常报错。
const (
	rebindGrace    = 3 * time.Second
	rebindInterval = 50 * time.Millisecond
)

// createClientAfterRelease 在 EADDRINUSE 上短暂重试；其他错误原样立刻返回。
func (e *Engine) createClientAfterRelease(cfg Config) (*torrent.Client, error) {
	deadline := time.Now().Add(rebindGrace)
	for {
		client, err := e.createClient(cfg)
		if err == nil || !isAddrInUse(err) || time.Now().After(deadline) {
			return client, err
		}
		time.Sleep(rebindInterval)
	}
}

// closeClient 丢掉残留种子并关闭 client，错误只记日志。
func closeClient(client *torrent.Client) {
	if client == nil {
		return
	}
	for _, t := range client.Torrents() {
		t.Drop()
	}
	for _, err := range client.Close() {
		log.Printf("torrent: 关闭磁力引擎时出错：%v", err)
	}
}

// Close 停会话、关 client、清空缓存目录。可重复调用。
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	sess := e.sess
	e.sess = nil
	cancel := e.rootCancel
	e.mu.Unlock()

	if sess != nil {
		sess.close()
	}
	// 顺序要紧：先取消根 ctx。在途的 Prepare 正卡在「等元数据 / 等缓冲」那两个
	// select 上，取消后它立刻返回并交还 prepMu —— 否则下面抢锁会把退出拖上一分钟。
	if cancel != nil {
		cancel()
	}

	// 必须拿到 prepMu 才能收 client：否则一个正卡在 newClient 里的 rebuildClient
	// 会在 Close 跑完之后把刚建好的 client 写回 e.client，那个 client 再没有人关，
	// 监听端口与 DHT 会一直活到进程退出。
	e.prepMu.Lock()
	defer e.prepMu.Unlock()
	e.cleanupMu.Lock()
	defer e.cleanupMu.Unlock()

	e.mu.Lock()
	client := e.client
	e.client = nil
	e.mu.Unlock()
	if e.dhtStore != nil && client != nil {
		if err := e.dhtStore.SaveFromClient(client); err != nil {
			log.Printf("torrent/dht: 退出时持久化节点失败：%v", err)
		}
	}
	closeClient(client)
	e.shutdownBackground()

	// 退出清空（决议 M3-4）。删不掉不致命：Windows 上文件可能还被占用，
	// 下次启动的「启动即清空」会把它收拾干净。
	if err := os.RemoveAll(e.cacheDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("torrent: 退出时清理缓存目录失败（下次启动会重试）：%v", err)
	}
	return nil
}

// CacheBytes 返回缓存目录占用（字节）。按 cacheStatInterval 节流，
// 界面按秒轮询状态时不会每次都走一遍全盘。
func (e *Engine) CacheBytes() int64 {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	if !e.cacheAt.IsZero() && time.Since(e.cacheAt) < cacheStatInterval {
		return e.cacheBytes
	}
	e.cacheBytes = dirSize(e.cacheDir)
	e.cacheAt = time.Now()
	return e.cacheBytes
}

// ClearCache 停掉当前会话并清空缓存目录。
func (e *Engine) ClearCache() error {
	e.cleanupMu.Lock()
	defer e.cleanupMu.Unlock()
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return errEngineClosed()
	}
	return e.stopAndPurge(nil, true)
}

// purgeCache 删掉整个缓存目录再重建。一次只播一个种子，
// 因此「整目录删掉」就是「删掉这次的分片」，不需要按种子挑文件。
func (e *Engine) purgeCache() error {
	if err := removeAllRetrying(e.cacheDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// 等过宽限期仍被占用（Windows 上多半是 mpv 还开着那个文件），记日志后仍然报出去 ——
		// 「以为清干净了其实没清」比报错更糟。
		log.Printf("torrent: 清理缓存目录失败：%v", err)
		return errs.Wrap(errs.CategoryStorage, "torrentstream.purge",
			"清理磁力缓存失败", "关掉可能占用这些文件的程序（比如 mpv）后重试，或在设置里换一个数据目录", err)
	}
	if err := os.MkdirAll(e.cacheDir, cacheDirPerm); err != nil {
		return errs.Wrap(errs.CategoryStorage, "torrentstream.purge",
			"无法创建磁力缓存目录", "检查磁盘剩余空间与目录权限后重试", err)
	}
	e.cacheMu.Lock()
	e.cacheBytes, e.cacheAt = 0, time.Now()
	e.cacheMu.Unlock()
	return nil
}

// 删缓存目录时等文件句柄释放的上限与间隔。
//
// Windows 不允许删除还被打开着的文件，而停播 / 关引擎那一刻句柄未必放完：
// 流端点的 reader 在另一个 goroutine 里收尾，anacrolix 关 client 也是异步的
// （见 closeClient 上面的注释）。windows-latest 的 CI 上同进程集成测试退出时清缓存
// 报「being used by another process」，而且等 3 秒也没放开 —— 连做种方那份文件都
// 被占着，更像是 runner 上的杀软 / 索引器在扫新写入的文件，尚未定论（见 ci.yml 里
// Windows job 的说明）。这里的重试只兜「句柄晚几百毫秒才放」这一种情况；
// unix 上删除打开中的文件本来就成功，重试不会触发。
const (
	purgeGrace    = 3 * time.Second
	purgeInterval = 100 * time.Millisecond
)

// removeAll 是 os.RemoveAll 的注入点：单测用它模拟「前几次被占用」。
var removeAll = os.RemoveAll

// removeAllRetrying 在宽限期内重试删除；最后一次的错误原样返回。
func removeAllRetrying(dir string) error {
	deadline := time.Now().Add(purgeGrace)
	for {
		err := removeAll(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(purgeInterval)
	}
}

// DirBytes returns the total size in bytes of all regular files under dir.
// Unreadable entries are skipped.
func DirBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// dirSize 累加目录下所有普通文件的大小。读不到的条目跳过 —— 这是给界面看的
// 占用估计，不值得为一个瞬时消失的临时文件整体失败。
func dirSize(dir string) int64 {
	return DirBytes(dir)
}

// activeClient 取当前可用的 client，取不到时给出分类错误而不是返回 nil。
func (e *Engine) activeClient() (*torrent.Client, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errEngineClosed()
	}
	if e.client == nil {
		if e.rebuildErr != nil {
			return nil, e.rebuildErr
		}
		return nil, errs.New(errs.CategoryTorrent, "torrentstream.client",
			"磁力引擎不可用", "重启 nagare 后重试")
	}
	return e.client, nil
}

func errEngineClosed() error {
	return errs.New(errs.CategoryInternal, "torrentstream",
		"磁力引擎已关闭", "重启 nagare 后重试")
}

// trackers 返回当前配置里的 tracker 列表副本；开启自动更新时合并同步到的公共 tracker。
func (e *Engine) trackers() []string {
	e.mu.Lock()
	base := append([]string(nil), e.cfg.Trackers...)
	autoUpdate := e.cfg.AutoUpdateTrackers
	e.mu.Unlock()

	if !autoUpdate || e.trackerSync == nil {
		return base
	}
	e.trackerSync.EnsureFresh()
	synced := e.trackerSync.Trackers()
	merged := make([]string, 0, len(base)+len(synced))
	merged = append(merged, base...)
	merged = append(merged, synced...)
	kept, _ := NormalizeTrackers(merged)
	return kept
}

// trackersForAdd 返回指定种子可补充的 tracker 列表；BEP 27 私有种子永远返回 nil。
func (e *Engine) trackersForAdd(info *metainfo.Info) []string {
	return trackersFor(info, e.trackers())
}

// RestartRequired 表示「已保存的配置里，有构造期参数还没被正在跑的 client 采纳」。
//
// 它必须能活过一次页面刷新：只在一次响应里出现的「重启后生效」等于没提示，
// 用户刷新一下就会以为改动已经生效了。
func (e *Engine) RestartRequired() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.needsNewClient(e.liveCfg)
}

// listenPort 返回 BT 监听端口（还没监听上时为 0）。
//
// 不导出：这是集成测试把「同进程做种方」接到引擎上的唯一入口
// （两边都不出网，端口号是它们之间唯一的牵线），不该出现在公开 API 里。
func (e *Engine) listenPort() int {
	e.mu.Lock()
	client := e.client
	e.mu.Unlock()
	if client == nil {
		return 0
	}
	return client.LocalPort()
}

// seedingEnabled 返回当前的做种开关（Status 用）。
func (e *Engine) seedingEnabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.Seeding
}
