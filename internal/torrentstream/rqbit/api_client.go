//go:build !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxAPIErrorBodyBytes = 8 * 1024
	maxJSONBodyBytes     = 16 << 20
)

type apiClient struct {
	controlClient *http.Client
	streamClient  *http.Client
}

func newAPIClient() *apiClient {
	// Dedicated streaming transport: DisableCompression=true ensures Content-Length
	// and byte offsets match Range requests; NO http.Client.Timeout so long playback
	// streams are bounded only by request context cancellation.
	streamTransport := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 45 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   16,
	}
	controlTransport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 55 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	return &apiClient{
		controlClient: &http.Client{Transport: controlTransport},
		streamClient:  &http.Client{Transport: streamTransport},
	}
}

func (c *apiClient) closeIdle() {
	c.controlClient.CloseIdleConnections()
	c.streamClient.CloseIdleConnections()
}

type torrentFileDetail struct {
	Name       string   `json:"name"`
	Components []string `json:"components"`
	Length     int64    `json:"length"`
	Included   bool     `json:"included"`
}

func (f torrentFileDetail) torrentPath() string {
	if len(f.Components) > 0 {
		return strings.Join(f.Components, "/")
	}
	return strings.ReplaceAll(f.Name, "\\", "/")
}

type torrentDetails struct {
	ID          *int                `json:"id"`
	InfoHash    string              `json:"info_hash"`
	Name        string              `json:"name"`
	TotalPieces uint32              `json:"total_pieces"`
	Files       []torrentFileDetail `json:"files"`
}

type addTorrentResponse struct {
	ID      *int           `json:"id"`
	Details torrentDetails `json:"details"`
}

type torrentStats struct {
	State         string     `json:"state"`
	FileProgress  []uint64   `json:"file_progress"`
	Error         *string    `json:"error"`
	ProgressBytes uint64     `json:"progress_bytes"`
	UploadedBytes uint64     `json:"uploaded_bytes"`
	TotalBytes    uint64     `json:"total_bytes"`
	Finished      bool       `json:"finished"`
	Live          *liveStats `json:"live"`
}

type liveStats struct {
	Snapshot      statsSnapshot `json:"snapshot"`
	DownloadSpeed speedStat     `json:"download_speed"`
	UploadSpeed   speedStat     `json:"upload_speed"`
}

type statsSnapshot struct {
	DownloadedAndCheckedBytes uint64             `json:"downloaded_and_checked_bytes"`
	FetchedBytes              uint64             `json:"fetched_bytes"`
	UploadedBytes             uint64             `json:"uploaded_bytes"`
	PeerStats                 aggregatePeerStats `json:"peer_stats"`
}

type aggregatePeerStats struct {
	Live        uint32 `json:"live"`
	LiveSeeders uint32 `json:"live_seeders"`
	Connecting  uint32 `json:"connecting"`
	Queued      uint32 `json:"queued"`
}

type speedStat struct {
	// rqbit serializes MiB/s under "mbps".
	Mbps float64 `json:"mbps"`
}

func (c *apiClient) ListTorrents(ctx context.Context, baseURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(baseURL, "/")+"/torrents", nil)
	if err != nil {
		return err
	}
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rqbit GET /torrents returned %d", resp.StatusCode)
	}
	return nil
}

type addTorrentOpts struct {
	IsURL     bool
	ListOnly  bool
	Overwrite bool
	OnlyFiles []int
}

