package procutil

import (
	"os/exec"
	"testing"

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
