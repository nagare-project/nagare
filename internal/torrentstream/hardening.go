package torrentstream

import (
	"runtime"
	"strings"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/iplist"
	"golang.org/x/time/rate"
)

const (
	nagareBep20Prefix = "-NG0100-"
	nagareUpnpID      = "Nagare"
	defaultVersion    = "dev"

	androidEstablishedConns   = 50
	androidHalfOpenConns      = 25
	androidTotalHalfOpenConns = 50
	androidDialRateLimit      = rate.Limit(15)
	androidDialRateBurst      = 30
	androidMaxUnverifiedBytes = 64 << 20

	desktopEstablishedConns   = 80
	desktopHalfOpenConns      = 40
	desktopTotalHalfOpenConns = 80
)

// isAndroidRuntime reports whether the runtime target is Android.
// Overridable in tests so mobile throttling can be verified on desktop hosts.
var isAndroidRuntime = func() bool {
	return runtime.GOOS == "android"
}

type hardeningOptions struct {
	Version                string
	Seeding                bool
	PreserveDownloadLimits bool
	IPBlocklist            iplist.Ranger
	PeerFilter             *PeerFilter
}

func normalizeClientVersion(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		return defaultVersion
	}
	return v
}

// applyTorrentHardening sets Nagare client identity, reciprocity, runtime
// connection limits, IP blocklist, and peer filter hooks on tc.
func applyTorrentHardening(tc *torrent.ClientConfig, opts hardeningOptions) {
	if tc == nil {
		return
	}
	ver := normalizeClientVersion(opts.Version)
	tc.Bep20 = nagareBep20Prefix
	tc.ExtendedHandshakeClientVersion = "Nagare " + ver
	tc.UpnpID = nagareUpnpID
	tc.Seed = opts.Seeding
	tc.NoUpload = false

	if isAndroidRuntime() {
		tc.EstablishedConnsPerTorrent = androidEstablishedConns
		tc.HalfOpenConnsPerTorrent = androidHalfOpenConns
		tc.TotalHalfOpenConns = androidTotalHalfOpenConns
		tc.DialRateLimiter = rate.NewLimiter(androidDialRateLimit, androidDialRateBurst)
		tc.MaxUnverifiedBytes = androidMaxUnverifiedBytes
	} else if !opts.PreserveDownloadLimits {
		tc.EstablishedConnsPerTorrent = desktopEstablishedConns
		tc.HalfOpenConnsPerTorrent = desktopHalfOpenConns
		tc.TotalHalfOpenConns = desktopTotalHalfOpenConns
		tc.MaxUnverifiedBytes = maxUnverifiedBytes
	}

	if opts.IPBlocklist != nil {
		tc.IPBlocklist = opts.IPBlocklist
	}
	if opts.PeerFilter != nil {
		opts.PeerFilter.install(tc)
	}
}
