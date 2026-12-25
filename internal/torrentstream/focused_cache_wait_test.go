package torrentstream

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFocusedCacheWaitPolicy(t *testing.T) {
	const boundaryFileSize = 24 * 60 * 800
	for _, tc := range []struct {
		name       string
		size, rate int64
		want       int
	}{
		{"missing sample", 385812226, 0, 4},
		{"invalid sample", 385812226, -1, 4},
		{"first episode", 385812226, 249 << 10, 5},
		{"larger episode", 607442922, 396 << 10, 5},
		{"real mpv acceptance sample", 630994808, 377 << 10, 5},
		{"same speed and larger file", 607442922, 249 << 10, 4},
		{"very slow transfer", 1098679103, 91 << 10, 2},
		{"below five seconds", boundaryFileSize, 499, 4},
		{"at five seconds", boundaryFileSize, 500, 5},
		{"above five seconds", boundaryFileSize, 501, 5},
		{"just below ample bandwidth", boundaryFileSize, 1599, 5},
		{"at ample bandwidth", boundaryFileSize, 1600, 2},
		{"ample bandwidth", 385812226, 600 << 10, 2},
		{"empty file", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, focusedCacheWait(tc.size, tc.rate))
		})
	}
}

func TestFocusedCacheWaitPrepareAndSwitch(t *testing.T) {
	pack := seedSwitchPack(t)
	pack.engine.focused = true
	pack.setRate(320 << 10)
	first, pm := pack.playFirst(t)
	firstRate := func() int64 {
		pm.mu.Lock()
		defer pm.mu.Unlock()
		return pm.samples.prepareRate
	}
	rateBeforeSwitch := firstRate()
	require.Positive(t, rateBeforeSwitch)
	require.Equal(t, 2, first.CacheWaitSeconds(), "measured capacity above the estimated bitrate")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	switching := pack.startStuckSwitch(t, ctx, first)
	require.Zero(t, first.CacheWaitSeconds(), "retired episode must not supply the next episode's settings")
	require.Zero(t, (&Source{backend: first.backend, index: 2}).CacheWaitSeconds(), "a pending episode has no settings yet")
	cancel()
	awaitSwitchError(t, switching, "已取消")
	require.Same(t, pm, currentPM(pack.engine))
	require.Equal(t, rateBeforeSwitch, firstRate())
	require.Equal(t, 2, first.CacheWaitSeconds(), "cancellation restores the original episode's sample")

	pack.setRate(320 << 10)
	next, err := first.OpenSibling(prepareCtx(t), 1)
	require.NoError(t, err)
	require.Equal(t, 2, next.CacheWaitSeconds(), "the next episode uses its own sample")
	require.Zero(t, first.CacheWaitSeconds())
	next.Discard()
	require.Same(t, pm, currentPM(pack.engine))
	require.Equal(t, rateBeforeSwitch, firstRate())
	require.Equal(t, 2, first.CacheWaitSeconds(), "discard restores the original episode's sample")
	require.Zero(t, next.CacheWaitSeconds())

	_, file := currentFile(pack.engine)
	pack.setRate(switchSeederRate)
	file.Download()
	require.Eventually(t, func() bool { return file.BytesCompleted() == file.Length() }, 15*time.Second, 20*time.Millisecond)
	require.Zero(t, first.CacheWaitSeconds(), "a complete file needs no override")
	pack.engine.Stop()
	require.Zero(t, first.CacheWaitSeconds())
}
