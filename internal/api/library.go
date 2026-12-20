// LibraryService 维护「已扫描媒体库」的内存态：按目录跑完整解析管线，
// 供 HTTP 层查询视图与按 fileId 取条目。
//
// 管线按【每个库目录独立】执行（与网页端“每次导入一个根”的语义一致）；
// 跨目录的同番合并属于 seriesMatcher 先验复用，留给后续里程碑。
package api

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/artcache"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
)

// Stats 是一次扫描的汇总。
type Stats struct {
	Videos   int `json:"videos"`
	Clusters int `json:"clusters"`
}

// ViewProgress 是条目的观看进度投影。
type ViewProgress struct {
	PositionSec float64 `json:"positionSec"`
	DurationSec float64 `json:"durationSec"`
	Completed   bool    `json:"completed"`
}

// ViewItem 是给前端的条目投影。
type ViewItem struct {
	FileID     string  `json:"fileId"`
	FileName   string  `json:"fileName"`
	Episode    *int    `json:"episode"`
	Kind       string  `json:"kind"`
	Resolution *string `json:"resolution"`
	// Group 是文件名里的字幕组（[ANi]、[LoliHouse]…）；同一集有多个版本时界面靠它区分。
	Group     *string `json:"group,omitempty"`
	SizeBytes int64   `json:"sizeBytes"`
	// Stream 是可直接放进 <video src> 的本机地址（浏览器内播放用）。
	// 空串表示媒体端点未挂载。⚠️ 能不能播【完全】取决于浏览器认不认这个编码 ——
	// 后端不转码，只原样喂字节。正常播放路径仍然是 mpv。
	Stream   string        `json:"stream,omitempty"`
	Progress *ViewProgress `json:"progress"`
}

// ViewGroup 是目录分组投影。
type ViewGroup struct {
	GroupKey string     `json:"groupKey"`
	Label    string     `json:"label"`
	SortMode string     `json:"sortMode"`
	Items    []ViewItem `json:"items"`
}

// ViewCluster 是剧集簇投影。
type ViewCluster struct {
	ClusterKey   string  `json:"clusterKey"`
	Title        string  `json:"title"`
	Season       *int    `json:"season"`
	Confidence   float64 `json:"confidence"`
	EpisodeCount int     `json:"episodeCount"`
	// LatestMtimeMs 是簇内全部视频文件中最新的修改时间（毫秒时间戳），供前端按最近更新排序。
	LatestMtimeMs int64 `json:"latestMtimeMs,omitempty"`
	// Cover 是可以直接放进 <img src> 的本机地址，空串表示还没有图。
	// 「还没有图」是常态而非异常：封面来自播放前的 animego 匹配，
	// 一部从未播过的番就是没有。界面必须有无图版式，不能把空串当错误。
	Cover string `json:"cover,omitempty"`
	// Association 是用户手动认定的目录作品；nil 表示没认过，走自动匹配。
	// 认定为某部作品时 Cover 用那部作品的封面。
	Association *ViewAssociation `json:"association,omitempty"`
	// Matched 是没认过的分组里自动匹配到的作品（簇内匹配最多的那一部）；没播过、没匹配上时省略。
	// 界面据此显示「自动匹配：X」并让用户一键确认或更换。
	Matched *ViewMatch  `json:"matched,omitempty"`
	Groups  []ViewGroup `json:"groups"`

	// PosterTones 是按 Cover 那张封面的色相算好的 sRGB 色阶；没有封面或还没算出时为 null。
	PosterTones *artcache.PosterTones `json:"posterTones"`
	coverSource string                // Cover 那张图的原始地址：只在服务端取色用，不序列化
}

