package transfer

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitArbiterLeaseCapAndRestore(t *testing.T) {
	now := time.Now()
	var applied []RateLimitTarget
	arb := NewRateLimitArbiter(func(target RateLimitTarget) {
		applied = append(applied, target)
	})
	arb.isAndroid = false
	arb.now = func() time.Time { return now }

	// Without user cap or samples: fallback estimate applies (12% of 512 KiB/s = 61.44 KiB/s).
	t1, ok := arb.AcquirePlaybackLease(1)
	require.True(t, ok)
	assert.True(t, t1.Estimated)
	require.NotNil(t, t1.DownBps)
	assert.Equal(t, DefaultDesktopFallbackDownBps*12/100, *t1.DownBps)
	assert.False(t, t1.PauseDownload)

	// Stale generation release (0 or mismatched) MUST NOT unlock lease 1.
	_, released := arb.ReleasePlaybackLease(99)
	assert.False(t, released)

	// Episode switch transfers lease to gen 2; stale stop(1) is ignored.
	_, ok = arb.AcquirePlaybackLease(2)
	require.True(t, ok)
	_, released = arb.ReleasePlaybackLease(1)
	assert.False(t, released)

	// User sets explicit positive cap while playing: immediately takes priority and never raises cap.
	userDown := int64(1000 * 1024)
	userUp := int64(200 * 1024)
	tCap := arb.SetUserLimits(&userDown, &userUp)
	assert.False(t, tCap.Estimated)
	assert.Equal(t, userDown*12/100, *tCap.DownBps)
	assert.Equal(t, userUp*12/100, *tCap.UpBps)

	// Low user cap causing 12% < 16 KiB/s pauses scheduling instead of sending 0 or sub-floor bps.
	tiny := int64(64 * 1024)
	tTiny := arb.SetUserLimits(&tiny, nil)
	assert.True(t, tTiny.PauseDownload)
	assert.Nil(t, tTiny.DownBps)
	assert.Nil(t, tTiny.UpBps)

	// Late Acquire(1) after Release(2) must be rejected by high-water mark.
	_, released = arb.ReleasePlaybackLease(2)
	assert.True(t, released)
	_, lateOk := arb.AcquirePlaybackLease(1)
	assert.False(t, lateOk, "late Acquire of already-released gen must not leak lease")

	// Pre-playback 30s median sample overrides fallback when user cap is nil.
	arb.SetUserLimits(nil, nil)
	arb.RecordSample(2_000_000, 100_000)
	arb.RecordSample(4_000_000, 200_000)
	arb.RecordSample(10_000_000, 500_000)
	tMed, ok := arb.AcquirePlaybackLease(3)
	require.True(t, ok)
	assert.False(t, tMed.Estimated)
	assert.Equal(t, int64(4_000_000*12/100), *tMed.DownBps)

	// Callback must NOT deadlock when calling back into arbiter.CurrentTarget().
	var reentrant *RateLimitArbiter
	reentrant = NewRateLimitArbiter(func(RateLimitTarget) {
		_ = reentrant.CurrentTarget()
	})
	defer reentrant.Close()
	_, ok = reentrant.AcquirePlaybackLease(1)
	assert.True(t, ok)

	// Splitting across 2 active engines divides the budget cleanly.
	now = now.Add(2 * time.Second)
	tSplit := arb.SetActiveEngines(2)
	assert.Equal(t, int64(4_000_000*12/100/2), *tSplit.DownBps)

	// Deduplication: identical target does not re-emit.
	before := len(applied)
	arb.SetActiveEngines(2)
	assert.Equal(t, before, len(applied))
	arb.Close()
}
