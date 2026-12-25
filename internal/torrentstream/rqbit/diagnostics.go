//go:build !android && !ios

package rqbit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"sync/atomic"
	"time"
)

const headDiagnosticBytes = 6_000_000
const diagnosticInterval = 5 * time.Second

var playbackSequence atomic.Uint64

type playbackTrace struct {
	id      uint64
	started time.Time
}

func newPlaybackTrace() playbackTrace {
	return playbackTrace{id: playbackSequence.Add(1), started: time.Now()}
}

func (trace playbackTrace) event(name, format string, args ...any) {
	log.Printf("rqbit: play=%d elapsed_ms=%d event=%s %s",
		trace.id, time.Since(trace.started).Milliseconds(), name, fmt.Sprintf(format, args...))
}

func diagnosticResult(err error) string {
	var status *apiStatusError
	var network net.Error
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &status):
		return fmt.Sprintf("http_%d", status.StatusCode)
	case errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "short_read"
	default:
		return "error"
	}
}

type transferSample struct {
	at         time.Time
	fetched    int64
	checked    uint64
	connecting uint32
	queued     uint32
}

func (s *session) logBuffer(hp *headPrefetch, gate int64, result string) {
	hp.mu.Lock()
	head := hp.read
	hp.mu.Unlock()
	s.mu.Lock()
	sample := s.sample
	peers, seeders, rate := s.peers, s.seeders, s.downRate
	s.mu.Unlock()
	age := int64(-1)
	if !sample.at.IsZero() {
		age = time.Since(sample.at).Milliseconds()
	}
	state := "waiting_for_prefix"
	switch {
	case head >= gate:
		state = "ready"
	case head > 0:
		state = "partial_prefix"
	case sample.at.IsZero():
		state = "no_stats"
	case sample.fetched > 0:
		state = "waiting_for_first_piece"
	case peers == 0:
		state = "no_peers"
	default:
		state = "connected_no_data"
	}
	s.trace.event("buffer", "result=%s state=%s index=%d head_bytes=%d gate_bytes=%d stats_age_ms=%d fetched_bytes=%d checked_bytes=%d peers=%d seeders=%d connecting=%d queued=%d down_Bps=%d",
		result, state, hp.index, head, gate, age, sample.fetched, sample.checked, peers, seeders, sample.connecting, sample.queued, rate)
}

type headWindow struct {
	offset, size, piece int64
}

func (window headWindow) coverage(bits []byte) (gap, completed, prefix int64) {
	gap = -1
	end := window.offset + window.size
	for index := window.offset / window.piece; index <= (end-1)/window.piece; index++ {
		if bits[index/8]&(0x80>>(index%8)) == 0 {
			if gap < 0 {
				gap = index
			}
			continue
		}
		completed++
		if gap < 0 {
			prefix = min(end-index*window.piece, window.piece) + index*window.piece - window.offset
		}
	}
	return
}

func (s *session) watchHead(ctx context.Context, hp *headPrefetch) {
	s.mu.Lock()
	window := headWindow{piece: s.pieceLength, size: min(s.fileSize, headDiagnosticBytes)}
	baseURL, tid := s.baseURL, s.torrentID
	if s.prefetch != hp || window.piece <= 0 || window.size <= 0 || hp.index < 0 || hp.index >= len(s.entries) {
		s.mu.Unlock()
		return
	}
	for _, entry := range s.entries[:hp.index] {
		if entry.Size < 0 || entry.Size > math.MaxInt64-window.offset-window.size {
			s.mu.Unlock()
			return
		}
		window.offset += entry.Size
	}
	s.mu.Unlock()

	ticker := time.NewTicker(diagnosticInterval)
	defer ticker.Stop()
	var previous int64
	lastGap := int64(-1)
	var since time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		hp.mu.Lock()
		read := hp.read
		hp.mu.Unlock()
		if read != previous {
			previous, lastGap = read, -1
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, time.Second)
		bits, count, err := s.backend.api.haves(reqCtx, baseURL, tid)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil || (window.offset+window.size-1)/window.piece >= count {
			s.trace.event("haves", "index=%d result=unavailable", hp.index)
			continue
		}
		gap, completed, prefix := window.coverage(bits)
		if gap != lastGap {
			since, lastGap = time.Now(), gap
		}
		var age int64
		if gap >= 0 {
			age = time.Since(since).Milliseconds()
		}
		s.trace.event("haves", "index=%d piece_bytes=%d first_missing=%d gap_ms=%d complete_pieces=%d verified_prefix=%d head_bytes=%d", hp.index, window.piece, gap, age, completed, prefix, read)
	}
}

func (s *session) TraceFilePlayback(index int, advancing bool) {
	name := "mpv_loaded"
	if advancing {
		name = "mpv_advancing"
	}
	s.trace.event(name, "index=%d", index)
}
