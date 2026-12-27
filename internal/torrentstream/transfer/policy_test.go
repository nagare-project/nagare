package transfer

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizeRelativePathAndCollisions(t *testing.T) {
	bad := []string{
		"",
		"a\x00b.mkv",
		"/etc/passwd",
		`\\server\share\a.mkv`,
		`C:\Windows\a.mkv`,
		"../escape.mkv",
		"sub/../../escape.mkv",
		"CON.mkv",
		"CON .mkv",
		"COM0.mkv",
		"LPT0",
		"CONIN$",
		"CONOUT$",
		"dir/NUL",
		"dir/com1.ass",
	}
	for _, p := range bad {
		_, err := SanitizeRelativePath(p)
		assert.Error(t, err, "expected rejection for %q", p)
	}

	ok, err := SanitizeRelativePath("Show/Season 1/ep:01?.mkv")
	require.NoError(t, err)
	assert.Equal(t, "Show/Season 1/ep_01_.mkv", ok)

	resolved, err := ResolveUniqueTargetPaths([]string{
		"Show/ep1.mkv",
		"Show/EP1.mkv",
		"Show/ep1.mkv",
	})
	require.NoError(t, err)
	assert.Equal(t, 3, len(resolved))
	assert.NotEqual(t, resolved[0], resolved[1])
	assert.NotEqual(t, resolved[1], resolved[2])
	assert.NotEqual(t, resolved[0], resolved[2])
}

func TestRequiredFreeBytes(t *testing.T) {
	// Small volume: 200 MiB floor applies.
	assert.Equal(t, MinFreeSpaceReserveBytes+1000, RequiredFreeBytes(1024*1024*1024, 1000, 0, 0))
	// Large volume: 5% applies.
	vol := int64(100) * 1024 * 1024 * 1024
	expected := vol/100*5 + 500 + 300 + 200
	assert.Equal(t, expected, RequiredFreeBytes(vol, 500, 300, 200))
	// Overflow must saturate at math.MaxInt64 instead of wrapping negative.
	assert.Equal(t, int64(math.MaxInt64), RequiredFreeBytes(1024, math.MaxInt64-10, 100, 200))
}
