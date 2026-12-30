package torrentstream

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
)

// Downloader 是「下载」按钮背后的东西：把一个种子完整下到用户的下载目录，下完进本地媒体库。
//
// 它与边下边播（Engine）是两条互不相干的路：
//   - 边下边播停播即删分片、一次一个（决议 M3-4）；下载是用户明确要留下来的，可以同时好几条，活过重启。
//   - 各用各的 BT client：Engine 改端口 / 做种开关时会重建 client，不能把下载一起掐掉。
//     下载的 client 懒建 —— 没有在下的任务就不起，也就不出网。
//
// 没下完的数据落在 <下载目录>/.nagare-incomplete/<infohash>/：库扫描整个跳过这个目录
// （library.IncompleteDirName），分片完成状态存在同目录的 bbolt 文件里，重启后不用整部重新校验。
// 下完挪到 <下载目录>/ 下：合集种子保留原有顶层目录，单文件种子以完整视频文件名（含扩展名）新建子目录再把文件放进去
// （重名在扩展名前加「 (2)」），与媒体库的单集包目录格式一致，再通知调用方重扫媒体库。同一块盘里挪只是改名，不复制。
//
// 下完即停：不继续做种（与「持续做种」开关无关，那个开关管的是边下边播）。
type Downloader struct {
	opts DownloaderOptions

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	blocklist   *TTLIPBlocklist
	peerFilter  *PeerFilter
	trackerSync *trackerSyncer

	mu     sync.Mutex
	moveMu sync.Mutex // 串行化落盘改名，避免并发完成同名任务时撞名
	client *torrent.Client
	tasks  map[string]*downloadTask
	// adding 是正在 Add 里、还没进 tasks 的 infohash：同一个种子同时点两次下载，第二次直接返回第一次那条
	adding map[string]bool
	closed bool
}

// DownloadStore 是下载任务的持久化（*store.Store 实现）。
type DownloadStore interface {
	Downloads() []store.Download
	Download(id string) (store.Download, bool)
	PutDownload(store.Download) error
	UpdateDownload(id string, mutate func(*store.Download)) (bool, error)
	DeleteDownload(id string) (bool, error)
}

// DownloaderOptions 是构造下载器的输入。函数字段在用到时才读，设置改了就按新的来。
type DownloaderOptions struct {
	Store DownloadStore
	// Root 返回当前的下载目录（绝对路径）。只影响之后新加的任务：老任务记着自己的目录。
	Root func() string
	// Trackers 返回要补的 tracker（与边下边播同一份配置；私有种子一律不补）。
	Trackers func() []string
	// PortForwarding 返回要不要做 UPnP/NAT-PMP 端口映射，建 client 时读一次。
	PortForwarding func() bool
	// OnComplete 在一条任务下完、文件挪进 root 之后调用（把 root 加进媒体库并重扫）。在后台 goroutine 里调。
	OnComplete func(root string)
	// Version 是暴露给 BT 扩展握手的客户端版本（可选，默认 "dev"）。
	Version string
	// PeerFilterRuleURL 是可选的远程反吸血规则列表 URL（HTTPS）。
	PeerFilterRuleURL string
	// CacheDir 是规则与公共 tracker 缓存的可选目录；为空时仅内存生效。
	CacheDir string
	// AutoUpdateTrackers 可选：是否启用自动更新公共 tracker。
	AutoUpdateTrackers func() bool
}

// DownloadRequest 是新加一条下载：磁力或种子文件地址二选一。
type DownloadRequest struct {
	Magnet     string
	TorrentURL string
	Title      string
}

// DownloadView 是界面看的一条任务：持久化的记录，加上正在下的那几条的实时进度。
// DownloadFileView exposes a safe, non-private view of one file inside a download job.
type DownloadFileView struct {
	FileIdx  int    `json:"fileIdx"`
	Name     string `json:"name"`
	Length   int64  `json:"length"`
	Selected bool   `json:"selected"`
}

type DownloadView struct {
	store.Download
	BytesDone      int64  `json:"bytesDone"`
	Peers          int    `json:"peers"`
	Seeders        int    `json:"seeders"`
	DownRate       int64  `json:"downRate"`
	Phase          string `json:"phase,omitempty"`
	ErrorCode      string `json:"errorCode,omitempty"`
	PendingAction  string `json:"pendingAction,omitempty"`
	CanPause       bool   `json:"canPause,omitempty"`
	CanResume      bool   `json:"canResume,omitempty"`
	CanSelect      bool   `json:"canSelect,omitempty"`
	SelectionRev   int    `json:"selectionRev,omitempty"`
	Exported       bool   `json:"exported,omitempty"`
	Seeding        bool   `json:"seeding,omitempty"`
	UpRate         int64  `json:"upRate,omitempty"`
	UploadedBytes  int64  `json:"uploadedBytes,omitempty"`
	CanStopSeeding bool   `json:"canStopSeeding,omitempty"`
}

// Active reports whether this download should keep background services alive.
// Paused v2 jobs map legacy State to "downloading" for older clients, so Phase
// takes precedence when present.
func (v DownloadView) Active() bool {
	if v.Phase != "" {
		switch v.Phase {
		case "paused", "done", "failed":
			return false
		case "metadata", "queued", "checking", "downloading", "verified", "committing", "removing":
			return true
		}
	}
	return v.Download.Active()
}

type downloadTask struct {
	id      string
	staging string
	tor     *torrent.Torrent
	storage storage.ClientImplCloser
	cancel  context.CancelFunc

	// 以下由 Downloader.mu 保护
	writeErr   error
	sampleAt   time.Time
	sampleRead int64
	rate       int64
	// maxDone 是已上报过的最高完成字节数：anacrolix 的 BytesCompleted 含未通过 SHA-1
	// 校验的脏块，分片校验失败重下时会突然扣掉整片大小，用高水位避免进度条倒退。
	maxDone int64
}

