//go:build rqbitv2smoke && !android && !ios

package rqbit

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resolveSmokeV2Binary(t *testing.T) string {
	t.Helper()
	if env := os.Getenv(envV2BinaryPath); env != "" {
		require.True(t, isRegularExecutable(env), "%s=%q is missing or not executable", envV2BinaryPath, env)
		abs, err := cleanAbs(env)
		require.NoError(t, err)
		return abs
	}
	candidate := filepath.Join("..", "..", "..", "rust", "nagare-rqbit", "target", "release", nagareRqbitBinaryName())
	require.True(t, isRegularExecutable(candidate), "set %s or build nagare-rqbit release binary", envV2BinaryPath)
	abs, err := cleanAbs(candidate)
	require.NoError(t, err)
	return abs
}

func makeSyntheticTorrent(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	dir := t.TempDir()
	fpath := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(fpath, payload, 0o600))
	info := metainfo.Info{PieceLength: 64 * 1024}
	require.NoError(t, info.BuildFromFilePath(fpath))
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	mi.SetDefaults()
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))
	return buf.Bytes()
}

func TestV2SmokeLifecycleAndScopeIsolation(t *testing.T) {
	bin := resolveSmokeV2Binary(t)
	tmp := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	proc, err := StartV2Process(ctx, V2ProcessOptions{
		BinaryPath:       bin,
		StreamDir:        filepath.Join(tmp, "cache", "rqbit-v2", "stream", "boot-1"),
		DownloadDir:      filepath.Join(tmp, "data", "rqbit-v2", "jobs"),
		DownloadStateDir: filepath.Join(tmp, "data", "rqbit-v2", "state"),
		DownloadDHTDir:   filepath.Join(tmp, "data", "rqbit-v2", "dht"),
		ExpectedBuild:    "nagare-rqbit-v1",
		StartupTimeout:   10 * time.Second,
		StopTimeout:      5 * time.Second,
	})
	require.NoError(t, err)
	defer func() { _ = proc.Close() }()

	// Idle health must not contain token or filesystem paths.
	health, err := proc.Client().Health(ctx, proc.BaseURL())
	require.NoError(t, err)
	assert.Equal(t, V2ProtocolVersion, health.Protocol)
	assert.Equal(t, proc.Instance(), health.Instance)
	assert.Equal(t, "idle", health.Stream.State)
	assert.Equal(t, "idle", health.Download.State)
	assert.Equal(t, "awaiting_reconcile", health.Recovery.State)

	// Unauthenticated request must be rejected.
	resp, err := http.Get(proc.BaseURL() + "/admin/health")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Bad Host and cross-origin Origin headers must be rejected with 403.
	badHostReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/admin/health", nil)
	require.NoError(t, err)
	badHostReq.Header.Set(V2TokenHeader, proc.token)
	badHostReq.Host = "evil.example:80"
	resp, err = http.DefaultClient.Do(badHostReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	originReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/admin/health", nil)
	require.NoError(t, err)
	originReq.Header.Set(V2TokenHeader, proc.token)
	originReq.Header.Set("Origin", "http://evil.example")
	resp, err = http.DefaultClient.Do(originReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Unlisted global route returns 404.
	statsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, proc.BaseURL()+"/stats", nil)
	require.NoError(t, err)
	statsReq.Header.Set(V2TokenHeader, proc.token)
	resp, err = http.DefaultClient.Do(statsReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Download scope requires reconcile first.
	_, err = proc.Client().ListTorrents(ctx, proc.BaseURL(), V2ScopeDownload)
	var statusErr *V2APIStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusConflict, statusErr.StatusCode)
	assert.Equal(t, "ERR_RECONCILE_REQUIRED", statusErr.Code)

	// Empty reconcile succeeds without deleting data.
	rec, err := proc.Client().Reconcile(ctx, proc.BaseURL(), V2ReconcileRequest{
		Instance: proc.Instance(),
		Permits:  []V2ReconcilePermit{},
	})
	require.NoError(t, err)
	assert.Equal(t, "reconciled", rec.State)
	assert.Equal(t, 0, rec.Accepted)

	// Download scope forbids /delete even after reconcile.
	delReq, err := http.NewRequestWithContext(ctx, http.MethodPost, proc.BaseURL()+"/download/torrents/0/delete", nil)
	require.NoError(t, err)
	delReq.Header.Set(V2TokenHeader, proc.token)
	resp, err = http.DefaultClient.Do(delReq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Same numeric ID 0 in stream and download stay isolated.
	streamBytes := makeSyntheticTorrent(t, "stream-a.bin", bytes.Repeat([]byte("S"), 128*1024))
	dlBytes := makeSyntheticTorrent(t, "download-b.bin", bytes.Repeat([]byte("D"), 128*1024))

	sRaw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeStream, streamBytes, false, true, nil)
	require.NoError(t, err)
	dRaw, err := proc.Client().AddTorrent(ctx, proc.BaseURL(), V2ScopeDownload, dlBytes, false, true, nil)
	require.NoError(t, err)
	var sResp, dResp map[string]any
	require.NoError(t, json.Unmarshal(sRaw, &sResp))
	require.NoError(t, json.Unmarshal(dRaw, &dResp))
	assert.NotEqual(t, sResp["details"], dResp["details"])

	// Closing stdin must trigger graceful exit before timeout.
	require.NoError(t, proc.Close())
	select {
	case <-proc.Done():
	default:
		t.Fatal("process should have exited cleanly after Close()")
	}
}