// ViewContinue 是「继续观看」的一张卡片。
//
// 数据全部来自本地：进度在 store.Progress，标题与封面在 store.Binding。
// 不发任何网络请求 —— 这也是为什么它只包含【播放过的】条目。
type ViewContinue struct {
	FileID       string  `json:"fileId"`
	Title        string  `json:"title"`
	EpisodeTitle string  `json:"episodeTitle,omitempty"`
	Episode      *int    `json:"episode"`
	EpisodeCount int     `json:"episodeCount"`
	Cover        string  `json:"cover,omitempty"`
	Banner       string  `json:"banner,omitempty"`
	PositionSec  float64 `json:"positionSec"`
	DurationSec  float64 `json:"durationSec"`
	UpdatedAt    int64   `json:"updatedAt"`

	PosterTones *artcache.PosterTones `json:"posterTones"`
	coverSource string                // 同 ViewCluster.coverSource
	anilistID   int                   // 仅供 getLibrary 从本地目录缓存补横幅，不对外序列化
}

// ViewDropGroup 是「本次扫描按同一个原因跳过了哪些东西」的投影。
//
// Reason 是稳定码（前端分组/测试断言用），Message 与 Recovery 是给用户看的。
// 两者都给，因为只给中文的话前端只能拿中文串当键。
type ViewDropGroup struct {
	Reason   string `json:"reason"`
	Count    int    `json:"count"`
	Message  string `json:"message"`
	Recovery string `json:"recovery"`
	// Samples 是完整路径（已拼上库目录），最多几条。给的是完整路径而不是
	// 相对路径：多个库目录的丢弃会在界面上合并显示，相对路径那时是有歧义的。
	Samples []string `json:"samples"`
}

// ViewDrops 是一次扫描丢掉的全部东西。
type ViewDrops struct {
	Total  int             `json:"total"`
	Groups []ViewDropGroup `json:"groups"`
}

// ViewFolder 是库目录投影；Error 非空表示该目录本次扫描失败（部分降级，CQ3）。
//
// Dropped 是「这次扫描跳过了什么」。nil 表示一个都没跳过——那是常态，
// 界面在这种时候【不出】任何提示：每次扫描都吓用户一跳是另一种病。
type ViewFolder struct {
	ID      string     `json:"id"`
	Path    string     `json:"path"`
	AddedAt int64      `json:"addedAt"`
	Error   string     `json:"error,omitempty"`
	Dropped *ViewDrops `json:"dropped,omitempty"`
}

// toViewDrops 把扫描层的丢弃汇总翻成视图，样本路径拼上库目录变成完整路径。
func toViewDrops(root string, s library.DropSummary) *ViewDrops {
	if s.Total == 0 {
		return nil
	}
	groups := make([]ViewDropGroup, 0, len(s.Groups))
	for _, g := range s.Groups {
		samples := make([]string, 0, len(g.Samples))
		for _, rel := range g.Samples {
			samples = append(samples, filepath.Join(root, filepath.FromSlash(rel)))
		}
		groups = append(groups, ViewDropGroup{
			Reason:   string(g.Reason),
			Count:    g.Count,
			Message:  g.UserMsg,
			Recovery: g.Recovery,
			Samples:  samples,
		})
	}
	return &ViewDrops{Total: s.Total, Groups: groups}
}

// LibraryView 是 GET /api/library 的完整数据。
type LibraryView struct {
	Folders  []ViewFolder  `json:"folders"`
	Clusters []ViewCluster `json:"clusters"`
	// ContinueWatching 按最近观看倒序，最多 continueLimit 条。
	ContinueWatching []ViewContinue `json:"continueWatching"`
	ScannedAt        *int64         `json:"scannedAt"`
	// Identify 是后台作品识别的进度：正在识别、等待刚写入文件静默期或上一轮被打断时才有，其余时候省略。
	// 界面据此显示识别状态并在识别或等待期间定时刷新（封面一张张出来）。
	Identify *IdentifyStatus `json:"identify,omitempty"`
}

const (
	// continueLimit 是「继续观看」最多显示几条。横向一行放得下的量级；
	// 再多用户也不会横向滚到底，只是徒增首屏数据。
	continueLimit = 12
	// continueMinSec 是进入「继续观看」的最低已看时长。
	// 点开三秒就退出的不算「在看」，那多半是点错了。
	continueMinSec = 30
	// continueDoneRatio 是未标记看完的条目「看到这个比例就算这一集结束了」。
	// 与 player 的完成判定分开：那边决定要不要回写账号，这里只决定要不要还挂在首页。
	continueDoneRatio = 0.95
	// continueRewatchMaxRatio 是已标记看完的条目重看上限（对齐 player.completionRatio=0.90）：
	// 正常看完停在 90%+ 不算「重看到一半」，应顺延推出下一集；重看停在 30s~90% 则重新上榜。
	continueRewatchMaxRatio = 0.90
)