const (
	// metaFileName 是暂存目录里存的一份种子信息：续传不用再靠 DHT 找元数据。
	metaFileName = ".meta.torrent"
	// boltFileName 是 anacrolix bbolt 分片完成记录的文件名（storage.NewBoltPieceCompletion 定的）。
	boltFileName = ".torrent.bolt.db"

	// downloadDirPerm 是下载完成后在用户下载目录下新建文件夹的权限（受 umask 约束）。
	downloadDirPerm fs.FileMode = 0o755

	// 下载器并发与管道参数：
	//   - 默认 MaxUnverifiedBytes=64MiB 在 16MiB 大分片种子里只能同时拉 4 片，
	//     慢 peer 拖住其中一片就会堵住整条管道；提到 256MiB 允许并行拉取更多分片。
	//   - 适度抬高单种连接数、半开连接、拨号速率、tracker 储备 peer 水位与并发校验数：
	//     默认 DialRateLimiter=10/s 会卡住 40/120 的半开连接池；默认 TorrentPeersLowWater=50
	//     低于单种 80 连接上限，会导致储备候选低于连接目标前就提前把 tracker NumWant 降为 0。
	//   - HandshakesTimeout=8s 放宽跨国/高延迟 MSE 握手；StealRequestGrace 保持默认 0，
	//     因 anacrolix v1.62.0 未启用 updateRequestsTimer，非零宽限期会导致尾部快节点抢块被拒后无人再唤醒。
	downloadMaxUnverifiedBytes = 256 << 20
	downloadEstablishedConns   = 80
	downloadHalfOpenConns      = 40
	downloadTotalHalfOpenConns = 120
	downloadPeersLowWater      = 160
	downloadPeersHighWater     = 1000
	downloadDialRateLimit      = rate.Limit(30)
	downloadDialRateBurst      = 60
	downloadHandshakesTimeout  = 8 * time.Second
	downloadPieceHashers       = 4
)

// newDownloadClient 是下载 client 的构造点；做成变量让测试注入不出网的 client。
var newDownloadClient = newDownloadTorrentClient

// newDownloadClientConfig 构造下载器专用的 anacrolix 配置。
//
// 不安装边下边播专用的 requestPacer：pacer 会把抖动或慢启动 peer 的请求上限压低到 8 块（128KiB），
// 而 anacrolix 必须整批收完才发下一批（isLowOnRequests），在公网 RTT 下会把单节点吞吐锁死在几十 KB/s。
// 整部下载没有顺序播放头，不需要牺牲管道深度去防单个播放块阻塞。
func newDownloadClientConfig(portForwarding bool) *torrent.ClientConfig {
	return newDownloadClientConfigWithOptions(portForwarding, "", nil, nil)
}

func newDownloadClientConfigWithOptions(portForwarding bool, version string, blocklist *TTLIPBlocklist, peerFilter *PeerFilter) *torrent.ClientConfig {
	tc := torrent.NewDefaultClientConfig()
	// 每个任务自带存储（见 start），默认存储不会被用到；显式给一个，免得 anacrolix 按 DataDir 在工作目录建文件
	tc.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   os.TempDir(),
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	// 端口交给系统分配：固定端口归边下边播那个 client
	tc.ListenPort = 0
	tc.NoDefaultPortForwarding = !portForwarding
	tc.MaxUnverifiedBytes = downloadMaxUnverifiedBytes
	tc.EstablishedConnsPerTorrent = downloadEstablishedConns
	tc.HalfOpenConnsPerTorrent = downloadHalfOpenConns
	tc.TotalHalfOpenConns = downloadTotalHalfOpenConns
	tc.TorrentPeersLowWater = downloadPeersLowWater
	tc.TorrentPeersHighWater = downloadPeersHighWater
	tc.DialRateLimiter = rate.NewLimiter(downloadDialRateLimit, downloadDialRateBurst)
	tc.NominalDialTimeout = 8 * time.Second
	tc.MinDialTimeout = 3 * time.Second
	tc.HandshakesTimeout = downloadHandshakesTimeout
	tc.StealRequestGrace = 0
	tc.PieceHashersPerTorrent = downloadPieceHashers
	tc.DisableWebseeds = true
	tc.DisableWebtorrent = true
	hOpts := hardeningOptions{
		Version:                version,
		Seeding:                false,
		PreserveDownloadLimits: true,
		PeerFilter:             peerFilter,
	}
	if blocklist != nil {
		hOpts.IPBlocklist = blocklist
	}
	applyTorrentHardening(tc, hOpts)
	// 只保留分片校验失败与分片存储告警（不放行 tracker/peer 地址，遵循 client.go 防凭证落盘约定）
	tc.Slogger = slog.New(newDownloadLogHandler(log.Printf))
	return tc
}

func newDownloadTorrentClient(portForwarding bool) (*torrent.Client, error) {
	return newDownloadTorrentClientWithOptions(portForwarding, "", nil, nil)
}

func newDownloadTorrentClientWithOptions(portForwarding bool, version string, blocklist *TTLIPBlocklist, peerFilter *PeerFilter) (*torrent.Client, error) {
	client, err := torrent.NewClient(newDownloadClientConfigWithOptions(portForwarding, version, blocklist, peerFilter))
	if err != nil {
		return nil, errs.Wrap(errs.CategoryTorrent, "torrentstream.download-client",
			"下载引擎启动失败", "稍后重试；反复失败请查看日志", err)
	}
	return client, nil
}

