//go:build !android && !ios

package rqbit

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

func TestCacheWaitPolicy(t *testing.T) {
	const size = (512 << 10) * (24 * 60) // Estimated consumption is 512 KiB/s.
	const highBitrateSize = (1_024 << 10) * (24 * 60)
	tests := []struct {
		name     string
		size     int64
		rate     int64
		progress float64
		inactive bool
		closed   bool
		index    int
		want     int
	}{
		{name: "below 0.75x bitrate", size: 1_477_837_572, rate: 377 << 10, want: minSlowStreamCacheSeconds},
		{name: "just below 0.75x bitrate", size: size, rate: (384 << 10) - 1, want: minSlowStreamCacheSeconds},
		{name: "at 0.75x bitrate", size: size, rate: 384 << 10, want: maxSlowStreamCacheSeconds},
		{name: "near bitrate from below", size: size, rate: 500 << 10, want: maxSlowStreamCacheSeconds},
		{name: "at bitrate", size: size, rate: 512 << 10, want: maxSlowStreamCacheSeconds},
		{name: "near bitrate from above", size: size, rate: 525 << 10, want: maxSlowStreamCacheSeconds},
		{name: "just below 1.25x bitrate", size: size, rate: (640 << 10) - 1, want: maxSlowStreamCacheSeconds},
		{name: "at 1.25x bitrate", size: size, rate: 640 << 10, want: 0},
		{name: "ample headroom on 630MB episode", size: 630_994_808, rate: 700 << 10, want: 0},
		{name: "ample headroom on 433MB episode", size: 433_508_725, rate: 700 << 10, want: 0},
		{name: "barely transferring", size: math.MaxInt64, rate: 1, want: minSlowStreamCacheSeconds},
		{name: "just below fast cutoff with headroom", size: 1, rate: (1 << 20) - 1, want: 0},
		{name: "just below fast cutoff near bitrate", size: highBitrateSize, rate: (1 << 20) - 1, want: maxSlowStreamCacheSeconds},
		{name: "fast cutoff", size: highBitrateSize, rate: 1 << 20, want: 0},
		{name: "fast even for a large file", size: math.MaxInt64, rate: 2 << 20, want: 0},
		{name: "unknown rate", size: size},
		{name: "invalid rate", size: size, rate: -1},
		{name: "unknown size", rate: 512 << 10, want: minSlowStreamCacheSeconds},
		{name: "almost complete", size: size, rate: 512 << 10, progress: 0.999, want: maxSlowStreamCacheSeconds},
		{name: "complete", size: size, rate: 512 << 10, progress: 1},
		{name: "inactive", size: size, rate: 512 << 10, inactive: true},
		{name: "closed", size: size, rate: 512 << 10, closed: true},
		{name: "previous file", size: size, rate: 512 << 10, index: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &session{
				hasTorrent: !tt.inactive,
				closed:     tt.closed,
				downRate:   tt.rate,
				fileSize:   tt.size,
				progress:   tt.progress,
			}
			if got := s.FileCacheWaitSeconds(tt.index); got != tt.want {
				t.Errorf("FileCacheWaitSeconds(%d) = %d, want %d", tt.index, got, tt.want)
			}
		})
	}
}

func TestCacheWaitUsesRQBitDownloadSpeed(t *testing.T) {
	var polls atomic.Int32
	rateReported := make(chan struct{})
	gateBytes := bufferStartBytes
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/torrents/1/stats/v1":
			poll := polls.Add(1)
			var rate float64
			if poll > 1 {
				rate = 0.3681640625 // 377 KiB/s, serialized as MiB/s.
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := fmt.Fprintf(w, `{"state":"live","file_progress":[0],"live":{"download_speed":{"mbps":%g}}}`, rate); err != nil {
				t.Error(err)
			}
			if poll == 2 {
				close(rateReported)
			}
		case "/torrents/1/stream/0":
			// Hold the verified prefix until the first nonzero stats sample.
			select {
			case <-rateReported:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			if _, err := w.Write(make([]byte, gateBytes)); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	api := newAPIClient()
	t.Cleanup(api.closeIdle)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	s := &session{
		backend:    &Backend{api: api},
		ctx:        ctx,
		baseURL:    server.URL,
		torrentID:  1,
		hasTorrent: true,
		fileSize:   630_994_808,
		phase:      torrentstream.PhaseBuffering,
	}
	if err := s.waitBuffered(ctx, ctx); err != nil {
		t.Fatal(err)
	}
	var status torrentstream.Status
	s.fill(&status)
	if got, want := status.DownRate, int64(377<<10); got != want {
		t.Fatalf("downRate = %d B/s, want %d B/s", got, want)
	}
	if got := s.newSource().CacheWaitSeconds(); got != maxSlowStreamCacheSeconds {
		t.Errorf("CacheWaitSeconds() = %d, want %d", got, maxSlowStreamCacheSeconds)
	}
}
