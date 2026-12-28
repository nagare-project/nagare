package transfer

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
)

func TestOwnershipQuarantineAndMergedViewActive(t *testing.T) {
	const sharedHash = "1111111111111111111111111111111111111111"
	const legacyOnly = "2222222222222222222222222222222222222222"
	const v2Only = "3333333333333333333333333333333333333333"

	legacy := []torrentstream.DownloadView{
		{Download: store.Download{ID: sharedHash, State: store.DownloadDownloading, Title: "Shared"}},
		{Download: store.Download{ID: legacyOnly, State: store.DownloadDownloading, Title: "Legacy"}},
	}
	v2 := []Job{
		{ID: "j1", InfoHash: sharedHash, Phase: PhaseDownloading, Wanted: WantedRun, Title: "SharedV2"},
		{ID: "j2", InfoHash: v2Only, Phase: PhasePaused, Wanted: WantedPause, Title: "PausedV2"},
	}

	owners := buildOwnershipMap(legacy, v2)
	assert.Equal(t, OwnerQuarantined, owners[sharedHash])
	assert.Equal(t, OwnerLegacy, owners[legacyOnly])
	assert.Equal(t, OwnerV2, owners[v2Only])

	merged := mergeViews(legacy, v2, map[string]LiveProgress{}, owners)
	assert.Len(t, merged, 3, "shared hash must be deduplicated")

	byID := map[string]torrentstream.DownloadView{}
	for _, v := range merged {
		byID[v.ID] = v
	}
	assert.Equal(t, "ERR_OWNERSHIP_CONFLICT", byID[sharedHash].ErrorCode)
	assert.False(t, byID[sharedHash].CanPause)
	assert.False(t, byID[legacyOnly].CanPause)
	// Paused v2 maps legacy State="downloading" but Active() MUST return false.
	assert.Equal(t, store.DownloadDownloading, byID[v2Only].State)
	assert.Equal(t, PhasePaused, byID[v2Only].Phase)
	assert.False(t, byID[v2Only].Active())
	assert.True(t, byID[v2Only].CanResume)
}