// NewDownloader 建下载器。不起 client、不碰网络：Resume 或 Add 时才按需起。
func NewDownloader(opts DownloaderOptions) *Downloader {
	ctx, cancel := context.WithCancel(context.Background())
	var rulesDir, trackerDir string
	if base := strings.TrimSpace(opts.CacheDir); base != "" {
		clean := filepath.Clean(base)
		rulesDir = filepath.Join(clean, "torrent-rules")
		trackerDir = filepath.Join(clean, "torrent-trackers")
	}
	blocklist := NewTTLIPBlocklist(ctx, defaultBlocklistTTL, defaultBlocklistMaxEntries)
	peerFilter := NewPeerFilter(ctx, blocklist, rulesDir)
	if strings.TrimSpace(opts.PeerFilterRuleURL) != "" {
		if err := peerFilter.SetRuleURL(opts.PeerFilterRuleURL); err != nil {
			log.Printf("download/peerfilter: 忽略无效的规则 URL：%v", err)
		}
	}
	var trackerSync *trackerSyncer
	if opts.AutoUpdateTrackers != nil {
		trackerSync = newTrackerSyncer(ctx, trackerDir)
		if opts.AutoUpdateTrackers() {
			trackerSync.EnsureFresh()
		}
	}
	return &Downloader{
		opts:        opts,
		ctx:         ctx,
		cancel:      cancel,
		tasks:       map[string]*downloadTask{},
		adding:      map[string]bool{},
		blocklist:   blocklist,
		peerFilter:  peerFilter,
		trackerSync: trackerSync,
	}
}

// Resume 接着下上次没下完的任务（启动时调一次）。单条失败只记在那条任务上。
// 已经在运行或已关闭的任务会被幂等跳过，避免重复打开 bbolt 导致锁冲突。
func (d *Downloader) Resume() {
	for _, rec := range d.opts.Store.Downloads() {
		if !rec.Active() {
			continue
		}
		d.mu.Lock()
		_, already := d.tasks[rec.ID]
		closed := d.closed
		d.mu.Unlock()
		if closed || already {
			continue
		}
		if err := d.start(rec, nil); err != nil {
			d.markFailed(rec.ID, err)
		}
	}
}

// Add 新加一条下载。同一个种子已经在下就直接返回那条；已经下完、文件也还在，同样直接返回。
func (d *Downloader) Add(ctx context.Context, req DownloadRequest) (DownloadView, error) {
	magnet := strings.TrimSpace(req.Magnet)
	torrentURL := strings.TrimSpace(req.TorrentURL)
	if (magnet == "") == (torrentURL == "") {
		return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.download",
			"需要提供一条磁力链接或种子文件地址", "换一条资源后重试")
	}
	root := d.opts.Root()
	if root == "" || !filepath.IsAbs(root) {
		return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.download",
			"下载目录无效", "到设置页的「磁力」里设置一个下载目录")
	}

	var meta *metainfo.MetaInfo
	var id string
	if magnet != "" {
		if !strings.HasPrefix(strings.ToLower(magnet), "magnet:") {
			return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.download",
				"这不是一条磁力链接", "复制完整的 magnet: 链接后重试")
		}
		spec, err := magnetSpec(magnet)
		if err != nil || spec.InfoHash == (metainfo.Hash{}) {
			return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.download",
				"磁力链接无法解析", "复制完整的 magnet: 链接后重试")
		}
		id = spec.InfoHash.HexString()
	} else {
		fetched, err := fetchTorrentMetaInfo(ctx, torrentURL)
		if err != nil {
			return DownloadView{}, err
		}
		info, err := fetched.UnmarshalInfo()
		if err != nil {
			return DownloadView{}, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
				"种子文件内容无效", "换一条资源后重试", err)
		}
		if isPrivate(&info) {
			return DownloadView{}, errPrivateDownload()
		}
		meta = fetched
		id = fetched.HashInfoBytes().HexString()
	}
	id = strings.ToLower(id)
	return d.addResolved(ctx, req, id, meta)
}

// AddWithMeta starts a download using already-fetched, validated public .torrent bytes
// so callers that already inspected the infohash avoid a second network fetch.
func (d *Downloader) AddWithMeta(ctx context.Context, req DownloadRequest, infoHash string, rawTorrent []byte) (DownloadView, error) {
	if len(rawTorrent) == 0 || len(rawTorrent) > maximumTorrentBytes {
		return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.metainfo",
			"种子文件内容无效", "换一条资源后重试")
	}
	fetched, priv, err := ParseTorrentBytes(rawTorrent)
	if err != nil {
		return DownloadView{}, err
	}
	if priv {
		return DownloadView{}, errPrivateDownload()
	}
	id := strings.ToLower(fetched.HashInfoBytes().HexString())
	if want := strings.ToLower(strings.TrimSpace(infoHash)); want != "" && id != want {
		return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.metainfo",
			"种子哈希与请求不匹配", "请检查链接后重试")
	}
	return d.addResolved(ctx, req, id, fetched)
}

func (d *Downloader) addResolved(ctx context.Context, req DownloadRequest, id string, meta *metainfo.MetaInfo) (DownloadView, error) {
	_ = ctx
	magnet := strings.TrimSpace(req.Magnet)
	torrentURL := strings.TrimSpace(req.TorrentURL)
	root := d.opts.Root()
	if root == "" || !filepath.IsAbs(root) {
		return DownloadView{}, errs.New(errs.CategoryInput, "torrentstream.download",
			"下载目录无效", "到设置页的「磁力」里设置一个下载目录")
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return DownloadView{}, errEngineClosed()
	}
	_, running := d.tasks[id]
	busy := running || d.adding[id]
	if !busy {
		d.adding[id] = true
		defer func() {
			d.mu.Lock()
			delete(d.adding, id)
			d.mu.Unlock()
		}()
	}
	d.mu.Unlock()
	existing, known := d.opts.Store.Download(id)
	if busy {
		if known {
			return d.view(existing), nil
		}
		return DownloadView{Download: store.Download{ID: id, Title: strings.TrimSpace(req.Title), Root: root, State: store.DownloadMetadata}}, nil
	}
	if known && existing.State == store.DownloadDone && pathsExist(existing.Paths) {
		return d.view(existing), nil
	}

	rec := store.Download{
		ID: id, Magnet: magnet, TorrentURL: torrentURL, Title: strings.TrimSpace(req.Title),
		Root: root, State: store.DownloadMetadata, AddedAt: time.Now().UnixMilli(),
	}
	if err := d.opts.Store.PutDownload(rec); err != nil {
		return DownloadView{}, err
	}
	if err := d.start(rec, meta); err != nil {
		d.markFailed(id, err)
		return DownloadView{}, err
	}
	return d.view(rec), nil
}

