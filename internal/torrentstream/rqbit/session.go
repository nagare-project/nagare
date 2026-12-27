//go:build !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/nagare-project/nagare/internal/episodenav"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

const (
	opSwitch            = "torrentstream.switch"
	statusPollInterval  = 200 * time.Millisecond
	pendingGateCap      = 0.99
	hash16MTimeout      = 45 * time.Second
	deleteActionTimeout = 3 * time.Second
	tailPrefetchMinSize = 12_000_000
	tailPrefetchBytes   = 1 << 20
	mkvTailBytes        = 64 << 10
)

var (
	bufferStartBytes = 2 << 20
	awaitingTTL      = 10 * time.Minute
	bufferTimeout    = 50 * time.Second
)

type retiredFile struct {
	index int
	item  library.Item
	size  int64
}

type fileSnapshot struct {
	index   int
	item    library.Item
	size    int64
	retired *retiredFile
	phase   string
}

type session struct {
	backend *Backend
	locator string
	trace   playbackTrace
	streams atomic.Uint64

	// Cached inputs for awaiting selection reuse.
	cleanMagnet  string
	torrentBytes []byte
	metaInfo     *metainfo.MetaInfo
	entries      []torrentstream.FileEntry

	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	baseURL     string
	torrentID   int
	hasTorrent  bool
	infohash    string
	name        string
	index       int
	item        library.Item
	fileSize    int64
	pieceLength int64
	retired     *retiredFile
	cands       []torrentstream.Candidate
	fileGen     uint64
	leaseGen    uint64
	leaseActive bool
	phase       string
	awaiting    bool
	awaitTimer  *time.Timer
	writeErr    string
	closed      bool
	prefetch    *headPrefetch

	peers    int
	seeders  int
	downRate int64
	upRate   int64
	buffered float64
	progress float64
	sample   transferSample
}

var _ torrentstream.SourceBackend = (*session)(nil)

func (s *session) MPVPath(infohash string, index int) string {
	base := strings.TrimSuffix(s.backend.streamBase(), "/")
	return base + "/t/" + strings.ToLower(infohash) + "/" + strconv.Itoa(index)
}

func (s *session) Probe(_ context.Context, infohash string, index int) error {
	if _, _, _, _, _, _, ok := s.target(infohash, index); !ok {
		return errs.New(errs.CategoryTorrent, "torrentstream.probe",
			"这条磁力的播放会话已经结束", "重新点一次播放")
	}
	return nil
}

func (s *session) Hash16M(ctx context.Context, infohash string, index int) (digest string, resultErr error) {
	started := time.Now()
	s.trace.event("hash_start", "index=%d timeout_ms=%d", index, hash16MTimeout.Milliseconds())
	defer func() {
		s.trace.event("hash", "index=%d duration_ms=%d result=%s", index, time.Since(started).Milliseconds(), diagnosticResult(resultErr))
	}()
	baseURL, tid, fileIdx, _, fileSize, _, ok := s.target(infohash, index)
	if !ok {
		return "", errs.New(errs.CategoryTorrent, "torrentstream.hash",
			"播放会话已结束，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配")
	}
	if fileSize <= 0 {
		sum, err := library.Hash16MFrom(bytes.NewReader(nil))
		if err != nil {
			return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
				"无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配", err)
		}
		return sum, nil
	}

	hCtx, cancel := context.WithTimeout(ctx, hash16MTimeout)
	defer cancel()
	stopWatch := context.AfterFunc(s.ctx, cancel)
	defer stopWatch()

	if hp := s.activePrefetch(infohash, index); hp != nil {
		select {
		case <-hp.doneCh:
			hp.mu.Lock()
			sum, hashErr := hp.hash, hp.hashErr
			hp.mu.Unlock()
			if hashErr == nil && sum != "" {
				return sum, nil
			}
			if hashErr != nil && hCtx.Err() == nil && !s.isClosed() {
				s.trace.event("hash_retry", "index=%d result=%s", index, diagnosticResult(hashErr))
			}
		case <-hCtx.Done():
			hp.mu.Lock()
			read := hp.read
			hp.mu.Unlock()
			s.trace.event("hash_wait", "index=%d head_bytes=%d result=%s", index, read, diagnosticResult(hCtx.Err()))
			return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
				"头部数据迟迟没到，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配，播放不受影响", hCtx.Err())
		}
	}

	if hCtx.Err() != nil {
		return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
			"头部数据迟迟没到，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配，播放不受影响", hCtx.Err())
	}

	limit := min(int64(library.Hash16MBytes), fileSize)
	rangeHdr := fmt.Sprintf("bytes=0-%d", limit-1)

	resp, err := s.backend.api.OpenStream(hCtx, baseURL, tid, fileIdx, rangeHdr)
	if err != nil {
		return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
			"头部数据迟迟没到，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配，播放不受影响", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		s.trace.event("hash_http", "index=%d status=%d", index, resp.StatusCode)
		return "", errs.New(errs.CategoryTorrent, "torrentstream.hash",
			"无法读取头部数据", "弹幕会退回按文件名匹配")
	}

	sum, err := hashExactPrefix(resp.Body, limit)
	if err != nil {
		return "", errs.Wrap(errs.CategoryTorrent, "torrentstream.hash",
			"头部数据迟迟没到，无法计算弹幕匹配哈希", "弹幕会退回按文件名匹配，播放不受影响", err)
	}
	return sum, nil
}

