//go:build !ios

package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
)

// V2DownloadAdapter implements EngineAdapter against nagare-rqbit's /download scope.
// It works on both desktop (sidecar) and Android (in-process JNI loopback).
type V2DownloadAdapter struct {
	ensure   func(ctx context.Context) (baseURL string, client *rqbit.V2Client, err error)
	opPrefix string

	mutMu  sync.Mutex
	nextOp uint64
}

// NewV2DownloadAdapter constructs an EngineAdapter backed by a lazy ensure callback.
func NewV2DownloadAdapter(ensure func(ctx context.Context) (baseURL string, client *rqbit.V2Client, err error)) *V2DownloadAdapter {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return &V2DownloadAdapter{
		ensure:   ensure,
		opPrefix: hex.EncodeToString(b[:]),
	}
}

func (a *V2DownloadAdapter) opID(op string) string {
	a.nextOp++
	return "dl-" + a.opPrefix + "-" + op + "-" + strconv.FormatUint(a.nextOp, 10)
}

func (a *V2DownloadAdapter) decodeAddResult(raw json.RawMessage, requireID bool) (*EngineAddResult, error) {
	var wire struct {
		ID      *int `json:"id"`
		Details struct {
			ID       *int   `json:"id"`
			InfoHash string `json:"info_hash"`
			Name     string `json:"name"`
			Files    []struct {
				Name       string   `json:"name"`
				Components []string `json:"components"`
				Length     int64    `json:"length"`
			} `json:"files"`
		} `json:"details"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode v2 download add response: %w", err)
	}
	res := &EngineAddResult{
		InfoHash: strings.ToLower(wire.Details.InfoHash),
		Name:     wire.Details.Name,
		Files:    make([]EngineFile, 0, len(wire.Details.Files)),
	}
	switch {
	case wire.ID != nil:
		res.EngineID = *wire.ID
	case wire.Details.ID != nil:
		res.EngineID = *wire.Details.ID
	case requireID:
		return nil, fmt.Errorf("decode v2 download add response: missing torrent id")
	}
	if requireID && res.EngineID < 0 {
		return nil, fmt.Errorf("decode v2 download add response: invalid torrent id %d", res.EngineID)
	}
	for i, f := range wire.Details.Files {
		p := strings.ReplaceAll(f.Name, "\\", "/")
		if len(f.Components) > 0 {
			p = strings.Join(f.Components, "/")
		}
		res.Files = append(res.Files, EngineFile{
			Index:  i,
			Path:   p,
			Length: f.Length,
		})
	}
	return res, nil
}

func (a *V2DownloadAdapter) ListOnly(ctx context.Context, body []byte, isMagnet bool) (*EngineAddResult, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := c.AddTorrent(ctx, baseURL, rqbit.V2ScopeDownload, body, isMagnet, true, nil)
	if err != nil {
		return nil, err
	}
	return a.decodeAddResult(raw, false)
}

func (a *V2DownloadAdapter) Add(ctx context.Context, body []byte, isMagnet bool, onlyFiles []int, paused bool, jobID string) (*EngineAddResult, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := c.AddDownloadTorrent(ctx, baseURL, body, isMagnet, false, onlyFiles, jobID)
	if err != nil {
		return nil, err
	}
	res, err := a.decodeAddResult(raw, true)
	if err != nil {
		return nil, err
	}
	if paused {
		if err := a.Pause(ctx, res.EngineID, res.InfoHash, 1); err != nil {
			_ = a.Forget(context.WithoutCancel(ctx), res.EngineID, res.InfoHash, 1)
			return nil, err
		}
		res.Paused = true
	}
	return res, nil
}

func (a *V2DownloadAdapter) Pause(ctx context.Context, engineID int, expectedHash string, gen uint64) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return err
	}
	err = c.Pause(ctx, baseURL, rqbit.V2ScopeDownload, engineID, rqbit.V2MutationMeta{
		ExpectedHash: strings.ToLower(expectedHash),
		Generation:   gen,
		OpID:         a.opID("pause"),
	})
	if err != nil {
		var statusErr *rqbit.V2APIStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == 400 {
			if st, exists, stErr := a.Stats(ctx, engineID); stErr == nil && exists && st.EngineState == "paused" {
				return nil
			}
		}
		return err
	}
	return nil
}

func (a *V2DownloadAdapter) Start(ctx context.Context, engineID int, expectedHash string, gen uint64) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return err
	}
	err = c.Start(ctx, baseURL, rqbit.V2ScopeDownload, engineID, rqbit.V2MutationMeta{
		ExpectedHash: strings.ToLower(expectedHash),
		Generation:   gen,
		OpID:         a.opID("start"),
	})
	if err != nil {
		var statusErr *rqbit.V2APIStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == 400 {
			if st, exists, stErr := a.Stats(ctx, engineID); stErr == nil && exists &&
				(st.EngineState == "live" || st.EngineState == "initializing") {
				return nil
			}
		}
		return err
	}
	return nil
}

func (a *V2DownloadAdapter) UpdateOnlyFiles(ctx context.Context, engineID int, onlyFiles []int, expectedHash string, gen uint64) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return err
	}
	return c.UpdateOnlyFiles(ctx, baseURL, rqbit.V2ScopeDownload, engineID, onlyFiles, rqbit.V2MutationMeta{
		ExpectedHash: strings.ToLower(expectedHash),
		Generation:   gen,
		OpID:         a.opID("onlyfiles"),
	})
}

func (a *V2DownloadAdapter) Forget(ctx context.Context, engineID int, expectedHash string, gen uint64) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return err
	}
	return c.ForgetDownload(ctx, baseURL, engineID, rqbit.V2MutationMeta{
		ExpectedHash: strings.ToLower(expectedHash),
		Generation:   gen,
		OpID:         a.opID("forget"),
	})
}

// ForgetPersisted removes persisted download entries matching infohash even when not loaded in memory.
func (a *V2DownloadAdapter) ForgetPersisted(ctx context.Context, infohash string, gen uint64) error {
	a.mutMu.Lock()
	defer a.mutMu.Unlock()
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return err
	}
	h := strings.ToLower(strings.TrimSpace(infohash))
	return c.ForgetDownloadByHash(ctx, baseURL, h, rqbit.V2MutationMeta{
		ExpectedHash: h,
		Generation:   gen,
		OpID:         a.opID("forget-persisted"),
	})
}

func (a *V2DownloadAdapter) Exists(ctx context.Context, infohash string) (int, bool, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return 0, false, err
	}
	raw, err := c.ListTorrents(ctx, baseURL, rqbit.V2ScopeDownload)
	if err != nil {
		return 0, false, err
	}
	var list struct {
		Torrents []struct {
			ID       int    `json:"id"`
			InfoHash string `json:"info_hash"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return 0, false, fmt.Errorf("decode v2 download list: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(infohash))
	for _, t := range list.Torrents {
		if strings.ToLower(t.InfoHash) == want {
			return t.ID, true, nil
		}
	}
	return 0, false, nil
}

// ListInfoHashes returns lowercase infohashes currently registered in /download.
func (a *V2DownloadAdapter) ListInfoHashes(ctx context.Context) ([]string, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := c.ListTorrents(ctx, baseURL, rqbit.V2ScopeDownload)
	if err != nil {
		return nil, err
	}
	var list struct {
		Torrents []struct {
			InfoHash string `json:"info_hash"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decode v2 download list: %w", err)
	}
	hashes := make([]string, 0, len(list.Torrents))
	for _, t := range list.Torrents {
		if h := strings.ToLower(strings.TrimSpace(t.InfoHash)); h != "" {
			hashes = append(hashes, h)
		}
	}
	return hashes, nil
}

// BuildReconcilePermits constructs the /admin/download/reconcile permit list
// shared by desktop and Android boot paths. Active downloads/checks and seeding
// done jobs are permitted with wanted="run"; other non-done, non-removing jobs
// are permitted with wanted="pause".
func BuildReconcilePermits(jobs []Job, legacyHashes map[string]struct{}) []rqbit.V2ReconcilePermit {
	permits := make([]rqbit.V2ReconcilePermit, 0, len(jobs))
	for _, j := range jobs {
		if j.Phase == PhaseRemoving {
			continue
		}
		if j.Phase == PhaseDone && !j.Seeding {
			continue
		}
		ih := strings.ToLower(strings.TrimSpace(j.InfoHash))
		if ih == "" {
			continue
		}
		if _, dup := legacyHashes[ih]; dup {
			continue
		}
		wanted := WantedPause
		if j.Wanted == WantedRun && (j.Phase == PhaseDownloading || j.Phase == PhaseChecking || (j.Phase == PhaseDone && j.Seeding)) {
			wanted = WantedRun
		}
		permits = append(permits, rqbit.V2ReconcilePermit{
			JobID:      j.ID,
			InfoHash:   ih,
			Generation: j.Generation,
			Wanted:     wanted,
		})
	}
	return permits
}

// DirtyBoot reports whether the underlying nagare-rqbit download scope is in dirty-boot mode.
func (a *V2DownloadAdapter) DirtyBoot(ctx context.Context) (bool, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return false, err
	}
	health, err := c.Health(ctx, baseURL)
	if err != nil {
		return false, err
	}
	return health.Recovery.DirtyBoot, nil
}

func mbpsToBps(mbps float64) int64 {
	if mbps <= 0 || math.IsNaN(mbps) || math.IsInf(mbps, 0) {
		return 0
	}
	// rqbit serializes MiB/s under "mbps"; convert to bytes/sec (* 1,048,576).
	bps := mbps * 1024 * 1024
	if bps > float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(bps)
}

func (a *V2DownloadAdapter) Stats(ctx context.Context, engineID int) (LiveProgress, bool, error) {
	baseURL, c, err := a.ensure(ctx)
	if err != nil {
		return LiveProgress{}, false, err
	}
	raw, err := c.TorrentStats(ctx, baseURL, rqbit.V2ScopeDownload, engineID)
	if err != nil {
		var statusErr *rqbit.V2APIStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == 404 {
			return LiveProgress{}, false, nil
		}
		return LiveProgress{}, false, err
	}
	var st struct {
		State         string  `json:"state"`
		ProgressBytes uint64  `json:"progress_bytes"`
		TotalBytes    uint64  `json:"total_bytes"`
		UploadedBytes uint64  `json:"uploaded_bytes"`
		Finished      bool    `json:"finished"`
		Error         *string `json:"error"`
		Live          *struct {
			DownloadSpeed struct {
				Mbps float64 `json:"mbps"`
			} `json:"download_speed"`
			UploadSpeed struct {
				Mbps float64 `json:"mbps"`
			} `json:"upload_speed"`
			Snapshot struct {
				PeerStats struct {
					Live        uint32 `json:"live"`
					LiveSeeders uint32 `json:"live_seeders"`
					Connecting  uint32 `json:"connecting"`
					Queued      uint32 `json:"queued"`
				} `json:"peer_stats"`
			} `json:"snapshot"`
		} `json:"live"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return LiveProgress{}, false, fmt.Errorf("decode v2 download stats: %w", err)
	}
	clampInt64 := func(v uint64) int64 {
		if v > math.MaxInt64 {
			return math.MaxInt64
		}
		return int64(v)
	}
	lp := LiveProgress{
		EngineState:   strings.ToLower(strings.TrimSpace(st.State)),
		BytesDone:     clampInt64(st.ProgressBytes),
		TotalBytes:    clampInt64(st.TotalBytes),
		UploadedBytes: clampInt64(st.UploadedBytes),
		Finished:      st.Finished,
	}
	if st.Error != nil {
		lp.Error = c.SanitizeText(*st.Error)
	}
	if st.Live != nil {
		lp.Peers = int(st.Live.Snapshot.PeerStats.Live)
		lp.Seeders = int(st.Live.Snapshot.PeerStats.LiveSeeders)
		lp.ConnectingPeers = int(st.Live.Snapshot.PeerStats.Connecting)
		lp.QueuedPeers = int(st.Live.Snapshot.PeerStats.Queued)
		lp.DownRate = mbpsToBps(st.Live.DownloadSpeed.Mbps)
		lp.UpRate = mbpsToBps(st.Live.UploadSpeed.Mbps)
	}
	return lp, true, nil
}