// List 返回全部任务（从新到旧），在下的带实时进度。
func (d *Downloader) List() []DownloadView {
	recs := d.opts.Store.Downloads()
	out := make([]DownloadView, 0, len(recs))
	for _, rec := range recs {
		out = append(out, d.view(rec))
	}
	return out
}

// RemoveStoredDownload removes a download record from st and cleans up any
// incomplete staging data when no active Downloader task is running.
func RemoveStoredDownload(st DownloadStore, id string) (bool, error) {
	if st == nil {
		return false, nil
	}
	id = strings.ToLower(strings.TrimSpace(id))
	rec, ok := st.Download(id)
	if !ok {
		return false, nil
	}
	if rec.State != store.DownloadDone && rec.Root != "" {
		_ = os.RemoveAll(stagingDir(rec.Root, id))
		dropIncompleteParentDir(rec.Root)
	}
	return st.DeleteDownload(id)
}

// Remove 删掉一条任务：没下完的停下并删掉暂存数据；下完的只删记录，文件留在媒体库里。
func (d *Downloader) Remove(id string) (bool, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	rec, ok := d.opts.Store.Download(id)
	if !ok {
		return false, nil
	}
	if task := d.detach(id); task != nil {
		if err := os.RemoveAll(task.staging); err != nil {
			log.Printf("download: 删除暂存目录失败：%v", err)
		}
	} else if rec.State != store.DownloadDone && rec.Root != "" {
		// 失败的任务也可能在盘上留着暂存数据
		_ = os.RemoveAll(stagingDir(rec.Root, id))
	}
	d.dropIncompleteParent(rec.Root)
	return d.opts.Store.DeleteDownload(id)
}

// Close 停下所有任务并关掉 client。没下完的任务记录留着，下次启动 Resume 接着下。
func (d *Downloader) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	tasks := make([]*downloadTask, 0, len(d.tasks))
	for id, task := range d.tasks {
		tasks = append(tasks, task)
		delete(d.tasks, id)
	}
	d.mu.Unlock()
	d.cancel()
	for _, task := range tasks {
		d.release(task)
	}
	d.wg.Wait()
	d.mu.Lock()
	client := d.client
	d.client = nil
	d.mu.Unlock()
	if client != nil {
		client.Close()
	}
	if d.peerFilter != nil {
		d.peerFilter.Close()
	}
	if d.trackerSync != nil {
		d.trackerSync.Wait()
	}
	if d.blocklist != nil {
		<-d.blocklist.gcDone
	}
	return nil
}

func stagingDir(root, id string) string {
	return filepath.Join(root, library.IncompleteDirName, id)
}

// start 把一条任务加进 client 并在后台跑完它。meta 非 nil 时先存进暂存目录。
func (d *Downloader) start(rec store.Download, meta *metainfo.MetaInfo) error {
	staging := stagingDir(rec.Root, rec.ID)
	if err := os.MkdirAll(staging, cacheDirPerm); err != nil {
		return errs.Wrap(errs.CategoryStorage, "torrentstream.download",
			"无法创建下载目录", "确认下载目录存在且可写，或在设置里换一个", err)
	}
	if meta != nil {
		if err := writeMetaFile(staging, meta); err != nil {
			return err
		}
	}
	spec, info, err := downloadSpec(rec, staging)
	if err != nil {
		return err
	}
	client, err := d.ensureClient()
	if err != nil {
		return err
	}
	completion, err := storage.NewBoltPieceCompletion(staging)
	if err != nil {
		return errs.Wrap(errs.CategoryStorage, "torrentstream.download",
			"无法在下载目录里记录进度", "确认下载目录可写；同一个目录不要被两个 nagare 同时使用", err)
	}
	st := newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   staging,
		PieceCompletion: completion,
		UsePartFiles:    generics.Some(false),
	})
	spec.Storage = st
	tor, _, err := client.AddTorrentSpec(spec)
	if err != nil {
		_ = st.Close()
		return errs.Wrap(errs.CategoryTorrent, "torrentstream.download",
			"无法加入下载", "换一条资源后重试", err)
	}
	applyTrackers(tor, info, d.trackers())

	ctx, cancel := context.WithCancel(d.ctx)
	task := &downloadTask{id: rec.ID, staging: staging, tor: tor, storage: st, cancel: cancel}
	tor.SetOnWriteChunkError(func(err error) { d.noteWriteError(task, err) })

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		cancel()
		tor.Drop()
		_ = st.Close()
		return errEngineClosed()
	}
	d.tasks[rec.ID] = task
	d.mu.Unlock()

	d.wg.Add(1)
	go d.run(ctx, task)
	return nil
}