func (s *session) Siblings(infohash string, index int) (prev, next *torrentstream.FileChoice) {
	return s.siblingChoice(infohash, index, -1), s.siblingChoice(infohash, index, 1)
}

func (s *session) OpenSibling(ctx context.Context, from *torrentstream.Source, dir int) (*torrentstream.Source, error) {
	if dir == 0 {
		return nil, errs.New(errs.CategoryInternal, opSwitch, "切集方向无效", "这是 nagare 自身的问题，请反馈")
	}
	if s.backend == nil || from == nil {
		return nil, errSwitchStopped(dir, nil)
	}
	return s.backend.switchFile(ctx, from, dir)
}

func (s *session) newSource(subPaths ...string) *torrentstream.Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	return torrentstream.NewSource(s, s.item, s.infohash, s.index, subPaths, nil)
}

func (s *session) target(infohash string, index int) (baseURL string, tid, fileIdx int, name string, size int64, current, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.hasTorrent || s.infohash == "" || !strings.EqualFold(s.infohash, infohash) {
		return "", 0, 0, "", 0, false, false
	}
	switch {
	case s.index == index:
		return s.baseURL, s.torrentID, s.index, s.item.FileName, s.fileSize, true, true
	case s.retired != nil && s.retired.index == index:
		return s.baseURL, s.torrentID, s.retired.index, s.retired.item.FileName, s.retired.size, false, true
	default:
		return "", 0, 0, "", 0, false, false
	}
}

func (s *session) reusableFor(locator string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.awaiting && s.locator == locator && len(s.entries) > 0
}

func (s *session) resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.awaiting = false
	s.phase = torrentstream.PhaseSelecting
	s.stopAwaitTimerLocked()
}

func (s *session) markAwaiting() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.awaiting = true
	s.phase = torrentstream.PhaseSelecting
	s.stopAwaitTimerLocked()
	s.awaitTimer = time.AfterFunc(awaitingTTL, s.expireAwaiting)
}

func (s *session) stopAwaitTimerLocked() {
	if s.awaitTimer != nil {
		s.awaitTimer.Stop()
		s.awaitTimer = nil
	}
}

func (s *session) expireAwaiting() {
	s.mu.Lock()
	stale := !s.closed && s.awaiting
	s.mu.Unlock()
	if !stale {
		return
	}
	log.Printf("torrent: 选集列表 %v 无人选择，已释放该种子", awaitingTTL)
	s.backend.stopSession(s)
}

func (s *session) setPhase(phase string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.phase = phase
	}
}

