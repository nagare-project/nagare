//go:build !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	v2MaxErrorBodyBytes = 8 * 1024
	v2MaxJSONBodyBytes  = 16 << 20
)

// V2APIStatusError represents a non-2xx HTTP response from nagare-rqbit.
type V2APIStatusError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *V2APIStatusError) Error() string {
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("nagare-rqbit HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("nagare-rqbit HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("nagare-rqbit HTTP %d", e.StatusCode)
}

// V2Client talks to a single nagare-rqbit instance over loopback HTTP.
// Control and streaming paths use separate transports, with proxies and redirects disabled.
type V2Client struct {
	instance      string
	token         string
	expectedPort  int
	controlClient *http.Client
	streamClient  *http.Client
}

// BindPort locks this client to the single loopback port confirmed during handshake.
func (c *V2Client) BindPort(port int) error {
	if port <= 0 || port > 65535 {
		return fmt.Errorf("invalid nagare-rqbit port %d", port)
	}
	c.expectedPort = port
	return nil
}

// SanitizeText redacts this client's management token and raw magnet URIs from diagnostic text.
func (c *V2Client) SanitizeText(raw string) string {
	return SanitizeV2Log(raw, c.token)
}

// NewV2Client constructs an authenticated loopback client for one runtime instance.
func NewV2Client(instance, token string) *V2Client {
	noRedirect := func(_ *http.Request, _ []*http.Request) error {
		return errors.New("nagare-rqbit client refuses redirects")
	}
	controlTransport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	streamTransport := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 45 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   16,
	}
	return &V2Client{
		instance: instance,
		token:    token,
		controlClient: &http.Client{
			Transport:     controlTransport,
			Timeout:       55 * time.Second,
			CheckRedirect: noRedirect,
		},
		streamClient: &http.Client{
			Transport:     streamTransport,
			CheckRedirect: noRedirect,
		},
	}
}

// Instance returns the instance identifier associated with this client.
func (c *V2Client) Instance() string { return c.instance }

// CloseIdle closes idle connections on both transports.
func (c *V2Client) CloseIdle() {
	c.controlClient.CloseIdleConnections()
	c.streamClient.CloseIdleConnections()
}

func validateV2LoopbackBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid nagare-rqbit base URL: %w", err)
	}
	if u.Scheme != "http" {
		return nil, fmt.Errorf("nagare-rqbit requires http scheme, got %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("nagare-rqbit base URL must not contain userinfo")
	}
	host := u.Hostname()
	portStr := u.Port()
	if portStr == "" {
		return nil, errors.New("nagare-rqbit base URL missing explicit port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid nagare-rqbit port %q", portStr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
		return nil, fmt.Errorf("nagare-rqbit base URL must bind 127.0.0.1, got %q", host)
	}
	return &url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
	}, nil
}

func (c *V2Client) newRequest(ctx context.Context, method, baseURL, path string, query url.Values, body io.Reader, meta *V2MutationMeta) (*http.Request, error) {
	base, err := validateV2LoopbackBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if c.expectedPort > 0 {
		p, _ := strconv.Atoi(base.Port())
		if p != c.expectedPort {
			return nil, fmt.Errorf("nagare-rqbit base URL port %d does not match bound port %d", p, c.expectedPort)
		}
	}
	base.Path = path
	if len(query) > 0 {
		base.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, base.String(), body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set(V2TokenHeader, c.token)
	}
	if meta != nil {
		if c.instance != "" {
			req.Header.Set(V2InstanceHeader, c.instance)
		}
		if h := strings.ToLower(strings.TrimSpace(meta.ExpectedHash)); h != "" {
			req.Header.Set(V2ExpectedHashHeader, h)
		}
		if meta.Generation > 0 {
			req.Header.Set(V2GenerationHeader, strconv.FormatUint(meta.Generation, 10))
		}
		if op := strings.TrimSpace(meta.OpID); op != "" {
			req.Header.Set(V2OpIDHeader, op)
		}
	}
	return req, nil
}

func (c *V2Client) wrapNetErr(err error) error {
	msg := SanitizeV2Log(err.Error(), c.token)
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", msg, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", msg, context.DeadlineExceeded)
	default:
		return errors.New(msg)
	}
}

func (c *V2Client) doJSON(req *http.Request, dst any) error {
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return c.wrapNetErr(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, v2MaxErrorBodyBytes))
		var payload struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &payload) == nil && (payload.Code != "" || payload.Error != "") {
			return &V2APIStatusError{
				StatusCode: resp.StatusCode,
				Code:       SanitizeV2Log(payload.Code, c.token),
				Message:    SanitizeV2Log(payload.Error, c.token),
			}
		}
		return &V2APIStatusError{
			StatusCode: resp.StatusCode,
			Message:    SanitizeV2Log(strings.TrimSpace(string(raw)), c.token),
		}
	}
	if dst == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, v2MaxErrorBodyBytes))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, v2MaxJSONBodyBytes)).Decode(dst); err != nil {
		return c.wrapNetErr(err)
	}
	return nil
}