type clusterEntry struct {
	cluster    library.Cluster
	confidence float64
}

// LibraryService 并发安全；Rescan 全量重建内存态。
type LibraryService struct {
	st *store.Store

	// rescanMu 让重扫串行：扫描结果与关联迁移分两步写进内存和 store，两次重扫交错时
	// 关联可能按一份结果迁、媒体库却装上另一份。
	rescanMu sync.Mutex

	mu       sync.RWMutex
	folders  []ViewFolder
	clusters []clusterEntry
	items    map[string]library.Item
	subs     map[string]library.SubtitleRef
	// fileCluster：fileId → 所在作品分组的 clusterKey（播放时按它查手动关联）
	fileCluster map[string]string
	scannedAt   int64 // 0 = 从未扫描
	// initialScan 在后台首次扫描进行中时非 nil，扫完关闭（见 library_initial.go）
	initialScan chan struct{}

	// artPrefix 形如 /art/<能力段>；空串表示封面端点未挂载，视图里一律不给封面地址。
	// 由启动流程注入（能力段归 httpserver 生成），不在这里自己造。
	artPrefix string
	// mediaPrefix 形如 /media/<能力段>；空串表示浏览器内播放不可用。
	mediaPrefix string
	// tones 给封面取海报色（poster_tones.go）；nil 时视图里一律是 null。
	tones PosterToneSource

	// onRescan 在每次重扫完成后调用（启动后台作品识别）；onIdentifyRetry 在用户显式重扫时
	// 打破非限速不可用退避；identifyStatus 给视图取识别进度。都由启动流程注入一次。
	onRescan        func()
	onIdentifyRetry func()
	identifyStatus  func() IdentifyStatus

	// now 是时钟（扫描时间、关联的设定时间）；测试换成固定时钟，黄金响应才可复现。
	now func() time.Time
}

// SetMediaPrefix 注入本地媒体流前缀（形如 /media/<能力段>）。启动时调用一次。
func (s *LibraryService) SetMediaPrefix(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mediaPrefix = prefix
}

// SetIdentify 接上后台作品识别：每次重扫完成后 kick 一下，视图里带上 status 给出的进度。
// 启动时调用一次，必须在第一次 Rescan 之前。
func (s *LibraryService) SetIdentify(kick func(), status func() IdentifyStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRescan, s.identifyStatus = kick, status
}

// SetIdentifyRetry 注入用户显式触发重扫时的不可用退避打破回调（通常是 Identifier.RetryIfUnavailable）。
func (s *LibraryService) SetIdentifyRetry(retry func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onIdentifyRetry = retry
}

// RetryIdentifyIfUnavailable 在用户显式触发重扫后尝试打破后台识别的不可用冷却。
func (s *LibraryService) RetryIdentifyIfUnavailable() {
	s.mu.RLock()
	retry := s.onIdentifyRetry
	s.mu.RUnlock()
	if retry != nil {
		retry()
	}
}

// SetArtPrefix 注入封面端点前缀（形如 /art/<能力段>）。启动时调用一次。
func (s *LibraryService) SetArtPrefix(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.artPrefix = prefix
}

// artURL 拼出某个文件的封面地址；没有前缀或该文件没有封面时返回空串。
//
// 给客户端的是 fileId 而不是真实图床地址：客户端只知道键，地址留在服务端 ——
// 这样客户端侧压根没有「让 nagare 去请求任意地址」的入口（SSRF）。
// 封面按 immutable 缓存，而改关联会作废匹配、重新匹配到别的作品：地址带上匹配时间。
func artURL(prefix, fileID string, b store.Binding) string {
	if prefix == "" || b.CoverURL == "" {
		return ""
	}
	return prefix + "/" + url.PathEscape(fileID) + "?v=" + strconv.FormatInt(b.MatchedAt, 10)
}

