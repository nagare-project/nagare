package procutil

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHideConsoleNilSafe(t *testing.T) {
	require.NotPanics(t, func() {
		HideConsole(nil)
		HideConsole(&exec.Cmd{})
	})
}

func TestBindKillOnExitNilSafe(t *testing.T) {
	require.NoError(t, BindKillOnExit(nil))
}

func TestAttachChildNilSafe(t *testing.T) {
	require.NotPanics(t, func() {
		AttachChild(nil)
		AttachChild(&exec.Cmd{})
	})
}

func TestKillProcessRejectsInvalidArgs(t *testing.T) {
	assert.Error(t, KillProcess(0, "rqbit"))
	assert.Error(t, KillProcess(-1, "rqbit"))
	assert.Error(t, KillProcess(1, ""))
}

func TestMatchesProcessName(t *testing.T) {
	assert.True(t, matchesProcessName("/usr/local/bin/rqbit", "rqbit"))
	assert.True(t, matchesProcessName(`C:\Program Files\Nagare\rqbit.exe`, "rqbit"))
	assert.True(t, matchesProcessName("rqbit", "rqbit.exe"))
	assert.False(t, matchesProcessName("/bin/sleep", "rqbit"))
	assert.False(t, matchesProcessName("", "rqbit"))
	assert.False(t, matchesProcessName("rqbit", ""))
}