// Health calls GET /admin/health.
func (c *V2Client) Health(ctx context.Context, baseURL string) (*V2HealthResponse, error) {
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, "/admin/health", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var out V2HealthResponse
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Reconcile calls POST /admin/download/reconcile.
func (c *V2Client) Reconcile(ctx context.Context, baseURL string, body V2ReconcileRequest) (*V2ReconcileResponse, error) {
	if body.Instance == "" {
		body.Instance = c.instance
	}
	if body.Permits == nil {
		body.Permits = []V2ReconcilePermit{}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, "/admin/download/reconcile", nil, bytes.NewReader(raw), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	var out V2ReconcileResponse
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetDownloadRateLimit calls POST /admin/download/ratelimit.
func (c *V2Client) SetDownloadRateLimit(ctx context.Context, baseURL string, body V2RateLimitRequest) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, "/admin/download/ratelimit", nil, bytes.NewReader(raw), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doJSON(req, nil)
}

// ListTorrents calls GET /{scope}/torrents and returns the decoded JSON payload.
func (c *V2Client) ListTorrents(ctx context.Context, baseURL, scope string) (json.RawMessage, error) {
	if err := validateV2Scope(scope); err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, "/"+scope+"/torrents", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// AddTorrent calls POST /{scope}/torrents with a magnet or raw torrent file bytes.
func (c *V2Client) AddTorrent(ctx context.Context, baseURL, scope string, body []byte, isMagnet bool, listOnly bool, onlyFiles []int) (json.RawMessage, error) {
	return c.addTorrentWithJob(ctx, baseURL, scope, body, isMagnet, listOnly, onlyFiles, "")
}

// AddDownloadTorrent calls POST /download/torrents and attaches X-Nagare-Job-Id so the
// runtime places the payload under <download_dir>/<jobID>/payload.
func (c *V2Client) AddDownloadTorrent(ctx context.Context, baseURL string, body []byte, isMagnet bool, listOnly bool, onlyFiles []int, jobID string) (json.RawMessage, error) {
	if !listOnly && strings.TrimSpace(jobID) == "" {
		return nil, errors.New("jobID is required for non-list_only download add")
	}
	return c.addTorrentWithJob(ctx, baseURL, V2ScopeDownload, body, isMagnet, listOnly, onlyFiles, jobID)
}

func (c *V2Client) addTorrentWithJob(ctx context.Context, baseURL, scope string, body []byte, isMagnet bool, listOnly bool, onlyFiles []int, jobID string) (json.RawMessage, error) {
	if err := validateV2Scope(scope); err != nil {
		return nil, err
	}
	q := url.Values{}
	if isMagnet {
		q.Set("is_url", "true")
	} else {
		q.Set("is_url", "false")
	}
	if listOnly {
		q.Set("list_only", "true")
	}
	if len(onlyFiles) > 0 {
		parts := make([]string, len(onlyFiles))
		for i, idx := range onlyFiles {
			parts[i] = strconv.Itoa(idx)
		}
		q.Set("only_files", strings.Join(parts, ","))
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, "/"+scope+"/torrents", q, bytes.NewReader(body), nil)
	if err != nil {
		return nil, err
	}
	if isMagnet {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		req.Header.Set("Content-Type", "application/x-bittorrent")
	}
	if jid := strings.TrimSpace(jobID); jid != "" && !listOnly {
		req.Header.Set(V2JobIDHeader, jid)
	}
	var out json.RawMessage
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// TorrentDetails calls GET /{scope}/torrents/{id}.
func (c *V2Client) TorrentDetails(ctx context.Context, baseURL, scope string, id int) (json.RawMessage, error) {
	if err := validateV2Scope(scope); err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, fmt.Sprintf("/%s/torrents/%d", scope, id), nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// TorrentMetadata calls GET /{scope}/torrents/{id}/metadata and returns raw bencode bytes.
func (c *V2Client) TorrentMetadata(ctx context.Context, baseURL, scope string, id int) ([]byte, int, error) {
	if err := validateV2Scope(scope); err != nil {
		return nil, 0, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, fmt.Sprintf("/%s/torrents/%d/metadata", scope, id), nil, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return nil, 0, c.wrapNetErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, v2MaxErrorBodyBytes))
		return nil, resp.StatusCode, fmt.Errorf("nagare-rqbit GET metadata returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, v2MaxJSONBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, c.wrapNetErr(err)
	}
	return data, resp.StatusCode, nil
}

// TorrentStats calls GET /{scope}/torrents/{id}/stats/v1.
func (c *V2Client) TorrentStats(ctx context.Context, baseURL, scope string, id int) (json.RawMessage, error) {
	if err := validateV2Scope(scope); err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, fmt.Sprintf("/%s/torrents/%d/stats/v1", scope, id), nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Haves calls GET /{scope}/torrents/{id}/haves and returns the raw bitfield and piece count.
func (c *V2Client) Haves(ctx context.Context, baseURL, scope string, id int) ([]byte, int64, error) {
	const maxBytes = 1 << 20
	if err := validateV2Scope(scope); err != nil {
		return nil, 0, err
	}
	if id < 0 {
		return nil, 0, fmt.Errorf("invalid torrent id %d", id)
	}
	req, err := c.newRequest(ctx, http.MethodGet, baseURL, fmt.Sprintf("/%s/torrents/%d/haves", scope, id), nil, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := c.controlClient.Do(req)
	if err != nil {
		return nil, 0, c.wrapNetErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, v2MaxErrorBodyBytes))
		return nil, 0, fmt.Errorf("nagare-rqbit haves status %d", resp.StatusCode)
	}
	count, err := strconv.ParseInt(resp.Header.Get("X-Bitfield-Len"), 10, 64)
	if err != nil || count <= 0 || count > maxBytes*8 {
		return nil, 0, errors.New("invalid piece count")
	}
	size := (count + 7) / 8
	data, err := io.ReadAll(io.LimitReader(resp.Body, size+1))
	if err != nil {
		return nil, 0, c.wrapNetErr(err)
	}
	if int64(len(data)) != size {
		return nil, 0, fmt.Errorf("unexpected bitfield length %d for %d pieces", len(data), count)
	}
	return data, count, nil
}

// Pause calls POST /{scope}/torrents/{id}/pause.
func (c *V2Client) Pause(ctx context.Context, baseURL, scope string, id int, meta V2MutationMeta) error {
	if err := validateV2Scope(scope); err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, fmt.Sprintf("/%s/torrents/%d/pause", scope, id), nil, nil, &meta)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

// Start calls POST /{scope}/torrents/{id}/start.
func (c *V2Client) Start(ctx context.Context, baseURL, scope string, id int, meta V2MutationMeta) error {
	if err := validateV2Scope(scope); err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, fmt.Sprintf("/%s/torrents/%d/start", scope, id), nil, nil, &meta)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

// UpdateOnlyFiles calls POST /{scope}/torrents/{id}/update_only_files.
func (c *V2Client) UpdateOnlyFiles(ctx context.Context, baseURL, scope string, id int, onlyFiles []int, meta V2MutationMeta) error {
	if err := validateV2Scope(scope); err != nil {
		return err
	}
	if len(onlyFiles) == 0 {
		return errors.New("only_files must not be empty")
	}
	seen := make(map[int]struct{}, len(onlyFiles))
	for _, idx := range onlyFiles {
		if idx < 0 {
			return fmt.Errorf("invalid file index %d", idx)
		}
		if _, dup := seen[idx]; dup {
			return fmt.Errorf("duplicate file index %d", idx)
		}
		seen[idx] = struct{}{}
	}
	raw, err := json.Marshal(struct {
		OnlyFiles []int `json:"only_files"`
	}{OnlyFiles: onlyFiles})
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, fmt.Sprintf("/%s/torrents/%d/update_only_files", scope, id), nil, bytes.NewReader(raw), &meta)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doJSON(req, nil)
}

// DeleteStream calls POST /stream/torrents/{id}/delete.
func (c *V2Client) DeleteStream(ctx context.Context, baseURL string, id int, meta V2MutationMeta) error {
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, fmt.Sprintf("/stream/torrents/%d/delete", id), nil, nil, &meta)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

// ForgetDownload calls POST /download/torrents/{id}/forget.
func (c *V2Client) ForgetDownload(ctx context.Context, baseURL string, id int, meta V2MutationMeta) error {
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, fmt.Sprintf("/download/torrents/%d/forget", id), nil, nil, &meta)
	if err != nil {
		return err
	}
	return c.doJSON(req, nil)
}

func isValidV2InfoHashHex(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

// ForgetDownloadByHash calls POST /download/torrents/{infohash}/forget to remove
// persisted download entries that may not be loaded in memory. HTTP 404 is treated
// as already absent (nil); 409, 5xx, and network errors are returned.
func (c *V2Client) ForgetDownloadByHash(ctx context.Context, baseURL, infohash string, meta V2MutationMeta) error {
	h := strings.ToLower(strings.TrimSpace(infohash))
	if !isValidV2InfoHashHex(h) {
		return fmt.Errorf("invalid infohash for forget")
	}
	req, err := c.newRequest(ctx, http.MethodPost, baseURL, "/download/torrents/"+h+"/forget", nil, nil, &meta)
	if err != nil {
		return err
	}
	if err := c.doJSON(req, nil); err != nil {
		var statusErr *V2APIStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
			return nil
		}
		return err
	}
	return nil
}

// OpenStream opens a GET or HEAD playback stream against /stream/torrents/{id}/stream/{fileID}.
func (c *V2Client) OpenStream(ctx context.Context, method, baseURL string, id, fileID int, rangeHeader, role string) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("unsupported stream method %q", method)
	}
	if id < 0 || fileID < 0 {
		return nil, fmt.Errorf("invalid stream target %d/%d", id, fileID)
	}
	if role != "" && role != "playback" && role != "startup" && role != "auxiliary" {
		return nil, fmt.Errorf("invalid stream role %q", role)
	}
	req, err := c.newRequest(ctx, method, baseURL, fmt.Sprintf("/stream/torrents/%d/stream/%d", id, fileID), nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	if role != "" && method == http.MethodGet {
		req.Header.Set("X-Nagare-Stream-Role", role)
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return nil, c.wrapNetErr(err)
	}
	return resp, nil
}