// downloadSpec 拼出加种子用的 spec：暂存目录里有种子信息就用它（不用再等元数据），否则用磁力。
// 链接或种子文件里指定的直连地址（ws= / xs= / as= / x.pe / url-list / nodes）一律丢掉，
// 与播放路径共用 withoutDirectEndpoints。
func downloadSpec(rec store.Download, staging string) (*torrent.TorrentSpec, *metainfo.Info, error) {
	var spec *torrent.TorrentSpec
	var info *metainfo.Info
	if mi, err := metainfo.LoadFromFile(filepath.Join(staging, metaFileName)); err == nil {
		parsed, err := mi.UnmarshalInfo()
		if err != nil {
			return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
				"种子文件内容无效", "删掉这条下载后换一条资源", err)
		}
		if isPrivate(&parsed) {
			return nil, nil, errPrivateDownload()
		}
		spec, err = metaInfoSpec(mi)
		if err != nil {
			return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.metainfo",
				"种子文件内容无效", "删掉这条下载后换一条资源", err)
		}
		info = &parsed
	} else if rec.Magnet != "" {
		spec, err = magnetSpec(rec.Magnet)
		if err != nil {
			return nil, nil, errs.Wrap(errs.CategoryInput, "torrentstream.download",
				"磁力链接无法解析", "删掉这条下载后换一条资源", err)
		}
	} else {
		return nil, nil, errs.New(errs.CategoryInput, "torrentstream.download",
			"找不到这条下载的种子信息", "删掉这条下载后重新加一次")
	}
	return spec, info, nil
}

// run 等种子信息、下完、挪出暂存目录。ctx 取消（删任务、退出）就直接返回，收尾由取消方负责。
func (d *Downloader) run(ctx context.Context, task *downloadTask) {
	defer d.wg.Done()
	tor := task.tor
	select {
	case <-tor.GotInfo():
	case <-ctx.Done():
		return
	}
	if isPrivate(tor.Info()) {
		d.fail(task, errPrivateDownload())
		return
	}
	if _, err := os.Stat(filepath.Join(task.staging, metaFileName)); errors.Is(err, fs.ErrNotExist) {
		mi := tor.Metainfo()
		if err := writeMetaFile(task.staging, &mi); err != nil {
			log.Printf("download: 保存种子信息失败（不影响这次下载，只是重启后要重新找元数据）：%v", err)
		}
	}
	name, size := tor.Name(), tor.Length()
	if _, err := d.opts.Store.UpdateDownload(task.id, func(r *store.Download) {
		r.State = store.DownloadDownloading
		r.Name = name
		r.Size = size
	}); err != nil {
		log.Printf("download: 记录下载状态失败：%v", err)
	}
	tor.DownloadAll()
	d.sample(task)

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-tor.Complete().On():
			d.finish(task)
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := d.writeFailure(task); err != nil {
				d.fail(task, err)
				return
			}
			d.sample(task)
		}
	}
}

// finish 把下完的种子挪进下载目录、记成已完成、通知重扫。
func (d *Downloader) finish(task *downloadTask) {
	if d.detach(task.id) == nil {
		return // 同时被删掉了
	}
	rec, ok := d.opts.Store.Download(task.id)
	if !ok {
		_ = os.RemoveAll(task.staging)
		return
	}
	d.moveMu.Lock()
	paths, err := moveCompleted(task.staging, rec.Root)
	d.moveMu.Unlock()
	if err != nil {
		d.markFailed(task.id, errs.Wrap(errs.CategoryStorage, "torrentstream.download",
			"下载完成，但没能把文件挪进下载目录", "文件还在下载目录下的 .nagare-incomplete 里，可以手动挪出来", err))
		return
	}
	_ = os.RemoveAll(task.staging)
	d.dropIncompleteParent(rec.Root)
	if _, err := d.opts.Store.UpdateDownload(task.id, func(r *store.Download) {
		r.State = store.DownloadDone
		r.Error = ""
		r.Paths = paths
		r.CompletedAt = time.Now().UnixMilli()
	}); err != nil {
		log.Printf("download: 记录下载完成失败：%v", err)
	}
	log.Printf("download: 一条下载已完成（%d 项挪进下载目录）", len(paths))
	if d.opts.OnComplete != nil {
		d.opts.OnComplete(rec.Root)
	}
}

// fail 停下这条任务并记下原因；暂存数据删掉（私有种子、写盘失败都不会自己好）。
func (d *Downloader) fail(task *downloadTask, cause error) {
	if d.detach(task.id) == nil {
		return
	}
	_ = os.RemoveAll(task.staging)
	d.markFailed(task.id, cause)
}

func (d *Downloader) markFailed(id string, cause error) {
	if _, err := d.opts.Store.UpdateDownload(id, func(r *store.Download) {
		r.State = store.DownloadFailed
		r.Error = userFacing(cause)
	}); err != nil {
		log.Printf("download: 记录下载失败原因失败：%v", err)
	}
}

// detach 把任务从运行表里摘下来并停掉它（谁摘到谁负责收尾）；没有就返回 nil。
// 摘掉的是最后一条时顺手关掉 client：没有在下的任务就不出网。
func (d *Downloader) detach(id string) *downloadTask {
	d.mu.Lock()
	task := d.tasks[id]
	delete(d.tasks, id)
	var idle *torrent.Client
	if task != nil && len(d.tasks) == 0 && !d.closed {
		idle, d.client = d.client, nil
	}
	d.mu.Unlock()
	if task == nil {
		return nil
	}
	d.release(task)
	if idle != nil {
		idle.Close()
	}
	return task
}

// release 停种子、关存储（bbolt 文件与文件句柄要关掉，才能挪文件、删目录）。
func (d *Downloader) release(task *downloadTask) {
	task.cancel()
	task.tor.Drop()
	if err := task.storage.Close(); err != nil {
		log.Printf("download: 关闭存储失败：%v", err)
	}
}

