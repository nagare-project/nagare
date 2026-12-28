package transfer

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestStallMonitorExcludesNonActiveAndDetectsNoPeers(t *testing.T) {
	now := time.Now()
	m := NewStallMonitor()
	m.now = func() time.Time { return now }

	// Seed initial downloading sample.
	d := m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, BytesDone: 100})
	assert.Empty(t, d.ErrorCode)
	assert.False(t, d.Diagnosing)

	// 15s stall -> diagnosing (no error code yet).
	now = now.Add(15 * time.Second)
	d = m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, BytesDone: 100})
	assert.True(t, d.Diagnosing)
	assert.Empty(t, d.ErrorCode)

	// 20s stall with 0 peers -> ERR_NO_PEERS.
	now = now.Add(6 * time.Second)
	d = m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, BytesDone: 100})
	assert.Equal(t, ErrCodeNoPeers, d.ErrorCode)

	// Throttled pause / suspended / checking / committing reset the stall clock.
	d = m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, BytesDone: 100, ThrottledPaused: true})
	assert.Empty(t, d.ErrorCode)
	assert.False(t, d.Diagnosing)

	// Tracker error and disk full report immediately and reset stall clock.
	assert.Equal(t, ErrCodeTrackerUnreachable, m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, TrackerFailed: true}).ErrorCode)
	assert.Equal(t, ErrCodeDiskFull, m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, DiskFull: true}).ErrorCode)
	d = m.Observe(StallSample{JobID: "j1", Phase: PhaseDownloading, BytesDone: 100})
	assert.Empty(t, d.ErrorCode)
	assert.False(t, d.Diagnosing)
}

func TestActivePollerPreventsPileupAndBacksOff(t *testing.T) {
	now := time.Now()
	p := NewActivePoller()
	p.now = func() time.Time { return now }

	assert.True(t, p.TryAcquire("j1"))
	assert.False(t, p.TryAcquire("j1"), "overlapping poll must be rejected")

	p.Release("j1", nil)
	assert.False(t, p.TryAcquire("j1"), "must wait >=1s after success")
	now = now.Add(time.Second)
	assert.True(t, p.TryAcquire("j1"))

	p.Release("j1", errors.New("timeout"))
	now = now.Add(time.Second)
	assert.False(t, p.TryAcquire("j1"), "error must apply backoff >1s")
	now = now.Add(2 * time.Second)
	assert.True(t, p.TryAcquire("j1"))
}
