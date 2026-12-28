//go:build !ios

package rqbit

import (
	"time"

	"github.com/nagare-project/nagare/internal/torrentstream"
)

// Options configures the rqbit sidecar / loopback torrent runtime.
type Options struct {
	torrentstream.Options

	// BinaryPath overrides automatic rqbit executable discovery when non-empty.
	BinaryPath string
	// ExeDir is the directory containing the Nagare executable (used for bundled lookup).
	ExeDir string
	// RuntimeDir stores the sidecar PID file; defaults to filepath.Dir(CacheDir) when empty.
	RuntimeDir string
	// ExtraArgs appends additional CLI arguments before "server start".
	ExtraArgs []string

	HealthTimeout  time.Duration
	StartupTimeout time.Duration

	// OnPlaybackActive is an optional lease hook notified when playback starts or stops.
	OnPlaybackActive func(active bool, gen uint64)
}