func (d *Downloader) ensureClient() (*torrent.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errEngineClosed()
	}
	if d.client != nil {
		return d.client, nil
	}
	forwarding := d.opts.PortForwarding != nil && d.opts.PortForwarding()
	var client *torrent.Client
	var err error
	if reflect.ValueOf(newDownloadClient).Pointer() == reflect.ValueOf(newDownloadTorrentClient).Pointer() {
		client, err = newDownloadTorrentClientWithOptions(forwarding, d.opts.Version, d.blocklist, d.peerFilter)
	} else {
		client, err = newDownloadClient(forwarding)
	}
	if err != nil {
		return nil, err
	}
	d.client = client
	return client, nil
}

func (d *Downloader) trackers() []string {
	var base []string
	if d.opts.Trackers != nil {
		base = d.opts.Trackers()
	}
	if d.opts.AutoUpdateTrackers != nil && d.opts.AutoUpdateTrackers() && d.trackerSync != nil {
		d.trackerSync.EnsureFresh()
		synced := d.trackerSync.Trackers()
		merged := make([]string, 0, len(base)+len(synced))
		merged = append(merged, base...)
		merged = append(merged, synced...)
		kept, _ := NormalizeTrackers(merged)
		return kept
	}
	return base
}

// listenPort 是下载 client 的 BT 监听端口（测试接做种方用）；没起 client 时为 0。
func (d *Downloader) listenPort() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == nil {
		return 0
	}
	return d.client.LocalPort()
}

func (d *Downloader) noteWriteError(task *downloadTask, err error) {
	d.mu.Lock()
	first := task.writeErr == nil
	if first {
		task.writeErr = err
	}
	d.mu.Unlock()
	if first {
		log.Printf("download: 分片写盘失败，停止这条下载：%v", err)
	}
}

func (d *Downloader) writeFailure(task *downloadTask) error {
	d.mu.Lock()
	err := task.writeErr
	d.mu.Unlock()
	if err == nil {
		return nil
	}
	return errs.Wrap(errs.CategoryStorage, "torrentstream.download",
		"磁盘写入失败，已停止下载", "确认磁盘还有空间、下载目录可写，然后删掉这条重新下", err)
}