func (s *session) close() (baseURL string, tid int, infohash string, leaseGen uint64, hasTorrent bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", 0, "", 0, false
	}
	s.closed = true
	s.stopAwaitTimerLocked()
	baseURL, tid, infohash, leaseGen, hasTorrent = s.baseURL, s.torrentID, s.infohash, s.leaseGen, s.hasTorrent
	s.retired = nil
	s.phase = torrentstream.PhaseIdle
	prev := s.prefetch
	s.prefetch = nil
	s.mu.Unlock()

	if prev != nil {
		prev.cancel()
	}
	s.cancel()
	return baseURL, tid, infohash, leaseGen, hasTorrent
}

type headPrefetch struct {
	infohash string
	index    int
	ctx      context.Context
	cancel   context.CancelFunc
	gateCh   chan struct{}
	doneCh   chan struct{}
	gateOnce sync.Once
	doneOnce sync.Once

	mu       sync.Mutex
	read     int64
	gateDone bool
	gateErr  error
	hash     string
	hashErr  error
}

func (hp *headPrefetch) closeGate(err error) {
	hp.gateOnce.Do(func() {
		hp.mu.Lock()
		if err != nil {
			if hp.gateErr == nil {
				hp.gateErr = err
			}
		} else {
			hp.gateDone = true
		}
		hp.mu.Unlock()
		close(hp.gateCh)
	})
}

func (hp *headPrefetch) finish(hash string, err error) {
	hp.closeGate(err)
	hp.doneOnce.Do(func() {
		hp.mu.Lock()
		hp.hash = hash
		hp.hashErr = err
		hp.mu.Unlock()
		close(hp.doneCh)
	})
}

func (hp *headPrefetch) isGateDone() bool {
	hp.mu.Lock()
	defer hp.mu.Unlock()
	return hp.gateDone
}

func (hp *headPrefetch) bufferedRatio(gate int64) float64 {
	if gate <= 0 {
		return 1
	}
	hp.mu.Lock()
	read := hp.read
	done := hp.gateDone
	hp.mu.Unlock()
	if done {
		return 1
	}
	if read >= gate {
		return pendingGateCap
	}
	return min(float64(read)/float64(gate), pendingGateCap)
}

func (s *session) clearPrefetch() {
	s.mu.Lock()
	prev := s.prefetch
	s.prefetch = nil
	s.mu.Unlock()
	if prev != nil {
		prev.cancel()
	}
}

func (s *session) activePrefetch(infohash string, index int) *headPrefetch {
	s.mu.Lock()
	hp := s.prefetch
	s.mu.Unlock()
	if hp == nil || !strings.EqualFold(hp.infohash, infohash) || hp.index != index {
		return nil
	}
	return hp
}

func (s *session) startHeadPrefetch() (*headPrefetch, int64) {
	s.mu.Lock()
	tailLen := containerTailBytes(s.item.FileName, s.fileSize)
	prev := s.prefetch
	infohash := s.infohash
	index := s.index
	baseURL := s.baseURL
	tid := s.torrentID
	fileSize := s.fileSize
	closed := s.closed || !s.hasTorrent || baseURL == "" || index < 0
	if prev != nil {
		s.prefetch = nil
	}
	if closed {
		s.mu.Unlock()
		if prev != nil {
			prev.cancel()
		}
		return nil, 0
	}

	gate := int64(bufferStartBytes)
	if fileSize > 0 && fileSize < gate {
		gate = fileSize
	}

	pCtx, cancel := context.WithCancel(s.ctx)
	hp := &headPrefetch{
		infohash: infohash,
		index:    index,
		ctx:      pCtx,
		cancel:   cancel,
		gateCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	s.buffered = 0
	s.downRate = 0
	s.sample = transferSample{}
	s.prefetch = hp
	s.streams.Store(0)
	s.mu.Unlock()

	if prev != nil {
		prev.cancel()
	}

	if fileSize <= 0 {
		sum, err := library.Hash16MFrom(bytes.NewReader(nil))
		hp.finish(sum, err)
		return hp, 0
	}

	go s.runHeadPrefetch(pCtx, hp, baseURL, tid, index, fileSize, gate, tailLen)
	return hp, gate
}

func (s *session) runTailPrefetch(ctx context.Context, baseURL string, tid, fileIdx int, fileSize, tailLen int64) {
	rangeHdr := fmt.Sprintf("bytes=%d-%d", fileSize-tailLen, fileSize-1)
	resp, err := s.backend.api.OpenStream(ctx, baseURL, tid, fileIdx, rangeHdr)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, tailLen))
}