// NewLibraryService 构造服务（不自动扫描；调用方决定时机）。
func NewLibraryService(st *store.Store) *LibraryService {
	return &LibraryService{
		st:    st,
		items: map[string]library.Item{},
		subs:  map[string]library.SubtitleRef{},
		now:   time.Now,
	}
}

// Rescan 重扫全部库目录。单个目录失败只标注该目录，不影响其他目录（CQ3 降级）。
func (s *LibraryService) Rescan() Stats {
	s.rescanMu.Lock()
	defer s.rescanMu.Unlock()
	folders := s.st.Snapshot().Folders

	var (
		fviews   []ViewFolder
		clusters []clusterEntry
		items    = map[string]library.Item{}
		subs     = map[string]library.SubtitleRef{}
		stats    Stats
	)
	for _, f := range folders {
		fv := ViewFolder{ID: f.ID, Path: f.Path, AddedAt: f.AddedAt}
		res, err := library.ScanDir(f.Path)
		if err != nil {
			fv.Error = fmt.Sprintf("扫描失败：%v", err)
			fviews = append(fviews, fv)
			continue
		}
		fv.Dropped = toViewDrops(f.Path, res.Dropped)
		var srcs []library.SourceFile
		var subFiles []library.ScannedFile
		for _, sf := range res.Files {
			if sf.Kind == "video" {
				srcs = append(srcs, library.SourceFile{
					RelPath: sf.RelPath, AbsPath: sf.AbsPath, Size: sf.Size, MTimeMs: sf.MTimeMs,
				})
			} else {
				subFiles = append(subFiles, sf)
			}
		}
		its := library.BuildItems(srcs)
		for _, it := range its {
			items[it.FileID] = it
		}
		for id, ref := range library.PairSubtitles(its, subFiles) {
			subs[id] = ref
		}
		groups := library.GroupByFolder(its)
		for _, c := range library.Clusterize(groups, nil) {
			verdict := library.MatchCluster(c, nil)
			conf := verdict.Confidence
			clusters = append(clusters, clusterEntry{cluster: c, confidence: conf})
		}
		stats.Videos += len(its)
		fviews = append(fviews, fv)
	}

	fileCluster := map[string]string{}
	for _, ce := range clusters {
		for _, it := range ce.cluster.Items {
			if _, dup := fileCluster[it.FileID]; !dup {
				fileCluster[it.FileID] = ce.cluster.ClusterKey
			}
		}
	}

	s.mu.Lock()
	// 关联迁到新键与换上新的分组索引在同一把锁里：否则这中间开播的文件按旧键查，
	// 关联已经搬走了，就会落回自动匹配（锁序 s.mu → store.mu，store 从不回调这里）。
	snap := s.st.Snapshot()
	resolved := resolveClusters(clusters, snap.Bindings, snap.Associations)
	s.syncAssociations(resolved)
	s.folders = fviews
	s.clusters = clusters
	s.items = items
	s.subs = subs
	s.fileCluster = fileCluster
	s.scannedAt = s.now().UnixMilli()
	kick := s.onRescan
	s.mu.Unlock()
	stats.Clusters = len(resolved)
	if kick != nil {
		kick()
	}
	return stats
}

// AddFolder 校验并添加库目录，随后全量重扫。
func (s *LibraryService) AddFolder(path string) (store.Folder, Stats, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return store.Folder{}, Stats{}, errs.New(errs.CategoryInput, "library.addFolder",
			"请输入绝对路径", "例如 /Users/you/Movies/Anime")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return store.Folder{}, Stats{}, errs.Wrap(errs.CategoryFS, "library.addFolder",
			"路径不存在或不是目录："+path, "确认路径拼写后重试", err)
	}
	f, err := s.st.AddFolder(path)
	if err != nil {
		return store.Folder{}, Stats{}, errs.Wrap(errs.CategoryInput, "library.addFolder", err.Error(), "", err)
	}
	return f, s.Rescan(), nil
}

