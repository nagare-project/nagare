//go:build !ios

package rqbit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

const (
	V2ProtocolVersion = 1

	V2ScopeStream   = "stream"
	V2ScopeDownload = "download"

	V2TokenHeader        = "X-Nagare-Token"
	V2InstanceHeader     = "X-Nagare-Instance"
	V2ExpectedHashHeader = "X-Nagare-Expected-Hash"
	V2GenerationHeader   = "X-Nagare-Generation"
	V2OpIDHeader         = "X-Nagare-Op-Id"
	V2JobIDHeader        = "X-Nagare-Job-Id"

	v2InstanceRandomBytes = 16
	v2TokenRandomBytes    = 32

	// V2MinRateLimitBPS enforces the minimum single-block rate limit (16 KiB/s).
	V2MinRateLimitBPS int64 = 16 * 1024
)

// V2StartupConfig is written as a single JSON line to nagare-rqbit stdin.
type V2StartupConfig struct {
	Protocol           int    `json:"protocol"`
	Instance           string `json:"instance"`
	Token              string `json:"token"`
	StreamDir          string `json:"stream_dir"`
	DownloadDir        string `json:"download_dir"`
	DownloadStateDir   string `json:"download_state_dir"`
	DownloadDHTDir     string `json:"download_dht_dir"`
	DownloadListenPort int    `json:"download_listen_port"`
	PortForwarding     bool   `json:"port_forwarding"`
	Build              string `json:"build,omitempty"`
	FDLimit            *int   `json:"fd_limit,omitempty"`
}

// V2Handshake is emitted as a single JSON line on nagare-rqbit stdout.
type V2Handshake struct {
	Protocol int    `json:"protocol"`
	Instance string `json:"instance"`
	Port     int    `json:"port"`
	Build    string `json:"build"`
}

// V2ScopeHealth reports the runtime status of a single isolated session.
type V2ScopeHealth struct {
	State        string `json:"state"`
	TorrentCount int    `json:"torrentCount"`
}

// V2RecoveryHealth reports whether the download scope has been reconciled.
type V2RecoveryHealth struct {
	State            string `json:"state"`
	DirtyBoot        bool   `json:"dirtyBoot"`
	QuarantinedCount int    `json:"quarantinedCount"`
}

// V2FDPoolHealth reports shared bounded file-descriptor pool utilization.
type V2FDPoolHealth struct {
	Cap  int `json:"cap"`
	Open int `json:"open"`
	Peak int `json:"peak"`
}

// V2HealthResponse is returned by GET /admin/health.
type V2HealthResponse struct {
	Protocol int              `json:"protocol"`
	Instance string           `json:"instance"`
	Build    string           `json:"build"`
	Stream   V2ScopeHealth    `json:"stream"`
	Download V2ScopeHealth    `json:"download"`
	Recovery V2RecoveryHealth `json:"recovery"`
	FDPool   V2FDPoolHealth   `json:"fdPool"`
}

// V2ReconcilePermit authorizes recovery state for one download job.
type V2ReconcilePermit struct {
	JobID      string `json:"jobId"`
	InfoHash   string `json:"infohash"`
	Generation uint64 `json:"generation"`
	Wanted     string `json:"wanted"`
}

// V2ReconcileRequest is sent to POST /admin/download/reconcile.
type V2ReconcileRequest struct {
	Instance string              `json:"instance"`
	Permits  []V2ReconcilePermit `json:"permits"`
}

// V2ReconcileResponse is returned by POST /admin/download/reconcile.
type V2ReconcileResponse struct {
	State    string `json:"state"`
	Accepted int    `json:"accepted"`
}

// V2RateLimitRequest configures download-scope bandwidth caps in bytes/sec.
// A nil field serializes as JSON null to remove that direction's limit.
type V2RateLimitRequest struct {
	DownloadBPS *int64 `json:"download_bps"`
	UploadBPS   *int64 `json:"upload_bps"`
}

// V2MutationMeta carries optional concurrency and idempotency guards for mutations.
type V2MutationMeta struct {
	ExpectedHash string
	Generation   uint64
	OpID         string
}

// NewV2Credentials generates an unpredictable instance ID and a 32-byte random hex token.
func NewV2Credentials() (instance, token string, err error) {
	var instBytes [v2InstanceRandomBytes]byte
	if _, err := rand.Read(instBytes[:]); err != nil {
		return "", "", fmt.Errorf("generate v2 instance id: %w", err)
	}
	var tokBytes [v2TokenRandomBytes]byte
	if _, err := rand.Read(tokBytes[:]); err != nil {
		return "", "", fmt.Errorf("generate v2 auth token: %w", err)
	}
	return hex.EncodeToString(instBytes[:]), hex.EncodeToString(tokBytes[:]), nil
}

var magnetRedactRe = regexp.MustCompile(`(?i)magnet(?::\?|%3a%3f)[^\s"'<>]+`)

// SanitizeV2Log strips the management token (case-insensitively) and raw magnet URIs from diagnostic text.
func SanitizeV2Log(raw, token string) string {
	out := raw
	if token != "" {
		out = strings.ReplaceAll(out, token, "[REDACTED]")
		if lower := strings.ToLower(token); lower != token {
			out = strings.ReplaceAll(out, lower, "[REDACTED]")
		}
		if upper := strings.ToUpper(token); upper != token {
			out = strings.ReplaceAll(out, upper, "[REDACTED]")
		}
	}
	out = magnetRedactRe.ReplaceAllString(out, "magnet:[REDACTED]")
	return out
}

func validateV2Scope(scope string) error {
	if scope != V2ScopeStream && scope != V2ScopeDownload {
		return fmt.Errorf("invalid nagare-rqbit scope %q", scope)
	}
	return nil
}