func (s *session) runHeadPrefetch(ctx context.Context, hp *headPrefetch, baseURL string, tid, fileIdx int, fileSize, gate, tailLen int64) {
	limit := min(int64(library.Hash16MBytes), fileSize)
	rangeHdr := fmt.Sprintf("bytes=0-%d", limit-1)

	resp, err := s.backend.api.OpenStartupStream(ctx, baseURL, tid, fileIdx, rangeHdr)
	if err != nil {
		s.trace.event("head_headers", "index=%d result=%s", fileIdx, diagnosticResult(err))
		hp.finish("", err)
		return
	}
	defer resp.Body.Close()
	s.trace.event("head_headers", "index=%d status=%d target_bytes=%d", fileIdx, resp.StatusCode, limit)

	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		hp.finish("", fmt.Errorf("unexpected HTTP %d", resp.StatusCode))
		return
	}

	h := md5.New()
	buf := make([]byte, 32*1024)
	var total int64
	tailStarted := false
	for total < limit {
		toRead := int64(len(buf))
		if rem := limit - total; rem < toRead {
			toRead = rem
		}
		n, readErr := resp.Body.Read(buf[:toRead])
		if n > 0 {
			if total == 0 {
				s.trace.event("head_first_byte", "index=%d", fileIdx)
			}
			_, _ = h.Write(buf[:n])
			total += int64(n)
			hp.mu.Lock()
			hp.read = total
			hp.mu.Unlock()
			if total >= gate {
				if !tailStarted && tailLen > 0 {
					tailStarted = true
					// 首段连续门槛通过后再预热尾部索引，避免启动期与头部争抢调度优先级。
					go s.runTailPrefetch(ctx, baseURL, tid, fileIdx, fileSize, tailLen)
				}
				hp.closeGate(nil)
			}
		}
		if readErr != nil {
			if readErr == io.EOF && total >= limit {
				break
			}
			if readErr == io.EOF {
				hp.finish("", io.ErrUnexpectedEOF)
				return
			}
			hp.finish("", readErr)
			return
		}
	}
	hp.finish(hex.EncodeToString(h.Sum(nil)), nil)
}