func (c *apiClient) AddTorrent(ctx context.Context, baseURL string, body []byte, opts addTorrentOpts) (*addTorrentResponse, error) {
	q := url.Values{}
	if opts.Overwrite {
		q.Set("overwrite", "true")
	}
	if opts.ListOnly {
		q.Set("list_only", "true")
	}
	if opts.IsURL {
		q.Set("is_url", "true")
	} else {
		q.Set("is_url", "false")
	}
	if len(opts.OnlyFiles) > 0 {
		parts := make([]string, len(opts.OnlyFiles))
		for i, idx := range opts.OnlyFiles {
			parts[i] = strconv.Itoa(idx)
		}
		q.Set("only_files", strings.Join(parts, ","))
	}

	endpoint := strings.TrimSuffix(baseURL, "/") + "/torrents"
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if opts.IsURL {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		req.Header.Set("Content-Type", "application/x-bittorrent")
	}

	var out addTorrentResponse
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *apiClient) TorrentDetails(ctx context.Context, baseURL string, id int) (*torrentDetails, error) {
	endpoint := fmt.Sprintf("%s/torrents/%d", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	var out torrentDetails
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *apiClient) TorrentMetadata(ctx context.Context, baseURL string, id int) ([]byte, int, error) {
	endpoint := fmt.Sprintf("%s/torrents/%d/metadata", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		return nil, resp.StatusCode, fmt.Errorf("rqbit GET metadata returned %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBodyBytes))
	return data, resp.StatusCode, err
}

func (c *apiClient) TorrentStats(ctx context.Context, baseURL string, id int) (*torrentStats, error) {
	endpoint := fmt.Sprintf("%s/torrents/%d/stats/v1", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	var out torrentStats
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *apiClient) UpdateOnlyFiles(ctx context.Context, baseURL string, id int, onlyFiles []int) error {
	payload, err := json.Marshal(struct {
		OnlyFiles []int `json:"only_files"`
	}{OnlyFiles: onlyFiles})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/torrents/%d/update_only_files", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doJSON(req, nil)
}

func (c *apiClient) PauseTorrent(ctx context.Context, baseURL string, id int) error {
	endpoint := fmt.Sprintf("%s/torrents/%d/pause", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

func (c *apiClient) StartTorrent(ctx context.Context, baseURL string, id int) error {
	endpoint := fmt.Sprintf("%s/torrents/%d/start", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

func (c *apiClient) DeleteTorrent(ctx context.Context, baseURL string, id int) error {
	endpoint := fmt.Sprintf("%s/torrents/%d/delete", strings.TrimSuffix(baseURL, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

func (c *apiClient) OpenStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error) {
	return c.openStream(ctx, http.MethodGet, baseURL, id, fileIdx, rangeHeader, "auxiliary")
}

func (c *apiClient) OpenStartupStream(ctx context.Context, baseURL string, id, fileIdx int, rangeHeader string) (*http.Response, error) {
	return c.openStream(ctx, http.MethodGet, baseURL, id, fileIdx, rangeHeader, "startup")
}

func (c *apiClient) openStream(ctx context.Context, method, baseURL string, id, fileIdx int, rangeHeader, role string) (*http.Response, error) {
	endpoint := fmt.Sprintf("%s/torrents/%d/stream/%d", strings.TrimSuffix(baseURL, "/"), id, fileIdx)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	if method == http.MethodGet {
		req.Header.Set("X-Nagare-Stream-Role", role)
	}
	return c.streamClient.Do(req)
}

func (c *apiClient) doJSON(req *http.Request, dst any) error {
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		return &apiStatusError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	if dst == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIErrorBodyBytes))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxJSONBodyBytes)).Decode(dst)
}

type apiStatusError struct {
	StatusCode int
	Body       string
}

func (e *apiStatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("rqbit HTTP %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("rqbit HTTP %d", e.StatusCode)
}

func (c *apiClient) haves(ctx context.Context, baseURL string, id int) ([]byte, int64, error) {
	const maxBytes = 1 << 20
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/torrents/%d/haves", strings.TrimSuffix(baseURL, "/"), id), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("haves status %d", resp.StatusCode)
	}
	count, err := strconv.ParseInt(resp.Header.Get("X-Bitfield-Len"), 10, 64)
	if err != nil || count <= 0 || count > maxBytes*8 {
		return nil, 0, fmt.Errorf("invalid piece count")
	}
	size := (count + 7) / 8
	data, err := io.ReadAll(io.LimitReader(resp.Body, size+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(data)) != size {
		return nil, 0, fmt.Errorf("unexpected bitfield length %d for %d pieces", len(data), count)
	}
	return data, count, nil
}