// RemoveFolder 移除库目录并重扫；返回是否存在。
func (s *LibraryService) RemoveFolder(id string) (bool, error) {
	ok, err := s.st.RemoveFolder(id)
	if err != nil {
		return false, err
	}
	if ok {
		s.Rescan()
	}
	return ok, nil
}

// Item 按软 id 取条目。
func (s *LibraryService) Item(fileID string) (library.Item, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.items[fileID]
	return it, ok
}

// SubtitlePath 返回条目配对的外挂字幕绝对路径，无配对返回空串。
func (s *LibraryService) SubtitlePath(fileID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if ref, ok := s.subs[fileID]; ok {
		return ref.AbsPath
	}
	return ""
}

// View 组装 GET /api/library 的完整视图（进度与匹配结果实时从 store 取）。
//
// 海报色在放开媒体库的锁之后才查：要读封面缓存目录（stat、读边车），不该让重扫等这些磁盘操作。
func (s *LibraryService) View() LibraryView {
	view, tones := s.viewLocked()
	if tones == nil {
		return view
	}
	for i := range view.Clusters {
		if c := &view.Clusters[i]; c.Cover != "" {
			c.PosterTones = tonesFor(tones, c.coverSource)
		}
	}
	for i := range view.ContinueWatching {
		if c := &view.ContinueWatching[i]; c.Cover != "" {
			c.PosterTones = tonesFor(tones, c.coverSource)
		}
	}
	return view
}

// viewLocked 是 View 持锁的那一半：组装视图，带出取色来源（海报色由 View 在锁外补上）。
func (s *LibraryService) viewLocked() (LibraryView, PosterToneSource) {
	// 一次性取快照：千集规模下逐条目加锁读会把 store 的互斥锁打成热点。
	snap := s.st.Snapshot()
	progress, bindings, assocs := snap.Progress, snap.Bindings, snap.Associations
	identify := s.identifySnapshot()

	s.mu.RLock()
	defer s.mu.RUnlock()

	prefix := s.artPrefix
	mediaPrefix := s.mediaPrefix
	tones := s.tones
	view := LibraryView{
		Folders:          []ViewFolder{},
		Clusters:         []ViewCluster{},
		ContinueWatching: []ViewContinue{},
	}
	view.Folders = append(view.Folders, s.folders...)
	if s.scannedAt > 0 {
		at := s.scannedAt
		view.ScannedAt = &at
	}

	resolved := resolveClusters(s.clusters, bindings, assocs)
	for _, ce := range resolved {
		c := ce.cluster
		vc := ViewCluster{
			ClusterKey: c.ClusterKey,
			Title:      clusterTitle(c),
			Confidence: ce.confidence,
			Groups:     []ViewGroup{},
		}
		if c.Representative != nil {
			vc.Season = c.Representative.ParsedSeason
		}
		mainCount := 0
		var latestMtimeMs int64
		for _, it := range c.Items {
			if it.ParsedKind == "main" {
				mainCount++
			}
			if it.MTimeMs > latestMtimeMs {
				latestMtimeMs = it.MTimeMs
			}
		}
		vc.LatestMtimeMs = latestMtimeMs
		if mainCount > 0 {
			vc.EpisodeCount = mainCount
		} else {
			vc.EpisodeCount = len(c.Items)
		}
		// 簇封面取簇内【任意一个】已匹配条目的封面：同一部番的每一集
		// 匹配回来的都是同一张图，取第一个有的即可，不必挑「代表集」。
		// 认定过作品时只看与它一致的匹配（后台匹配迟到时可能写回一条指向别处的）。
		a, hasAssoc := assocs[c.ClusterKey]
		coverSource := "" // vc.Cover 那张图的原始地址，取海报色用
		for _, it := range c.Items {
			b := bindings[it.FileID]
			if hasAssoc && b.AnilistID != a.AnilistID {
				continue
			}
			if u := artURL(prefix, it.FileID, b); u != "" {
				vc.Cover, coverSource = u, b.CoverURL
				break
			}
		}
		if hasAssoc {
			vc.Association = toViewAssociation(a)
			vc.Cover = associatedCover(prefix, c.ClusterKey, a, vc.Cover)
			coverSource = associatedCoverSource(a, coverSource)
		} else {
			vc.Matched = matchedWork(c.Items, bindings)
		}
		vc.coverSource = coverSource
		for _, g := range c.Groups {
			vg := ViewGroup{GroupKey: g.GroupKey, Label: g.Label, SortMode: g.SortMode, Items: []ViewItem{}}
			for _, it := range g.Items {
				vi := ViewItem{
					FileID:     it.FileID,
					FileName:   it.FileName,
					Episode:    it.Episode,
					Kind:       it.ParsedKind,
					Resolution: it.ParsedResolution,
					Group:      it.ParsedGroup,
					SizeBytes:  it.Size,
				}
				if mediaPrefix != "" {
					vi.Stream = mediaPrefix + "/" + url.PathEscape(it.FileID)
				}
				if p, ok := progress[it.FileID]; ok {
					vi.Progress = &ViewProgress{
						PositionSec: p.PositionSec, DurationSec: p.DurationSec, Completed: p.Completed,
					}
				}
				vg.Items = append(vg.Items, vi)
			}
			vc.Groups = append(vc.Groups, vg)
		}
		view.Clusters = append(view.Clusters, vc)
	}
	view.ContinueWatching = s.continueWatching(resolved, prefix, progress, bindings, assocs)
	if identify.Running || identify.Waiting || identify.Error != "" {
		view.Identify = &identify
	}
	return view, tones
}