func hashExactPrefix(r io.Reader, limit int64) (string, error) {
	h := md5.New()
	n, err := io.Copy(h, io.LimitReader(r, limit))
	if err != nil {
		return "", err
	}
	if n < limit {
		return "", io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *session) refresh(ctx context.Context) error {
	s.mu.Lock()
	closed := s.closed
	hasTorrent := s.hasTorrent
	baseURL := s.baseURL
	tid := s.torrentID
	idx := s.index
	fileSize := s.fileSize
	phase := s.phase
	hp := s.prefetch
	s.mu.Unlock()

	if closed || !hasTorrent || baseURL == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stats, err := s.backend.api.TorrentStats(reqCtx, baseURL, tid)
	if err != nil {
		return err
	}

	var fileDone int64
	if idx >= 0 && idx < len(stats.FileProgress) {
		fileDone = int64(stats.FileProgress[idx])
	} else {
		fileDone = int64(stats.ProgressBytes)
	}

	gate := int64(bufferStartBytes)
	if fileSize > 0 && fileSize < gate {
		gate = fileSize
	}

	var buffered, progress float64
	switch {
	case fileSize <= 0:
		buffered, progress = 1, 1
	case stats.Finished || fileDone >= fileSize:
		buffered, progress = 1, 1
	default:
		progress = float64(fileDone) / float64(fileSize)
		if gate <= 0 || fileDone >= gate {
			buffered = 1
		} else {
			buffered = min(float64(fileDone)/float64(gate), pendingGateCap)
		}
	}

	var peers, seeders int
	var downRate, upRate, fetchedBytes int64
	var sample transferSample
	if stats.Live != nil {
		peers = int(stats.Live.Snapshot.PeerStats.Live)
		seeders = int(stats.Live.Snapshot.PeerStats.LiveSeeders)
		downRate = int64(stats.Live.DownloadSpeed.Mbps * 1024 * 1024)
		upRate = int64(stats.Live.UploadSpeed.Mbps * 1024 * 1024)
		fetchedBytes = int64(stats.Live.Snapshot.FetchedBytes)
		sample = transferSample{
			at:         time.Now(),
			fetched:    fetchedBytes,
			checked:    stats.Live.Snapshot.DownloadedAndCheckedBytes,
			connecting: stats.Live.Snapshot.PeerStats.Connecting,
			queued:     stats.Live.Snapshot.PeerStats.Queued,
		}
	}

	prefetchRatio := 0.0
	prefetchGateDone := false
	hasPrefetchRatio := false
	if phase == torrentstream.PhaseBuffering && hp != nil {
		prefetchRatio = hp.bufferedRatio(gate)
		prefetchGateDone = hp.isGateDone()
		hasPrefetchRatio = true
	}

	var writeErr string
	if stats.Error != nil && *stats.Error != "" {
		writeErr = *stats.Error
	} else if stats.State == "error" {
		writeErr = "磁力下载发生错误"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.index != idx {
		return nil
	}
	s.peers, s.seeders = peers, seeders
	s.sample = sample
	s.downRate, s.upRate = downRate, upRate
	if s.phase == torrentstream.PhaseBuffering {
		if hasPrefetchRatio && s.prefetch == hp {
			if prefetchGateDone {
				s.buffered = 1
			} else {
				s.buffered = max(s.buffered, min(prefetchRatio, pendingGateCap))
			}
		} else if s.prefetch == nil {
			s.buffered = 0
		}
	} else {
		s.buffered = buffered
	}
	s.progress = progress
	if writeErr != "" && s.writeErr == "" {
		s.writeErr = writeErr
	}
	return nil
}

func (s *session) waitBuffered(parentCtx, waitCtx context.Context) (resultErr error) {
	timeout := time.NewTimer(bufferTimeout)
	defer timeout.Stop()
	tick := time.NewTicker(statusPollInterval)
	defer tick.Stop()

	hp, gate := s.startHeadPrefetch()
	if hp == nil {
		return errSessionStopped()
	}
	deadline, hasDeadline := waitCtx.Deadline()
	remaining := bufferTimeout
	if hasDeadline {
		remaining = min(remaining, time.Until(deadline))
	}
	s.trace.event("buffer_start", "index=%d gate_bytes=%d remaining_ms=%d", hp.index, gate, remaining.Milliseconds())
	defer func() {
		reason := diagnosticResult(resultErr)
		if resultErr != nil && waitCtx.Err() != nil {
			reason = diagnosticResult(waitCtx.Err())
		}
		s.logBuffer(hp, gate, reason)
	}()
	sampleCtx, stopSampling := context.WithCancel(hp.ctx)
	defer stopSampling()
	go s.watchHead(sampleCtx, hp)
	var nextSample time.Time

	abortPrefetch := func() {
		s.mu.Lock()
		if s.prefetch == hp {
			s.prefetch = nil
		}
		s.mu.Unlock()
		hp.cancel()
	}

	updateStats := func() (string, error) {
		refreshErr := s.refresh(waitCtx)
		if refreshErr != nil {
			ratio := hp.bufferedRatio(gate)
			s.mu.Lock()
			if !s.closed && s.prefetch == hp {
				s.buffered = max(s.buffered, ratio)
			}
			s.mu.Unlock()
		}
		if time.Now().After(nextSample) {
			nextSample = time.Now().Add(diagnosticInterval)
			if refreshErr != nil {
				s.trace.event("stats", "result=%s", diagnosticResult(refreshErr))
			}
			s.logBuffer(hp, gate, "sample")
		}
		s.mu.Lock()
		errMsg := s.writeErr
		s.mu.Unlock()
		if errMsg != "" {
			abortPrefetch()
			return "", errs.New(errs.CategoryTorrent, "torrentstream.buffer", errMsg, "换一条资源或稍后重试")
		}
		return "", nil
	}

	if _, err := updateStats(); err != nil {
		return err
	}

	for {
		select {
		case <-hp.gateCh:
			hp.mu.Lock()
			gateErr := hp.gateErr
			hp.mu.Unlock()
			prefetchStopped := hp.ctx.Err() != nil
			if gateErr != nil || parentCtx.Err() != nil || waitCtx.Err() != nil || prefetchStopped {
				abortPrefetch()
				if parentCtx.Err() != nil {
					return errRequestCanceled(parentCtx.Err())
				}
				if waitCtx.Err() != nil {
					return errs.New(errs.CategoryTorrent, "torrentstream.buffer",
						"缓冲超时，分享者太少", "稍后重试，或换一条分享者更多的资源")
				}
				if prefetchStopped || s.isClosed() {
					return errSessionStopped()
				}
				return errs.Wrap(errs.CategoryTorrent, "torrentstream.buffer",
					"起播缓冲读取失败", "换一条资源或稍后重试", gateErr)
			}
			s.mu.Lock()
			if s.closed || s.prefetch != hp {
				s.mu.Unlock()
				abortPrefetch()
				return errSessionStopped()
			}
			s.buffered = 1
			s.mu.Unlock()
			return nil

		case <-tick.C:
			if _, err := updateStats(); err != nil {
				return err
			}

		case <-waitCtx.Done():
			abortPrefetch()
			if parentCtx.Err() != nil {
				return errRequestCanceled(parentCtx.Err())
			}
			return errs.New(errs.CategoryTorrent, "torrentstream.buffer",
				"缓冲超时，分享者太少", "稍后重试，或换一条分享者更多的资源")

		case <-s.ctx.Done():
			abortPrefetch()
			return errSessionStopped()

		case <-timeout.C:
			abortPrefetch()
			return errs.New(errs.CategoryTorrent, "torrentstream.buffer",
				"缓冲超时，分享者太少", "稍后重试，或换一条分享者更多的资源")
		}
	}
}

func (s *session) fill(st *torrentstream.Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Active = !s.closed
	st.Phase = s.phase
	st.Name = s.name
	st.FileName = s.item.FileName
	st.Infohash = s.infohash
	st.Peers, st.Seeders = s.peers, s.seeders
	st.DownRate, st.UpRate = s.downRate, s.upRate
	st.Buffered, st.Progress = s.buffered, s.progress
	if s.writeErr != "" {
		st.Error = s.writeErr
	}
}

func (s *session) servableLocked(infohash string, index int) bool {
	if s.closed || s.infohash == "" || !strings.EqualFold(s.infohash, infohash) {
		return false
	}
	return (s.index == index) || (s.retired != nil && s.retired.index == index)
}

func (s *session) sibling(infohash string, index, dir int) (torrentstream.Candidate, bool) {
	s.mu.Lock()
	if !s.servableLocked(infohash, index) {
		s.mu.Unlock()
		return torrentstream.Candidate{}, false
	}
	cands := s.cands
	s.mu.Unlock()
	return siblingOf(cands, infohash, index, dir)
}

func (s *session) siblingChoice(infohash string, index, dir int) *torrentstream.FileChoice {
	c, ok := s.sibling(infohash, index, dir)
	if !ok {
		return nil
	}
	return &torrentstream.FileChoice{
		Index:   c.Index,
		Name:    c.Item.FileName,
		Path:    c.Item.RelativePath,
		Size:    c.Item.Size,
		Episode: c.Item.Episode,
	}
}

func siblingOf(cands []torrentstream.Candidate, infohash string, index, dir int) (torrentstream.Candidate, bool) {
	items := make([]library.Item, len(cands))
	cur := -1
	for i, c := range cands {
		items[i] = c.Item
		items[i].FileID = torrentstream.TorrentFileID(infohash, c.Index)
		if c.Index == index {
			cur = i
		}
	}
	if cur < 0 {
		return torrentstream.Candidate{}, false
	}
	i, ok := episodenav.Pick(items[cur], items, dir)
	if !ok {
		return torrentstream.Candidate{}, false
	}
	return cands[i], true
}

func (s *session) snapshotFile() (fileSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.index < 0 {
		return fileSnapshot{}, false
	}
	return fileSnapshot{
		index:   s.index,
		item:    s.item,
		size:    s.fileSize,
		retired: s.retired,
		phase:   s.phase,
	}, true
}

func (s *session) bumpFileGen() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fileGen++
	return s.fileGen
}

func (s *session) fileGenIs(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fileGen == gen
}

func (b *Backend) switchFile(ctx context.Context, from *torrentstream.Source, dir int) (*torrentstream.Source, error) {
	b.prepMu.Lock()
	defer b.prepMu.Unlock()

	s := b.currentSession()
	if s == nil || s.isClosed() {
		return nil, errSwitchStopped(dir, nil)
	}
	fromHash, fromIndex, ok := parseSourceFileID(from)
	if !ok {
		return nil, errSwitchStopped(dir, nil)
	}

	s.mu.Lock()
	hasTorrent := s.hasTorrent
	baseURL := s.baseURL
	tid := s.torrentID
	infohash := s.infohash
	s.mu.Unlock()
	if !hasTorrent || baseURL == "" || !strings.EqualFold(infohash, fromHash) {
		return nil, errSwitchStopped(dir, nil)
	}

	target, ok := s.sibling(infohash, fromIndex, dir)
	if !ok {
		return nil, errs.New(errs.CategoryTorrent, opSwitch,
			"这个种子里没有"+switchWord(dir), "回到网页上选别的资源")
	}

	before, ok := s.snapshotFile()
	if !ok {
		return nil, errSwitchStopped(dir, nil)
	}
	back, ok := windowFile(before, fromIndex)
	if !ok {
		return nil, errSwitchStopped(dir, nil)
	}

	if before.index != target.Index {
		s.clearPrefetch()
		item := target.Item
		item.FileID = torrentstream.TorrentFileID(infohash, target.Index)

		if err := updateOnlyFilesWithHash(ctx, b.api, baseURL, tid, []int{target.Index}, infohash); err != nil {
			if s.isClosed() {
				return nil, errSwitchStopped(dir, err)
			}
			return nil, errs.Wrap(errs.CategoryTorrent, opSwitch,
				"种子里的"+switchWord(dir)+"没能打开", "回到网页上选这一集播放", err)
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, errSwitchStopped(dir, nil)
		}
		if before.index == fromIndex {
			s.retired = &retiredFile{index: before.index, item: before.item, size: before.size}
		} else if before.retired != nil && before.retired.index == fromIndex {
			s.retired = before.retired
		}
		s.index = target.Index
		s.item = item
		s.fileSize = target.Item.Size
		s.buffered = 0
		s.progress = 0
		s.fileGen++
		s.mu.Unlock()
	}

	s.setPhase(torrentstream.PhaseBuffering)
	if err := s.waitBuffered(ctx, ctx); err != nil {
		s.restore(back)
		return nil, switchFailure(ctx, s, dir, err)
	}
	subPaths := s.downloadSubtitles(ctx, target.Index)
	s.setPhase(torrentstream.PhaseReady)
	gen := s.bumpFileGen()
	s.mu.Lock()
	curItem := s.item
	curHash := s.infohash
	curIdx := s.index
	s.mu.Unlock()
	out := torrentstream.NewSource(s, curItem, curHash, curIdx, subPaths, func() {
		b.revertSwitch(s, gen, back)
	})
	return out, nil
}

func parseSourceFileID(src *torrentstream.Source) (infohash string, index int, ok bool) {
	fid := src.Item().FileID
	if !strings.HasPrefix(fid, "t:") {
		return "", 0, false
	}
	rest := fid[len("t:"):]
	slash := strings.LastIndexByte(rest, '/')
	if slash <= 0 || slash+1 >= len(rest) {
		return "", 0, false
	}
	idx, err := strconv.Atoi(rest[slash+1:])
	if err != nil || idx < 0 {
		return "", 0, false
	}
	return rest[:slash], idx, true
}

func windowFile(live fileSnapshot, fromIndex int) (fileSnapshot, bool) {
	if live.index == fromIndex {
		return live, true
	}
	r := live.retired
	if r == nil || r.index != fromIndex {
		return fileSnapshot{}, false
	}
	return fileSnapshot{
		index: r.index,
		item:  r.item,
		size:  r.size,
		phase: live.phase,
	}, true
}

func (b *Backend) revertSwitch(sess *session, gen uint64, before fileSnapshot) {
	b.prepMu.Lock()
	defer b.prepMu.Unlock()
	if b.currentSession() != sess || !sess.fileGenIs(gen) {
		return
	}
	sess.restore(before)
	sess.bumpFileGen()
	log.Printf("torrent: 窗口没有换到准备好的那一集，种子换回原来那一集")
}

func (s *session) restore(before fileSnapshot) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.phase = before.phase
	if s.index == before.index {
		s.mu.Unlock()
		return
	}
	prev := s.prefetch
	s.prefetch = nil
	baseURL := s.baseURL
	tid := s.torrentID
	s.index = before.index
	s.item = before.item
	s.fileSize = before.size
	s.downRate = 0
	s.sample = transferSample{}
	s.retired = before.retired
	s.mu.Unlock()

	if prev != nil {
		prev.cancel()
	}

	if baseURL != "" {
		s.mu.Lock()
		infohash := s.infohash
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		_ = updateOnlyFilesWithHash(ctx, s.backend.api, baseURL, tid, []int{before.index}, infohash)
		cancel()
	}
}

