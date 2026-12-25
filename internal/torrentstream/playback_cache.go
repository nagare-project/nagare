package torrentstream

import (
	"log"
	"time"

	"github.com/anacrolix/torrent"
)

const (
	reserveSeconds    = 30
	lowReserveSeconds = 15
	minPlaybackBytes  = 512 << 10
	maxPlaybackBytes  = 32 << 20

	focusedEpisodeSeconds   = 24 * 60
	focusedDefaultCacheWait = 2
	focusedUnknownCacheWait = 4
	focusedCacheWaitScale   = 8
	focusedMaxCacheWait     = 5
)

type playbackSamples struct {
	last, logged, stalled time.Time
	bytes, rate           int64
	stalls                int
	prepareRate           int64
}

func (pm *priorityManager) recordPreparationRate(received int64, seconds float64) {
	if received <= 0 || seconds < minSampleSeconds {
		return
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if !pm.closed && pm.gateOpenedAt.IsZero() {
		pm.samples.prepareRate = int64(float64(received) / seconds)
	}
}

// focusedCacheWait 以单集时长估算码率，并按准备阶段的有效下载速率控制缓存门槛。
// mpv 在起播和恢复时共用此门槛，速率越低，每次要求攒的内容越少。
func focusedCacheWait(length, rate int64) int {
	if length <= 0 {
		return 0
	}
	if rate <= 0 {
		return focusedUnknownCacheWait
	}
	bitrate := float64(length) / focusedEpisodeSeconds
	ratio := float64(rate) / bitrate
	if ratio >= 2 {
		return focusedDefaultCacheWait
	}
	return min(max(int(focusedCacheWaitScale*ratio), focusedDefaultCacheWait), focusedMaxCacheWait)
}

func playbackBudget(bitrate, rate int64, cached float64) int64 {
	if bitrate <= 0 {
		return nextBytes
	}
	seconds := int64(4)
	if cached >= reserveSeconds {
		seconds = reserveSeconds
	} else if rate < bitrate {
		seconds = 2
	}
	return min(max(seconds*bitrate, minPlaybackBytes), maxPlaybackBytes)
}

func (w *windowBuilder) addPlaybackWindow() {
	in := w.in
	budget := in.budget
	if budget <= 0 {
		budget = nextBytes
	}
	for _, reader := range in.readers {
		if reader.end > 0 {
			if in.allowBackground {
				w.addReader(reader)
			}
			continue
		}
		if reader.pos >= in.fileLength {
			continue
		}
		pos := clampOffset(reader.pos, in.fileLength)
		current := in.pieceAt(pos)
		w.raise(current, torrent.PiecePriorityNow)
		if in.parallelNext {
			w.raise(current+1, torrent.PiecePriorityReadahead)
		}
		w.raiseBytes(pos, pos+min(budget, in.fileLength-pos), torrent.PiecePriorityReadahead)
	}
}

func (s *Source) MonitorsCache() bool {
	sess, ok := s.backend.(*session)
	return ok && sess.engine != nil && sess.engine.focused
}

func (s *Source) ObserveCache(duration, cache float64, buffering bool) {
	if !s.MonitorsCache() {
		return
	}
	sess := s.backend.(*session)
	sess.mu.Lock()
	if sess.closed || sess.index != s.index || sess.pm == nil || sess.file == nil || sess.tor == nil {
		sess.mu.Unlock()
		return
	}
	pm, tor, length := sess.pm, sess.tor, sess.file.Length()
	sess.mu.Unlock()
	var bitrate int64
	if duration >= 1 {
		bitrate = int64(float64(length) / duration)
	}
	pm.observeCache(bitrate, usefulBytesRead(tor), cache, buffering)
}

func (pm *priorityManager) observeCache(bitrate, received int64, cache float64, buffering bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.closed || pm.gateOpenedAt.IsZero() {
		return
	}
	now := pm.now()
	sample := &pm.samples
	if sample.last.IsZero() {
		sample.last, sample.bytes = now, received
	}
	if elapsed := now.Sub(sample.last); elapsed >= 2*time.Second {
		speed := int64(float64(max(0, received-sample.bytes)) / elapsed.Seconds())
		sample.rate = (sample.rate + speed) / 2
		sample.last, sample.bytes = now, received
	}
	if buffering && sample.stalled.IsZero() {
		sample.stalled = now
		sample.stalls++
		log.Printf("torrent: focused event=stall count=%d cached_s=%.2f", sample.stalls, cache)
	} else if !buffering && !sample.stalled.IsZero() {
		log.Printf("torrent: focused event=recovered count=%d wait_ms=%d cached_s=%.2f", sample.stalls, now.Sub(sample.stalled).Milliseconds(), cache)
		sample.stalled = time.Time{}
	}
	if buffering {
		cache = 0
	}
	budget := playbackBudget(bitrate, sample.rate, cache)
	allow := cache >= reserveSeconds || pm.base.allowBackground && cache >= lowReserveSeconds
	parallel := cache >= lowReserveSeconds || (cache >= 8 && bitrate > 0 && sample.rate >= bitrate)
	if !pm.base.probing && (budget != pm.base.budget || pm.base.allowBackground != allow || pm.base.parallelNext != parallel) {
		pm.base.parallelNext = parallel
		pm.base.budget, pm.base.allowBackground = budget, allow
		pm.apply()
	}
	if sample.logged.IsZero() || now.Sub(sample.logged) >= 5*time.Second {
		log.Printf("torrent: focused event=playback cached_s=%.2f useful_Bps=%d media_Bps=%d window_bytes=%d background=%t stalls=%d", cache, sample.rate, bitrate, budget, allow, sample.stalls)
		sample.logged = now
	}
}
