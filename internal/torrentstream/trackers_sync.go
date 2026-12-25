package torrentstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/netproxy"
)

const (
	trackerFetchTimeout     = 15 * time.Second
	trackerCacheTTL         = 24 * time.Hour
	maxTrackerResponseBytes = 1 << 20
	trackerCacheFileName    = "best.json"
)

// defaultPublicTrackerListURL is the upstream public tracker list source.
// Overridable in tests.
var defaultPublicTrackerListURL = "https://raw.githubusercontent.com/XIU2/TrackersListCollection/master/best.txt"

var privatePasskeyPattern = regexp.MustCompile(`(?i)(?:[?&](?:passkey|authkey|torrent_pass|auth|token|secret|pid)=|announce\.php|/[0-9a-f]{24,}/announce)`)

type cachedTrackerList struct {
	URL       string    `json:"url"`
	FetchedAt time.Time `json:"fetchedAt"`
	Trackers  []string  `json:"trackers"`
}

// trackerSyncer refreshes public trackers asynchronously and maintains a 24h
// on-disk cache outside the torrent piece cache directory.
type trackerSyncer struct {
	ctx        context.Context
	cacheDir   string
	url        string
	httpClient *http.Client
	now        func() time.Time

	mu        sync.RWMutex
	trackers  []string
	fetchedAt time.Time
	fetching  bool
	wg        sync.WaitGroup
}

func newTrackerSyncer(ctx context.Context, cacheDir string) *trackerSyncer {
	if ctx == nil {
		ctx = context.Background()
	}
	s := &trackerSyncer{
		ctx:      ctx,
		cacheDir: strings.TrimSpace(cacheDir),
		url:      defaultPublicTrackerListURL,
		now:      time.Now,
	}
	s.loadFromDisk()
	return s
}

func (s *trackerSyncer) cachePath() string {
	if s.cacheDir == "" {
		return ""
	}
	return filepath.Join(s.cacheDir, trackerCacheFileName)
}

func (s *trackerSyncer) loadFromDisk() {
	path := s.cachePath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("torrent/trackers: 读取缓存失败，将回退内置列表：%v", err)
		}
		return
	}
	var payload cachedTrackerList
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("torrent/trackers: 缓存损坏，已重置：%v", err)
		_ = os.Remove(path)
		return
	}
	if payload.URL != "" && payload.URL != s.url {
		return
	}
	parsed := filterPublicTrackerLines(payload.Trackers)
	if len(parsed) == 0 {
		return
	}
	s.mu.Lock()
	s.trackers = parsed
	s.fetchedAt = payload.FetchedAt
	s.mu.Unlock()
}

func (s *trackerSyncer) saveToDisk(trackers []string, fetchedAt time.Time) error {
	path := s.cachePath()
	if path == "" {
		return nil
	}
	data, err := json.Marshal(cachedTrackerList{
		URL:       s.url,
		FetchedAt: fetchedAt,
		Trackers:  trackers,
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.cacheDir, dhtDirPerm); err != nil {
		return err
	}
	return writeFileAtomic(s.cacheDir, path, data, dhtFilePerm)
}

// Trackers returns cached/fetched public trackers or falls back to DefaultTrackers.
func (s *trackerSyncer) Trackers() []string {
	if s == nil {
		return append([]string(nil), DefaultTrackers...)
	}
	s.mu.RLock()
	list := s.trackers
	s.mu.RUnlock()
	if len(list) == 0 {
		return append([]string(nil), DefaultTrackers...)
	}
	return append([]string(nil), list...)
}

// EnsureFresh triggers a non-blocking background refresh when the cache is
// missing or older than 24h.
func (s *trackerSyncer) EnsureFresh() {
	if s == nil || s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	fresh := len(s.trackers) > 0 && !s.fetchedAt.IsZero() && s.now().Sub(s.fetchedAt) < trackerCacheTTL
	if fresh || s.fetching {
		s.mu.Unlock()
		return
	}
	s.fetching = true
	s.wg.Add(1)
	s.mu.Unlock()

	go s.refreshAsync()
}

func (s *trackerSyncer) Wait() {
	if s != nil {
		s.wg.Wait()
	}
}

func (s *trackerSyncer) refreshAsync() {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		s.fetching = false
		s.mu.Unlock()
	}()

	trackers, err := s.fetchOnce(s.ctx)
	if err != nil {
		if s.ctx.Err() == nil {
			log.Printf("torrent/trackers: 拉取公共 tracker 列表失败，回退内置列表：%v", err)
		}
		return
	}
	if len(trackers) == 0 {
		return
	}

	now := s.now()
	s.mu.Lock()
	s.trackers = trackers
	s.fetchedAt = now
	s.mu.Unlock()

	if err := s.saveToDisk(trackers, now); err != nil {
		log.Printf("torrent/trackers: 保存公共 tracker 缓存失败：%v", err)
	}
}

func (s *trackerSyncer) fetchOnce(ctx context.Context) ([]string, error) {
	client := s.httpClient
	if client == nil {
		rt := netproxy.NewSanitizingTransport()
		if closer, ok := rt.(interface{ CloseIdleConnections() }); ok {
			defer closer.CloseIdleConnections()
		}
		client = &http.Client{
			Timeout:   trackerFetchTimeout,
			Transport: rt,
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, trackerFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/plain")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTrackerResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxTrackerResponseBytes {
		return nil, fmt.Errorf("tracker list exceeds %d bytes", maxTrackerResponseBytes)
	}
	return parsePublicTrackerList(string(body)), nil
}

func parsePublicTrackerList(raw string) []string {
	lines := strings.Split(raw, "\n")
	candidates := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		candidates = append(candidates, trimmed)
	}
	return filterPublicTrackerLines(candidates)
}

func filterPublicTrackerLines(lines []string) []string {
	filtered := make([]string, 0, len(lines))
	for _, raw := range lines {
		addr := strings.TrimSpace(raw)
		if !isSafePublicTrackerURL(addr) {
			continue
		}
		filtered = append(filtered, addr)
	}
	kept, _ := NormalizeTrackers(filtered)
	return kept
}

func isSafePublicTrackerURL(raw string) bool {
	if raw == "" || !hasSupportedScheme(raw) {
		return false
	}
	if privatePasskeyPattern.MatchString(raw) {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "udp", "ws", "wss":
		return true
	default:
		return false
	}
}

// TrackerSyncer manages cached async refreshes of public trackers outside the
// torrent piece cache directory.
type TrackerSyncer struct {
	inner *trackerSyncer
}

// NewTrackerSyncer creates a public tracker syncer backed by cacheDir.
func NewTrackerSyncer(ctx context.Context, cacheDir string) *TrackerSyncer {
	return &TrackerSyncer{inner: newTrackerSyncer(ctx, cacheDir)}
}

// EnsureFresh triggers a non-blocking refresh when the cache is missing or stale.
func (t *TrackerSyncer) EnsureFresh() {
	if t != nil {
		t.inner.EnsureFresh()
	}
}

// Trackers returns cached/fetched public trackers or DefaultTrackers as fallback.
func (t *TrackerSyncer) Trackers() []string {
	if t == nil {
		return append([]string(nil), DefaultTrackers...)
	}
	return t.inner.Trackers()
}

// Wait blocks until any in-flight refresh goroutine exits.
func (t *TrackerSyncer) Wait() {
	if t != nil {
		t.inner.Wait()
	}
}