// identifySnapshot 取后台识别的进度。在拿 s.mu 之前调用：识别器的锁不该嵌进媒体库的锁里。
func (s *LibraryService) identifySnapshot() IdentifyStatus {
	s.mu.RLock()
	status := s.identifyStatus
	s.mu.RUnlock()
	if status == nil {
		return IdentifyStatus{}
	}
	return status()
}

// isContinueInProgress 判断一条进度是否处于「看到一半」状态：
//   - 未看完条目：位置在 [continueMinSec, continueDoneRatio) 内；
//   - 已标记看完的条目（重看）：位置在 [continueMinSec, continueRewatchMaxRatio) 内。
func isContinueInProgress(p store.Progress) bool {
	if p.PositionSec < continueMinSec {
		return false
	}
	if p.Completed {
		return p.DurationSec > 0 && p.PositionSec/p.DurationSec < continueRewatchMaxRatio
	}
	return !(p.DurationSec > 0 && p.PositionSec/p.DurationSec >= continueDoneRatio)
}

// isContinueFinished 判断一条进度是否已看完（不含正重看到一半的条目）。
func isContinueFinished(p store.Progress) bool {
	if isContinueInProgress(p) {
		return false
	}
	if p.Completed {
		return true
	}
	return p.DurationSec > 0 && p.PositionSec/p.DurationSec >= continueDoneRatio
}

// pickNextEpisode 在同分组内为刚看完的集数寻找下一集未看完正片：
// 跳过同集号任意副本已看完的集；同集号有多字幕组副本时优先同字幕组，否则按文件名稳定取第一条。
func pickNextEpisode(items []library.Item, after library.Item, progress map[string]store.Progress) (library.Item, bool) {
	if after.ParsedKind != "main" || after.Episode == nil {
		return library.Item{}, false
	}
	finishedEps := map[int]bool{}
	for _, it := range items {
		if it.ParsedKind != "main" || it.Episode == nil {
			continue
		}
		if p, ok := progress[it.FileID]; ok && isContinueFinished(p) {
			finishedEps[*it.Episode] = true
		}
	}
	var best library.Item
	hasBest := false
	for _, it := range items {
		if it.ParsedKind != "main" || it.Episode == nil {
			continue
		}
		ep := *it.Episode
		if ep <= *after.Episode || finishedEps[ep] {
			continue
		}
		if !hasBest {
			best, hasBest = it, true
			continue
		}
		bestEp := *best.Episode
		if ep < bestEp {
			best = it
			continue
		}
		if ep == bestEp {
			curSame := sameParsedGroup(after.ParsedGroup, it.ParsedGroup)
			bestSame := sameParsedGroup(after.ParsedGroup, best.ParsedGroup)
			if curSame != bestSame {
				if curSame {
					best = it
				}
				continue
			}
			if it.FileName < best.FileName {
				best = it
			}
		}
	}
	return best, hasBest
}