func switchFailure(ctx context.Context, sess *session, dir int, cause error) error {
	switch {
	case ctx.Err() != nil:
		return errs.Wrap(errs.CategoryTorrent, opSwitch, "切换"+switchWord(dir)+"已取消", "", cause)
	case sess.ctx.Err() != nil || sess.isClosed():
		return errSwitchStopped(dir, cause)
	}
	return errs.Wrap(errs.CategoryTorrent, opSwitch,
		switchWord(dir)+"缓冲太慢，分享者太少", "可以重试，或者回到网页上换一条分享者更多的资源", cause)
}

func errSwitchStopped(dir int, cause error) error {
	return errs.Wrap(errs.CategoryTorrent, opSwitch,
		"种子已经停了，没法切到"+switchWord(dir), "回到网页上重新播放这一集", cause)
}

func containerTailBytes(name string, size int64) int64 {
	if size <= tailPrefetchMinSize {
		return 0
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".m4v", ".mov":
		return tailPrefetchBytes
	case ".mkv":
		return mkvTailBytes
	default:
		return 0
	}
}

func switchWord(dir int) string {
	if dir < 0 {
		return "上一集"
	}
	return "下一集"
}

const (
	slowStreamRate            = 1 << 20
	minSlowStreamCacheSeconds = 3
	maxSlowStreamCacheSeconds = 4
	episodeEstimateSeconds    = 24 * 60
	headroomNum               = 5
	headroomDen               = 4
	deficitNum                = 3
	deficitDen                = 4
)

// FileCacheWaitSeconds 用准备阶段的下载速率选择 mpv 的连续缓存时长。
// 返回的是媒体时长。吞吐已明显高于估算码率时返回 0 沿用 mpv 默认值。
func (s *session) FileCacheWaitSeconds(index int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.hasTorrent || s.index != index || s.progress >= 1 || s.downRate <= 0 || s.downRate >= slowStreamRate {
		return 0
	}
	if s.fileSize <= 0 {
		return minSlowStreamCacheSeconds
	}

	estBitrate := max(int64(1), s.fileSize/episodeEstimateSeconds)
	if s.downRate*headroomDen >= estBitrate*headroomNum {
		return 0
	}
	if s.downRate*deficitDen < estBitrate*deficitNum {
		return minSlowStreamCacheSeconds
	}
	return maxSlowStreamCacheSeconds
}
