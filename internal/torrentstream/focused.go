package torrentstream

import (
	"context"
	"errors"
	"log"
	"time"

	errs "github.com/nagare-project/nagare/internal/errors"
)

const (
	focusedGateBytes = 2 << 20
	probeTailBytes   = 256 << 10
	prepareLimit     = 50 * time.Second
	probeLimit       = 8 * time.Second
)

func gateSize(focused bool) int64 {
	if focused {
		return focusedGateBytes
	}
	return bufferStartBytes
}

func (pm *priorityManager) scheduleProbeEnd() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.closed || !pm.base.probing || pm.probeTimer != nil {
		return
	}
	pm.probeTimer = time.AfterFunc(probeLimit, func() { pm.finishProbe() })
}

func (pm *priorityManager) stopProbeLocked() {
	if pm.probeTimer != nil {
		pm.probeTimer.Stop()
		pm.probeTimer = nil
	}
}

func (pm *priorityManager) finishProbe() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.closed || !pm.base.probing {
		return
	}
	pm.stopProbeLocked()
	pm.base.probing = false
	pm.apply()
}

func (s *session) TraceFilePlayback(index int, advancing bool) {
	s.mu.Lock()
	if s.closed || s.index != index || !s.engine.focused {
		s.mu.Unlock()
		return
	}
	pm, file, started := s.pm, s.file, s.started
	s.mu.Unlock()
	event := "mpv_loaded"
	if advancing {
		event = "mpv_advancing"
		if pm != nil && file != nil {
			pm.finishProbe()
		}
	}
	log.Printf("torrent: focused event=%s index=%d elapsed_ms=%d", event, index, time.Since(started).Milliseconds())
}

// FileCacheWaitSeconds 返回当前 focused 文件在起播和重缓冲时共用的缓存门槛。
func (s *session) FileCacheWaitSeconds(index int) int {
	s.mu.Lock()
	if s.closed || s.engine == nil || !s.engine.focused || s.index != index || s.phase != PhaseReady || s.file == nil || s.pm == nil {
		s.mu.Unlock()
		return 0
	}
	file, pm, gen := s.file, s.pm, s.fileGen
	s.mu.Unlock()

	// BytesCompleted 会拿 client 锁，读取后复查文件是否在此期间被替换。
	length := file.Length()
	if length <= 0 || file.BytesCompleted() >= length {
		return 0
	}
	pm.mu.Lock()
	rate := pm.samples.prepareRate
	pm.mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.fileGen != gen || s.pm != pm || s.phase != PhaseReady {
		return 0
	}
	return focusedCacheWait(length, rate)
}

var errPrepareLimit = errors.New("torrent preparation deadline")

func preparationError(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), errPrepareLimit) {
		return errs.New(errs.CategoryTorrent, "torrentstream.buffer", "缓冲超时", "稍后重试，或换一条资源")
	}
	return errRequestCanceled(ctx.Err())
}

func (s *session) logFocusedBuffer() {
	s.mu.Lock()
	tor, file, started, index := s.tor, s.file, s.started, s.index
	s.mu.Unlock()
	if tor == nil || file == nil {
		return
	}
	info := tor.Info()
	if info == nil || info.PieceLength <= 0 {
		return
	}
	first := file.Offset() / info.PieceLength
	end := file.Offset() + min(file.Length(), focusedGateBytes)
	gap, missing := -1, int64(0)
	for idx := int(first); idx < file.EndPieceIndex() && int64(idx)*info.PieceLength < end; idx++ {
		if !tor.PieceState(idx).Complete {
			gap, missing = idx, tor.PieceBytesMissing(idx)
			break
		}
	}
	stats := tor.Stats()
	log.Printf("torrent: focused event=buffer elapsed_ms=%d index=%d piece_bytes=%d first_missing=%d missing_bytes=%d received=%d useful=%d peers=%d seeders=%d", time.Since(started).Milliseconds(), index, info.PieceLength, gap, missing, stats.BytesReadData.Int64(), stats.BytesReadUsefulData.Int64(), stats.ActivePeers, stats.ConnectedSeeders)
}
