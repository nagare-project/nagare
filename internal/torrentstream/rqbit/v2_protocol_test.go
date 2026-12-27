//go:build !ios

package rqbit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseBTMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want BTMode
	}{
		{"", BTModeLegacy},
		{"legacy", BTModeLegacy},
		{"LEGACY", BTModeLegacy},
		{" stream ", BTModeStream},
		{"dual", BTModeDual},
		{"unknown", BTModeLegacy},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, ParseBTMode(tc.in), "input=%q", tc.in)
	}
}

func TestNewV2CredentialsAndSanitizeLog(t *testing.T) {
	t.Parallel()
	inst1, tok1, err := NewV2Credentials()
	require.NoError(t, err)
	inst2, tok2, err := NewV2Credentials()
	require.NoError(t, err)

	assert.Len(t, tok1, 64, "token must be 32 random bytes hex-encoded")
	assert.Len(t, tok2, 64)
	assert.NotEqual(t, inst1, inst2)
	assert.NotEqual(t, tok1, tok2)

	raw := "failed with token=" + tok1 + " magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567 magnet%3A%3Fxt%3Durn%3Abtih%3Aabcdef"
	clean := SanitizeV2Log(raw, tok1)
	assert.NotContains(t, clean, tok1)
	assert.NotContains(t, clean, "magnet:?xt=")
	assert.NotContains(t, clean, "magnet%3A%3F")
	assert.Contains(t, clean, "[REDACTED]")
}

func TestV2ClientRejectsNonLoopbackAndRedirects(t *testing.T) {
	t.Parallel()
	c := NewV2Client("inst-1", "deadbeef")

	_, err := c.Health(context.Background(), "http://example.com:8080")
	require.Error(t, err)

	_, err = c.Health(context.Background(), "http://127.0.0.1:0/admin/health")
	require.Error(t, err)

	var seenToken string
	var seenPath string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get(V2TokenHeader)
		seenPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(V2HealthResponse{
			Protocol: V2ProtocolVersion,
			Instance: "inst-1",
			Build:    "nagare-rqbit-v1",
			Stream:   V2ScopeHealth{State: "idle"},
			Download: V2ScopeHealth{State: "idle"},
			Recovery: V2RecoveryHealth{State: "awaiting_reconcile"},
		})
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/admin/health", http.StatusFound)
	}))
	defer redirector.Close()

	_, err = c.Health(context.Background(), redirector.URL)
	require.Error(t, err, "v2 client must refuse redirects")
	assert.Empty(t, seenToken, "token must never be forwarded across redirect")

	h, err := c.Health(context.Background(), target.URL)
	require.NoError(t, err)
	assert.Equal(t, "/admin/health", seenPath)
	assert.Equal(t, "deadbeef", seenToken)
	assert.Equal(t, V2ProtocolVersion, h.Protocol)
	assert.Equal(t, "idle", h.Stream.State)
}

func TestV2ClientMutationHeadersAndRateLimit(t *testing.T) {
	t.Parallel()
	var gotHeaders http.Header
	var gotPath string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewV2Client("inst-abc", "tok-xyz")
	err := c.Pause(context.Background(), srv.URL, V2ScopeDownload, 0, V2MutationMeta{
		ExpectedHash: "0123456789ABCDEF0123456789ABCDEF01234567",
		Generation:   3,
		OpID:         "op-1",
	})
	require.NoError(t, err)
	assert.Equal(t, "/download/torrents/0/pause", gotPath)
	assert.Equal(t, "tok-xyz", gotHeaders.Get(V2TokenHeader))
	assert.Equal(t, "inst-abc", gotHeaders.Get(V2InstanceHeader))
	assert.Equal(t, "0123456789abcdef0123456789abcdef01234567", gotHeaders.Get(V2ExpectedHashHeader))
	assert.Equal(t, "3", gotHeaders.Get(V2GenerationHeader))
	assert.Equal(t, "op-1", gotHeaders.Get(V2OpIDHeader))

	err = c.UpdateOnlyFiles(context.Background(), srv.URL, V2ScopeStream, 0, nil, V2MutationMeta{})
	require.Error(t, err, "empty only_files must be rejected client-side")

	dl := int64(512 * 1024)
	err = c.SetDownloadRateLimit(context.Background(), srv.URL, V2RateLimitRequest{
		DownloadBPS: &dl,
		UploadBPS:   nil,
	})
	require.NoError(t, err)
	assert.Equal(t, "/admin/download/ratelimit", gotPath)
	assert.Equal(t, float64(dl), gotBody["download_bps"])
	_, hasUp := gotBody["upload_bps"]
	assert.True(t, hasUp, "upload_bps must serialize explicit null to clear limit")
}

func TestV2ProcessHandshakeValidationAndEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper test runs on Unix")
	}
	t.Parallel()

	tmp := t.TempDir()
	writeScript := func(name, body string) string {
		p := filepath.Join(tmp, name)
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
		return p
	}

	// Bad protocol handshake must fail and never leak token.
	badProto := writeScript("bad-proto", `IFS= read -r line; echo '{"protocol":99,"instance":"x","port":12345,"build":"b"}'`)
	_, err := StartV2Process(context.Background(), V2ProcessOptions{
		BinaryPath:     badProto,
		StreamDir:      filepath.Join(tmp, "s"),
		DownloadDir:    filepath.Join(tmp, "d"),
		StartupTimeout: 3 * time.Second,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "protocol")

	// Immediate exit must surface sanitized stderr error without raw token hex.
	earlyExit := writeScript("early-exit", `IFS= read -r line; tok=$(printf '%s' "$line" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'); printf 'boom token=%s\n' "$tok" >&2; exit 2`)
	_, err = StartV2Process(context.Background(), V2ProcessOptions{
		BinaryPath:     earlyExit,
		StreamDir:      filepath.Join(tmp, "s2"),
		DownloadDir:    filepath.Join(tmp, "d2"),
		StartupTimeout: 3 * time.Second,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "[REDACTED]", "stderr token must be redacted")
	assert.NotRegexp(t, `[0-9a-f]{64}`, err.Error(), "raw 64-char hex token must not appear in error")
	assert.False(t, strings.Contains(err.Error(), "magnet:?"), "error must not leak magnet")

	// Bad instance mismatch must fail.
	badInst := writeScript("bad-inst", `IFS= read -r line; echo '{"protocol":1,"instance":"wrong","port":12345,"build":"b"}'`)
	_, err = StartV2Process(context.Background(), V2ProcessOptions{
		BinaryPath:     badInst,
		StreamDir:      filepath.Join(tmp, "s3"),
		DownloadDir:    filepath.Join(tmp, "d3"),
		StartupTimeout: 3 * time.Second,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "instance")
}
