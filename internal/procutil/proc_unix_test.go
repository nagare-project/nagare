//go:build darwin || linux

package procutil

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachChildSetsProcessGroup(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Noctty: true}
	AttachChild(cmd)
	require.NotNil(t, cmd.SysProcAttr)
	assert.True(t, cmd.SysProcAttr.Setpgid)
	assert.True(t, cmd.SysProcAttr.Noctty)
}

func TestKillProcessRefusesNameMismatchAndKillsMatchingChild(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	AttachChild(cmd)
	require.NoError(t, cmd.Start())

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})

	pid := cmd.Process.Pid

	// Wrong expected name must NEVER kill the process (guards against PID reuse).
	err := KillProcess(pid, "not-sleep-rqbit")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match")
	require.NoError(t, syscall.Kill(pid, 0), "process must remain alive after name mismatch refusal")

	// Empty expected name must also refuse.
	err = KillProcess(pid, "")
	require.Error(t, err)
	require.NoError(t, syscall.Kill(pid, 0))

	// Matching expected name must cleanly terminate the child.
	require.NoError(t, KillProcess(pid, "sleep"))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("child process did not terminate in time")
	}

	// Re-calling KillProcess on an already-exited PID is idempotent and returns nil.
	require.NoError(t, KillProcess(pid, "sleep"))
}

func TestKillProcessOwnPIDMismatch(t *testing.T) {
	err := KillProcess(os.Getpid(), "definitely-not-this-test-binary")
	require.Error(t, err)
}
