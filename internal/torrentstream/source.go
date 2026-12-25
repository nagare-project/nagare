// Source：磁力流的 player.MediaSource 实现。
//
// 本文件【不】import internal/player —— player 在上游，反向 import 会成环。
// 结构性满足那四个方法即可，调用方那边有编译期断言兜底。
package torrentstream

import (
	"context"
	"strconv"
	"strings"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
)

// SourceBackend abstracts session-backed stream operations for Source.
type SourceBackend interface {
	MPVPath(infohash string, index int) string
	Probe(ctx context.Context, infohash string, index int) error
	Hash16M(ctx context.Context, infohash string, index int) (string, error)
	Siblings(infohash string, index int) (prev, next *FileChoice)
	OpenSibling(ctx context.Context, from *Source, dir int) (*Source, error)
}

var _ SourceBackend = (*session)(nil)

// Source 是一次磁力播放的媒体来源。构造后只读。
type Source struct {
	backend  SourceBackend
	item     library.Item
	infohash string
	index    int
	// anilistID / titles 是用户在哪部目录作品里点的播放（从搜索页播放时为零值）。
	// 播放管线拿它校验弹幕匹配没有认成别的作品；只在本机用，磁力本身从不随它发往任何地方。
	anilistID int
	titles    []string
	// subPaths 是本集随种子落盘到缓存目录的匹配外挂字幕路径（简体优先，繁体次之）。构造后只读。
	subPaths []string
	// discard 只在合集里换集得到的 Source 上有：窗口最终没换上这一集时把种子换回原来那一集（见 switch.go）。
	discard func()
}

// NewSource constructs a read-only Source backed by backend.
func NewSource(backend SourceBackend, item library.Item, infohash string, index int, subPaths []string, discard func()) *Source {
	var subs []string
	if len(subPaths) > 0 {
		subs = append([]string(nil), subPaths...)
	}
	return &Source{
		backend:  backend,
		item:     item,
		infohash: infohash,
		index:    index,
		subPaths: subs,
		discard:  discard,
	}
}

// WithMatchHints 返回带上目录作品身份的副本（Source 构造后只读，不就地改）。
func (s *Source) WithMatchHints(anilistID int, titles []string) *Source {
	out := *s
	out.anilistID = anilistID
	out.titles = append([]string(nil), titles...)
	if len(s.subPaths) > 0 {
		out.subPaths = append([]string(nil), s.subPaths...)
	} else {
		out.subPaths = nil
	}
	return &out
}

// SubPaths 返回本集随种子下载到本地缓存的匹配外挂字幕路径（简体优先，繁体次之）。
// 返回新副本，无字幕时返回 nil。
func (s *Source) SubPaths() []string {
	if len(s.subPaths) == 0 {
		return nil
	}
	return append([]string(nil), s.subPaths...)
}

// MatchHints 交出目录作品身份：anilistID 用来校验关键词匹配没有命中别的作品，
// titles 是文件名里的标题失手后可以再试的目录标题。结构性满足播放管线的 player.MatchHinted。
func (s *Source) MatchHints() (int, []string) {
	return s.anilistID, append([]string(nil), s.titles...)
}

// newSource 由会话在缓冲完成后构造。
func (s *session) newSource(subPaths ...string) *Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	return NewSource(s, s.item, s.infohash, s.index, subPaths, nil)
}

// Item 返回走同一条解析链派生的库条目：下游（弹幕匹配、进度回写、看完同步）
// 因此完全不必区分媒体来自本地文件还是磁力。
func (s *Source) Item() library.Item { return s.item }

// MPVPath 返回交给 mpv 的流地址。每次现算：能力段每进程轮换，
// 缓存下来的 URL 会在轮换后失效。
func (s *Source) MPVPath() string {
	if s.backend == nil {
		return ""
	}
	return s.backend.MPVPath(s.infohash, s.index)
}

// Probe 确认这条流仍然可服务。会话被停掉（用户取消、切了另一条磁力）之后
// 再启动 mpv 只会得到 404，不如在这里就说清楚。
func (s *Source) Probe(ctx context.Context) error {
	if s.backend == nil {
		return errs.New(errs.CategoryTorrent, "torrentstream.probe",
			"这条磁力的播放会话已经结束", "重新点一次播放")
	}
	return s.backend.Probe(ctx, s.infohash, s.index)
}

// Hash16M 读前 16MB 算 dandanplay 匹配用的 MD5。
//
// 复用 library.Hash16MFrom：取样长度与算法只能有一份，否则同一个文件在本地库
// 和磁力两条路上会算出两个哈希。启动期本来就钉住了头部这一段，正常几秒内到齐；
// 迟迟不到时返回错误，由播放管线降级成「弹幕未匹配」，播放本身不受影响。
func (s *Source) Hash16M(ctx context.Context) (string, error) {
	if s.backend == nil {
		return "", errs.New(errs.CategoryTorrent, "torrentstream.hash",
			"播放会话已结束，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配")
	}
	return s.backend.Hash16M(ctx, s.infohash, s.index)
}

func (s *session) MPVPath(infohash string, index int) string {
	base := strings.TrimSuffix(s.engine.streamBase(), "/")
	return base + "/t/" + infohash + "/" + strconv.Itoa(index)
}

func (s *session) Probe(_ context.Context, infohash string, index int) error {
	if s.target(infohash, index) == nil {
		return errs.New(errs.CategoryTorrent, "torrentstream.probe",
			"这条磁力的播放会话已经结束", "重新点一次播放")
	}
	return nil
}

func (s *session) Hash16M(ctx context.Context, infohash string, index int) (string, error) {
	target := s.target(infohash, index)
	if target == nil {
		return "", errs.New(errs.CategoryTorrent, "torrentstream.hash",
			"播放会话已结束，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配")
	}
	// 只读头部：窗口与预读都止于 16MB（见 streamTarget.openHead）。
	reader, err := target.openHead(ctx, library.Hash16MBytes)
	if err != nil {
		return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
			"无法读取头部数据", "弹幕会退回按文件名匹配", err)
	}
	defer reader.Close()

	sum, err := library.Hash16MFrom(reader)
	if err != nil {
		return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
			"头部数据迟迟没到，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配，播放不受影响", err)
	}
	return sum, nil
}

func (s *Source) TracePlayback(advancing bool) {
	if observer, ok := s.backend.(interface{ TraceFilePlayback(int, bool) }); ok {
		observer.TraceFilePlayback(s.index, advancing)
	}
}

// CacheWaitSeconds 返回流后端建议的起播和断流恢复缓存时长。零值沿用播放器默认设置。
func (s *Source) CacheWaitSeconds() int {
	if backend, ok := s.backend.(interface{ FileCacheWaitSeconds(int) int }); ok {
		return backend.FileCacheWaitSeconds(s.index)
	}
	return 0
}
