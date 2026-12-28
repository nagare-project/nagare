package transfer

import (
	"math"
	"strings"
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

func TestResolveJobFolder(t *testing.T) {
	// Single-file torrent keeps full filename (including extension) for ExFAT-style bundle recognition.
	single := []JobFile{{FileIdx: 0, RelativePath: "SingleEp - 01.mkv", Selected: true}}
	assert.Equal(t, "SingleEp - 01.mkv", ResolveJobFolder(Job{ID: "job-1", Title: "Single Show"}, single, single, []string{"SingleEp - 01.mkv"}))

	// Single-file torrent with reserved device name falls back to job.ID.
	badSingle := []JobFile{{FileIdx: 0, RelativePath: "CON.mkv", Selected: true}}
	assert.Equal(t, "job-fallback", ResolveJobFolder(Job{ID: "job-fallback"}, badSingle, badSingle, []string{"CON.mkv"}))

	// Multi-file torrent with flat files (and subset selection) uses sanitized job.Title without video ext.
	multiAll := []JobFile{
		{FileIdx: 0, RelativePath: "ep01.mkv", Selected: true},
		{FileIdx: 1, RelativePath: "ep01.ass", Selected: true},
		{FileIdx: 2, RelativePath: "ep02.mkv", Selected: false},
	}
	multiSel := multiAll[:2]
	assert.Equal(t, "Fate_stay night", ResolveJobFolder(Job{ID: "job-2", Title: "Fate/stay night.mkv"}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))

	// Multi-file torrent with hidden/reserved title falls back to first video stem.
	assert.Equal(t, "ep01", ResolveJobFolder(Job{ID: "job-3", Title: ".hidden"}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))
	assert.Equal(t, "ep01", ResolveJobFolder(Job{ID: "job-4", Title: "CON"}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))

	// Subset of a multi-file torrent (only 1 selected file) still treats it as multi-file folder.
	assert.Equal(t, "PackTitle", ResolveJobFolder(Job{ID: "job-5", Title: "PackTitle"}, multiAll, multiAll[:1], []string{"ep01.mkv"}))

	// Files that already share one top-level directory are NOT double-nested.
	nested := []JobFile{
		{FileIdx: 0, RelativePath: "Show/ep01.mkv", Selected: true},
		{FileIdx: 1, RelativePath: "Show/ep02.mkv", Selected: true},
	}
	assert.Equal(t, "", ResolveJobFolder(Job{ID: "job-6", Title: "Show"}, nested, nested, []string{"Show/ep01.mkv", "Show/ep02.mkv"}))

	// Hidden and .nagare-incomplete top-level dirs MUST NOT bypass sanitizeFolderName.
	hiddenSingle := []JobFile{{FileIdx: 0, RelativePath: ".nagare-incomplete/v2-x/ep01.mkv", Selected: true}}
	assert.Equal(t, "ep01.mkv", ResolveJobFolder(Job{ID: "job-7", Title: "SafeShow"}, hiddenSingle, hiddenSingle, []string{".nagare-incomplete/v2-x/ep01.mkv"}))
	dotHiddenMulti := []JobFile{
		{FileIdx: 0, RelativePath: ".hidden/ep01.mkv", Selected: true},
		{FileIdx: 1, RelativePath: ".hidden/ep02.mkv", Selected: true},
	}
	assert.Equal(t, "SafeShow", ResolveJobFolder(Job{ID: "job-8", Title: "SafeShow"}, dotHiddenMulti, dotHiddenMulti, []string{".hidden/ep01.mkv", ".hidden/ep02.mkv"}))

	// Format characters (Cf) like zero-width space / BOM / RLO must be stripped before dot check.
	assert.Equal(t, "ep01", ResolveJobFolder(Job{ID: "job-9", Title: "\u200b\ufeff.hidden"}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))

	// Trailing dots/control chars and double video extensions must all be stripped for multi-file titles.
	assert.Equal(t, "My.Show", ResolveJobFolder(Job{ID: "job-10", Title: "My.Show.mkv."}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))
	assert.Equal(t, "My.Show", ResolveJobFolder(Job{ID: "job-11", Title: "My.Show.mkv.mp4\x01"}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"}))

	// CJK & emoji names must stay within 180 UTF-8 bytes and 180 UTF-16 units; single-file keeps .mkv extension.
	longCJK := ""
	for i := 0; i < 120; i++ {
		longCJK += "番"
	}
	cjkMulti := ResolveJobFolder(Job{ID: "job-12", Title: longCJK}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"})
	assert.LessOrEqual(t, len(cjkMulti), maxJobFolderBytes)
	assert.LessOrEqual(t, utf16Len(cjkMulti), maxJobFolderUTF16)

	cjkSingleName := longCJK + ".mkv"
	cjkSingle := ResolveJobFolder(Job{ID: "job-13"}, []JobFile{{FileIdx: 0, RelativePath: cjkSingleName, Selected: true}}, []JobFile{{FileIdx: 0, RelativePath: cjkSingleName, Selected: true}}, []string{cjkSingleName})
	assert.LessOrEqual(t, len(cjkSingle), maxJobFolderBytes)
	assert.LessOrEqual(t, utf16Len(cjkSingle), maxJobFolderUTF16)
	assert.True(t, strings.HasSuffix(cjkSingle, ".mkv"), "single-file bundle truncation must preserve .mkv: %q", cjkSingle)

	longEmoji := strings.Repeat("🎬", 150)
	emojiFolder := ResolveJobFolder(Job{ID: "job-14", Title: longEmoji}, multiAll, multiSel, []string{"ep01.mkv", "ep01.ass"})
	assert.LessOrEqual(t, len(emojiFolder), maxJobFolderBytes)
	assert.LessOrEqual(t, utf16Len(emojiFolder), maxJobFolderUTF16)

	// SanitizeRelativePath rejects .nagare-incomplete top-level segment case-insensitively.
	_, err := SanitizeRelativePath(".NAGARE-INCOMPLETE/v2-abc/ep01.mkv")
	assert.Error(t, err)

	// NumberedFolderName keeps extension for video-extension bundle directories.
	assert.Equal(t, "ep01 (2).mkv", NumberedFolderName("ep01.mkv", 2))
	assert.Equal(t, "Show (2)", NumberedFolderName("Show", 2))
}