// sample 每秒采一次网络接收字节与进度，算下载速度（与边下边播 status.go 同口径）。
// 不用 BytesCompleted 差值算速：分片校验失败时 BytesCompleted 会回退，导致正在下载却显示 0 B/s。
func (d *Downloader) sample(task *downloadTask) {
	stats := task.tor.Stats()
	read := stats.BytesReadData.Int64()
	var done, total int64
	complete := false
	if info := task.tor.Info(); info != nil {
		done = task.tor.BytesCompleted()
		total = info.TotalLength()
		complete = task.tor.Complete().Bool()
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	task.recordSample(now, read, done, total, complete)
}

func (d *Downloader) view(rec store.Download) DownloadView {
	v := DownloadView{Download: rec}
	if rec.State == store.DownloadDone {
		v.BytesDone = rec.Size
	}
	d.mu.Lock()
	task := d.tasks[rec.ID]
	d.mu.Unlock()
	if task == nil {
		return v
	}
	// tor.Stats / BytesCompleted 会拿 anacrolix 的 client 锁，不能在持有 d.mu 时调用
	stats := task.tor.Stats()
	v.Peers = stats.ActivePeers
	v.Seeders = stats.ConnectedSeeders
	var done, total int64
	info := task.tor.Info()
	complete := false
	if info != nil {
		done = task.tor.BytesCompleted()
		total = info.TotalLength()
		complete = task.tor.Complete().Bool()
		if v.Size == 0 {
			v.Size = total
		}
	}
	d.mu.Lock()
	v.DownRate = task.rate
	if info != nil {
		v.BytesDone = task.recordDone(done, total, complete)
	}
	d.mu.Unlock()
	return v
}

// clampDone 把单次采样的已完成字节收进合法范围：未通过全量校验前最多到 total-1，
// 避免最后一片还在校验或校验失败重下时界面提前显示 100%。
func clampDone(done, total int64, complete bool) int64 {
	if done < 0 {
		done = 0
	}
	if total <= 0 {
		return done
	}
	if complete {
		return min(done, total)
	}
	return min(done, total-1)
}

// recordDone 在 d.mu 保护下更新单调高水位并返回对外展示的已完成字节数。
func (t *downloadTask) recordDone(done, total int64, complete bool) int64 {
	clamped := clampDone(done, total, complete)
	if clamped > t.maxDone {
		t.maxDone = clamped
	}
	return t.maxDone
}

// recordSample 在 d.mu 保护下记录一次速度与进度采样（与 status.go 一致，间隔不足 minSampleSeconds 不覆盖基准）。
func (t *downloadTask) recordSample(now time.Time, readBytes, done, total int64, complete bool) {
	if total > 0 || done > 0 {
		t.recordDone(done, total, complete)
	}
	if t.sampleAt.IsZero() {
		t.sampleAt, t.sampleRead = now, readBytes
		return
	}
	if elapsed := now.Sub(t.sampleAt).Seconds(); elapsed >= minSampleSeconds {
		t.rate = int64(float64(max(readBytes-t.sampleRead, 0)) / elapsed)
		t.sampleAt, t.sampleRead = now, readBytes
	}
}

// downloadLogHandler 过滤 anacrolix/torrent 日志：仅放行分片校验失败与分片存储告警，
// 并跳过 peer 等地址属性，避免 tracker/peer 敏感信息落盘，同时保留排查线索。
type downloadLogHandler struct {
	printf      func(format string, args ...any)
	attrs       []slog.Attr
	groupPrefix string
}

func newDownloadLogHandler(printf func(format string, args ...any)) *downloadLogHandler {
	return &downloadLogHandler{printf: printf}
}

func (h *downloadLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func shouldLogDownloadRecord(level slog.Level, msg string) bool {
	if level < slog.LevelInfo {
		return false
	}
	if strings.Contains(msg, "failed hash") {
		return true
	}
	return level >= slog.LevelWarn && strings.Contains(msg, "piece")
}

func isSensitiveLogKey(key string) bool {
	return key == "peer" || key == "failedPeers"
}

func (h *downloadLogHandler) Handle(_ context.Context, r slog.Record) error {
	if h.printf == nil || !shouldLogDownloadRecord(r.Level, r.Message) {
		return nil
	}
	var b strings.Builder
	b.WriteString(r.Message)
	var appendAttr func(prefix string, a slog.Attr)
	appendAttr = func(prefix string, a slog.Attr) {
		if isSensitiveLogKey(a.Key) {
			return
		}
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		if a.Value.Kind() == slog.KindGroup {
			groupAttrs := a.Value.Group()
			if len(groupAttrs) == 0 {
				return
			}
			nextPrefix := prefix
			if a.Key != "" {
				if nextPrefix != "" {
					nextPrefix += "." + a.Key
				} else {
					nextPrefix = a.Key
				}
			}
			for _, child := range groupAttrs {
				appendAttr(nextPrefix, child)
			}
			return
		}
		key := a.Key
		if prefix != "" && key != "" {
			key = prefix + "." + key
		}
		b.WriteByte(' ')
		if key != "" {
			b.WriteString(key)
			b.WriteByte('=')
		}
		b.WriteString(a.Value.String())
	}
	for _, a := range h.attrs {
		appendAttr("", a)
	}
	r.Attrs(func(a slog.Attr) bool {
		appendAttr(h.groupPrefix, a)
		return true
	})
	h.printf("download/torrent [%s]: %s", r.Level, b.String())
	return nil
}

func (h *downloadLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	next = append(next, h.attrs...)
	for _, a := range attrs {
		next = appendPrefixedAttr(next, h.groupPrefix, a)
	}
	return &downloadLogHandler{printf: h.printf, attrs: next, groupPrefix: h.groupPrefix}
}

func appendPrefixedAttr(dst []slog.Attr, prefix string, a slog.Attr) []slog.Attr {
	if isSensitiveLogKey(a.Key) {
		return dst
	}
	if a.Value.Kind() == slog.KindGroup {
		groupAttrs := a.Value.Group()
		if len(groupAttrs) == 0 {
			return dst
		}
		nextPrefix := prefix
		if a.Key != "" {
			if nextPrefix != "" {
				nextPrefix += "." + a.Key
			} else {
				nextPrefix = a.Key
			}
		}
		for _, child := range groupAttrs {
			dst = appendPrefixedAttr(dst, nextPrefix, child)
		}
		return dst
	}
	if prefix != "" && a.Key != "" {
		a.Key = prefix + "." + a.Key
	}
	return append(dst, a)
}

func (h *downloadLogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	prefix := name
	if h.groupPrefix != "" {
		prefix = h.groupPrefix + "." + name
	}
	return &downloadLogHandler{printf: h.printf, attrs: h.attrs, groupPrefix: prefix}
}

// dropIncompleteParent 在 .nagare-incomplete 空了以后把它删掉，下载目录里不留空的隐藏目录。
func (d *Downloader) dropIncompleteParent(root string) {
	dropIncompleteParentDir(root)
}

func dropIncompleteParentDir(root string) {
	if root == "" {
		return
	}
	_ = os.Remove(filepath.Join(root, library.IncompleteDirName)) // 非空时删不掉，正好
}

func writeMetaFile(staging string, mi *metainfo.MetaInfo) error {
	f, err := os.OpenFile(filepath.Join(staging, metaFileName), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return errs.Wrap(errs.CategoryStorage, "torrentstream.download",
			"无法在下载目录里保存种子信息", "确认下载目录可写", err)
	}
	if err := mi.Write(f); err != nil {
		_ = f.Close()
		return errs.Wrap(errs.CategoryStorage, "torrentstream.download",
			"无法在下载目录里保存种子信息", "确认下载目录可写", err)
	}
	return f.Close()
}

// moveCompleted 把暂存目录里下载好的内容挪进 root：
//   - 跳过暂存元数据、bbolt 进度库以及系统附带噪声文件（macOS AppleDouble ._* / .DS_Store / Thumbs.db / desktop.ini）；
//   - 标准合集种子（顶层恰有一个目录）：直接把该目录挪进 root，不额外套娃；
//   - 单文件种子（顶层恰有一个文件）：以完整文件名（保留扩展名）在 root 下新建子目录再把文件挪进去，
//     与媒体库 scan.go 的单集包目录格式保持一致，便于同番单集自动聚类；
//   - 其他多条目散落顶层：优先以首个视频文件去掉扩展名的名称新建普通子目录，把全部条目挪进去，
//     避免目录带视频扩展名被 scan.go 误判为单集包目录而跳过同目录下的外挂字幕或其他文件。
//
// 重名不覆盖：带视频扩展名的单集包目录在扩展名前加「 (2)」，其余在末尾加「 (2)」。任意条目挪动失败时会把已挪动条目回滚回暂存目录。
func moveCompleted(staging, root string) ([]string, error) {
	return moveCompletedWithRename(staging, root, os.Rename)
}

// isStagingNoise 识别暂存目录中不应随下载内容挪进下载目录的内部文件与系统噪声文件。
// 在 macOS ExFAT 外接盘上，系统会为每个文件自动生成 ._* AppleDouble 隐藏文件；
// 不过滤会导致单文件用 ._* 建出隐藏目录、或把合集种子误判为多条目散落目录。
func isStagingNoise(name string) bool {
	if name == metaFileName || name == boltFileName || strings.HasPrefix(name, boltFileName) {
		return true
	}
	if strings.HasPrefix(name, "._") || strings.EqualFold(name, ".DS_Store") {
		return true
	}
	return strings.EqualFold(name, "Thumbs.db") || strings.EqualFold(name, "desktop.ini")
}

func moveCompletedWithRename(staging, root string, rename func(oldpath, newpath string) error) ([]string, error) {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return nil, err
	}
	payload := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if isStagingNoise(entry.Name()) {
			continue
		}
		payload = append(payload, entry)
	}
	if len(payload) == 0 {
		return nil, fmt.Errorf("暂存目录里没有下载好的文件")
	}

	// 标准合集种子：顶层本身已经是一个目录，直接挪进 root。
	if len(payload) == 1 && payload[0].IsDir() {
		target, err := moveDirFree(filepath.Join(staging, payload[0].Name()), root, payload[0].Name(), rename)
		if err != nil {
			return nil, err
		}
		return []string{target}, nil
	}

	// 单文件种子（或散落的多条目）：以完整视频文件名（保留扩展名）创建独立子目录再挪入。
	folderName := folderNameForEntries(payload)
	dirTarget, err := mkdirFree(root, folderName)
	if err != nil {
		return nil, err
	}
	type movedItem struct {
		src string
		dst string
	}
	moved := make([]movedItem, 0, len(payload))
	paths := make([]string, 0, len(payload))
	for _, entry := range payload {
		name := entry.Name()
		src := filepath.Join(staging, name)
		dst := filepath.Join(dirTarget, name)
		if err := rename(src, dst); err != nil {
			// 回滚已经挪出的条目，保证失败时文件完整留在暂存目录里
			for i := len(moved) - 1; i >= 0; i-- {
				_ = rename(moved[i].dst, moved[i].src)
			}
			_ = os.Remove(dirTarget)
			return nil, err
		}
		moved = append(moved, movedItem{src: src, dst: dst})
		paths = append(paths, dst)
	}
	return paths, nil
}