func sameParsedGroup(a, b *string) bool {
	return a != nil && b != nil && *a != "" && *a == *b
}

// continueWatching 组装「继续观看」：每个作品分组取最近一条有效播放记录，
// 看到一半（含重看已看完集数）直接续播，刚看完则顺延推出同组下一集未看正片，按最近观看倒序。
func (s *LibraryService) continueWatching(
	clusters []clusterEntry,
	prefix string,
	progress map[string]store.Progress,
	bindings map[string]store.Binding,
	assocs map[string]store.Association,
) []ViewContinue {
	out := []ViewContinue{}
	for _, ce := range clusters {
		epCount := 0
		for _, it := range ce.cluster.Items {
			if it.ParsedKind == "main" {
				epCount++
			}
		}
		if epCount == 0 {
			epCount = len(ce.cluster.Items)
		}

		// 找出本分组最近一次有效播放（在看或已看完）；忽略未满 30s 的误点。
		var latestItem library.Item
		var latestProg store.Progress
		hasLatest := false
		for _, it := range ce.cluster.Items {
			p, ok := progress[it.FileID]
			if !ok || (!isContinueInProgress(p) && !isContinueFinished(p)) {
				continue
			}
			if !hasLatest || p.UpdatedAt > latestProg.UpdatedAt ||
				(p.UpdatedAt == latestProg.UpdatedAt && (episodeOrMax(it) > episodeOrMax(latestItem) ||
					(episodeOrMax(it) == episodeOrMax(latestItem) && it.FileName < latestItem.FileName))) {
				latestItem, latestProg, hasLatest = it, p, true
			}
		}
		if !hasLatest {
			continue
		}

		target := latestItem
		posSec := latestProg.PositionSec
		durSec := latestProg.DurationSec
		updatedAt := latestProg.UpdatedAt
		var fallbackItem *library.Item

		if !isContinueInProgress(latestProg) {
			next, ok := pickNextEpisode(ce.cluster.Items, latestItem, progress)
			if !ok {
				continue
			}
			target = next
			prevCopy := latestItem
			fallbackItem = &prevCopy
			if np, ok := progress[next.FileID]; ok && isContinueInProgress(np) {
				posSec, durSec = np.PositionSec, np.DurationSec
				if np.UpdatedAt > updatedAt {
					updatedAt = np.UpdatedAt
				}
			} else {
				posSec, durSec = 0, 0
			}
		}

		assoc, hasAssoc := assocs[ce.cluster.ClusterKey]
		bindingFor := func(fileID string) store.Binding {
			b := bindings[fileID]
			// 手动认定的作品优先：自动匹配的标题、集标题与封面可能正是认错的那部
			if hasAssoc && b.AnilistID != assoc.AnilistID {
				return store.Binding{}
			}
			return b
		}

		b := bindingFor(target.FileID)
		title := b.Title
		cover := artURL(prefix, target.FileID, b)
		coverSource := b.CoverURL
		anilistID := b.AnilistID

		// 顺延推出的下一集尚未播放/匹配时，借用刚看完那一集（或组内任一匹配集）的作品标题与封面。
		if fallbackItem != nil && (title == "" || cover == "" || anilistID == 0) {
			fb := bindingFor(fallbackItem.FileID)
			if title == "" {
				title = fb.Title
			}
			if anilistID == 0 {
				anilistID = fb.AnilistID
			}
			if cover == "" {
				if u := artURL(prefix, fallbackItem.FileID, fb); u != "" {
					cover, coverSource = u, fb.CoverURL
				}
			}
		}
		if hasAssoc {
			title = assoc.Title
			cover = associatedCover(prefix, ce.cluster.ClusterKey, assoc, cover)
			coverSource = associatedCoverSource(assoc, coverSource)
			if assoc.Mode == store.AssociationManual && assoc.AnilistID > 0 {
				anilistID = assoc.AnilistID
			} else {
				anilistID = 0
			}
		}
		if title == "" {
			title = clusterTitle(ce.cluster)
		}
		out = append(out, ViewContinue{
			FileID:       target.FileID,
			Title:        title,
			EpisodeTitle: b.EpisodeTitle,
			Episode:      target.Episode,
			EpisodeCount: epCount,
			Cover:        cover,
			PositionSec:  posSec,
			DurationSec:  durSec,
			UpdatedAt:    updatedAt,
			coverSource:  coverSource,
			anilistID:    anilistID,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	if len(out) > continueLimit {
		out = out[:continueLimit]
	}
	return out
}

// mergeByKey 把同一个 clusterKey 的分组并成一个（同一部番分在两个库目录里时会出现两次）：
// 视图里一个键只能有一张海报 —— 前端按键渲染列表、按键找作品页，重复的键会让第二个永远点不到。
// 合并时保留第一次出现的位置与代表集，文件与目录分组按出现顺序接上，置信度取高的。
func mergeByKey(clusters []clusterEntry) []clusterEntry {
	out := make([]clusterEntry, 0, len(clusters))
	at := map[string]int{}
	for _, ce := range clusters {
		i, ok := at[ce.cluster.ClusterKey]
		if !ok {
			at[ce.cluster.ClusterKey] = len(out)
			out = append(out, ce)
			continue
		}
		m := &out[i]
		// 两个库目录里一模一样的副本是同一个 fileId（名字|大小|修改时间）：只留一份
		seen := map[string]bool{}
		for _, it := range m.cluster.Items {
			seen[it.FileID] = true
		}
		items := append([]library.Item(nil), m.cluster.Items...)
		groups := append([]library.Group(nil), m.cluster.Groups...)
		for _, g := range ce.cluster.Groups {
			kept := make([]library.Item, 0, len(g.Items))
			for _, it := range g.Items {
				if !seen[it.FileID] {
					seen[it.FileID] = true
					kept = append(kept, it)
				}
			}
			if len(kept) == 0 {
				continue
			}
			items = append(items, kept...)
			// 两块盘上同名的子目录得到同一个 groupKey（目录键相对各自的库根）：并进同一个分组，
			// 界面按 groupKey 渲染列表，重复的键会让 React 丢失或重复兄弟节点
			if j := slices.IndexFunc(groups, func(x library.Group) bool { return x.GroupKey == g.GroupKey }); j >= 0 {
				merged := groups[j]
				merged.Items = append(append([]library.Item(nil), merged.Items...), kept...)
				sortGroupItems(merged.Items)
				groups[j] = merged
				continue
			}
			g.Items = kept
			groups = append(groups, g)
		}
		m.cluster.Items, m.cluster.Groups = items, groups
		if m.cluster.Representative == nil {
			m.cluster.Representative = ce.cluster.Representative
		}
		m.confidence = max(m.confidence, ce.confidence)
	}
	return out
}

// sortGroupItems 按集号升序（没有集号的排最后），同集号按文件名 —— 与扫描时分组内的排序一致。
func sortGroupItems(items []library.Item) {
	slices.SortStableFunc(items, func(a, b library.Item) int {
		ea, eb := episodeOrMax(a), episodeOrMax(b)
		if ea != eb {
			return ea - eb
		}
		return strings.Compare(a.FileName, b.FileName)
	})
}

func episodeOrMax(it library.Item) int {
	if it.Episode == nil {
		return math.MaxInt
	}
	return *it.Episode
}

func clusterTitle(c library.Cluster) string {
	if c.Representative != nil && c.Representative.ParsedTitle != nil && *c.Representative.ParsedTitle != "" {
		return *c.Representative.ParsedTitle
	}
	if len(c.Groups) > 0 {
		return c.Groups[0].Label
	}
	return c.ClusterKey
}
