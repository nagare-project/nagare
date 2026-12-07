//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHideConsoleInitializesSysProcAttr(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	require.Nil(t, cmd.SysProcAttr)

	HideConsole(cmd)

	require.NotNil(t, cmd.SysProcAttr)
	assert.True(t, cmd.SysProcAttr.HideWindow)
	assert.Equal(t, createNoWindow, cmd.SysProcAttr.CreationFlags)
}

func TestHideConsolePreservesExistingSysProcAttr(t *testing.T) {
	const existingFlag uint32 = 0x00000200 // CREATE_NEW_PROCESS_GROUP
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:    existingFlag,
		NoInheritHandles: true,
		CmdLine:          `cmd.exe /c echo ok`,
	}

	HideConsole(cmd)

	require.NotNil(t, cmd.SysProcAttr)
	assert.True(t, cmd.SysProcAttr.HideWindow)
	assert.Equal(t, existingFlag|createNoWindow, cmd.SysProcAttr.CreationFlags)
	assert.True(t, cmd.SysProcAttr.NoInheritHandles)
	assert.Equal(t, `cmd.exe /c echo ok`, cmd.SysProcAttr.CmdLine)
}