// folderNameForEntries 为单文件或散落多条目选择子目录名：
//   - 单文件种子（len == 1）：保留完整文件名（含扩展名），与 scan.go 单集包目录格式一致；
//   - 散落多条目（len > 1）：优先取首个视频文件去掉扩展名建普通目录，避免被 scan.go 误判为单集包目录而跳过外挂字幕或其他文件；
//     若无视频且首个条目本身是目录则不裁扩展名。
func folderNameForEntries(entries []os.DirEntry) string {
	if len(entries) == 1 {
		return folderNameForSingleFile(entries[0].Name())
	}
	for _, e := range entries {
		if !e.IsDir() && library.IsVideoFile(e.Name()) {
			return folderNameWithoutExt(e.Name())
		}
	}
	first := entries[0]
	if first.IsDir() {
		return folderNameForSingleFile(first.Name())
	}
	return folderNameWithoutExt(first.Name())
}

// folderNameForSingleFile 从单文件名派生单集包目录名：保留扩展名，仅裁掉末尾空格和点号
// （避免 Windows 上生成非法目录名）；为空时退回原文件名。
func folderNameForSingleFile(name string) string {
	trimmed := strings.TrimRight(name, " .")
	if trimmed == "" {
		return name
	}
	return trimmed
}

// folderNameWithoutExt 从文件名去掉最后一个扩展名并裁掉末尾空格和点号；为空时退回原文件名。
func folderNameWithoutExt(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	stem = strings.TrimRight(stem, " .")
	if stem == "" {
		return name
	}
	return stem
}

// moveDirFree 把 srcDir 挪到 root 下一个不冲突的目录名（重名在末尾加「 (2)」「 (3)」……，不拆目录名里的点号）。
// 若 Lstat 到 Rename 之间目标刚好被并发占用，顺延编号重试。
func moveDirFree(srcDir, root, name string, rename func(oldpath, newpath string) error) (string, error) {
	for i := 1; i < 1000; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s (%d)", name, i)
		}
		target := filepath.Join(root, candidate)
		if _, err := os.Lstat(target); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		err := rename(srcDir, target)
		if err == nil {
			return target, nil
		}
		if isDirRenameCollision(err) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("下载目录里同名的东西太多：%s", name)
}

func isDirRenameCollision(err error) bool {
	return errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.ENOTDIR)
}

// mkdirFree 在 root 下原子地创建一个不冲突的目录，避免并发完成同名任务时撞到同一个目录。
// 带视频扩展名的目录名在重名顺延编号时把「 (2)」插在扩展名前（如 movie (2).mkv），
// 保持媒体库单集包目录识别一致。
func mkdirFree(root, name string) (string, error) {
	for i := 1; i < 1000; i++ {
		candidate := numberedDirName(name, i)
		target := filepath.Join(root, candidate)
		err := os.Mkdir(target, downloadDirPerm)
		if err == nil {
			return target, nil
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("下载目录里同名的东西太多：%s", name)
}

func numberedDirName(name string, index int) string {
	if index <= 1 {
		return name
	}
	if library.IsVideoFile(name) {
		ext := filepath.Ext(name)
		if stem := strings.TrimRight(strings.TrimSuffix(name, ext), " ."); stem != "" {
			return fmt.Sprintf("%s (%d)%s", stem, index, ext)
		}
	}
	return fmt.Sprintf("%s (%d)", name, index)
}

func pathsExist(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

// userFacing 取给界面看的那句话：分类错误用它自己的中文提示，其余原样。
func userFacing(err error) string {
	var e *errs.E
	if errors.As(err, &e) {
		return e.UserFacing()
	}
	return err.Error()
}

// errPrivateDownload 是私有站（PT）种子：理由与边下边播同一条（errPrivateTorrent）。
func errPrivateDownload() error {
	return errs.New(errs.CategoryInput, "torrentstream.private",
		"这是私有站（PT）的种子，nagare 不下载",
		"私有站种子只该经该站自己的 tracker 交换、并按它的分享率规则做种，nagare 两样都做不到，继续下载可能导致账号被封；请改用该站推荐的客户端")
}
