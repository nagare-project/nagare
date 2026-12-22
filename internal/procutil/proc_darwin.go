//go:build darwin

package procutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	darwinPSProbeTimeout = 2 * time.Second
	darwinKillPollWait   = 50 * time.Millisecond
	darwinKillGrace      = 2 * time.Second
)

// HideConsole is a no-op on macOS.
func HideConsole(*exec.Cmd) {}

// BindKillOnExit is a no-op on macOS.
func BindKillOnExit(*os.Process) error { return nil }

// AttachChild configures cmd to run in its own process group so child processes can
// be signaled cleanly without affecting the parent process group.
func AttachChild(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillProcess verifies that pid is alive and its command name matches expectedName
// before sending SIGTERM and escalating to SIGKILL if needed.
func KillProcess(pid int, expectedName string) error {
	if pid <= 0 {
		return fmt.Errorf("procutil: invalid pid %d", pid)
	}
	if normalizeProcName(expectedName) == "" {
		return errors.New("procutil: expected process name is required")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("procutil: probe pid %d: %w", pid, err)
	}

	comm, err := readDarwinProcessComm(pid)
	if err != nil {
		if probeErr := syscall.Kill(pid, 0); errors.Is(probeErr, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("procutil: verify pid %d: %w", pid, err)
	}
	if !matchesProcessName(comm, expectedName) {
		return fmt.Errorf("procutil: refusing to kill pid %d (%q): does not match %q", pid, strings.TrimSpace(comm), expectedName)
	}

	target := pid
	if pgid, pgidErr := syscall.Getpgid(pid); pgidErr == nil && pgid == pid {
		target = -pid
	}

	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("procutil: SIGTERM pid %d: %w", pid, err)
	}

	deadline := time.Now().Add(darwinKillGrace)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		time.Sleep(darwinKillPollWait)
	}

	if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("procutil: SIGKILL pid %d: %w", pid, err)
	}
	return nil
}

func readDarwinProcessComm(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinPSProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return "", err
	}
	comm := strings.TrimSpace(string(out))
	if comm == "" {
		return "", errors.New("empty process name")
	}
	return comm, nil
}
