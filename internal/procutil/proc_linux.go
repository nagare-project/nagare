//go:build linux

package procutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	linuxCommMaxLen   = 15
	linuxKillPollWait = 50 * time.Millisecond
	linuxKillGrace    = 2 * time.Second
)

// HideConsole is a no-op on Linux.
func HideConsole(*exec.Cmd) {}

// BindKillOnExit is a no-op on Linux; child cleanup is configured pre-exec via AttachChild (Pdeathsig).
func BindKillOnExit(*os.Process) error { return nil }

// AttachChild configures cmd so the child process receives SIGKILL if the parent dies
// and runs in its own process group, preserving any existing SysProcAttr fields.
func AttachChild(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	cmd.SysProcAttr.Setpgid = true
}

// KillProcess verifies that pid is alive and its process name matches expectedName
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

	matched, err := verifyLinuxProcessName(pid, expectedName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if !matched {
		return fmt.Errorf("procutil: refusing to kill pid %d: process name does not match %q", pid, expectedName)
	}

	target := pid
	if pgid, pgidErr := syscall.Getpgid(pid); pgidErr == nil && pgid == pid {
		target = -pid
	}

	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("procutil: SIGTERM pid %d: %w", pid, err)
	}

	deadline := time.Now().Add(linuxKillGrace)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		time.Sleep(linuxKillPollWait)
	}

	if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("procutil: SIGKILL pid %d: %w", pid, err)
	}
	return nil
}

func verifyLinuxProcessName(pid int, expectedName string) (bool, error) {
	pidStr := strconv.Itoa(pid)
	if exe, err := os.Readlink(filepath.Join("/proc", pidStr, "exe")); err == nil {
		exe = strings.TrimSuffix(exe, " (deleted)")
		if matchesProcessName(exe, expectedName) {
			return true, nil
		}
		return false, nil
	}

	commBytes, err := os.ReadFile(filepath.Join("/proc", pidStr, "comm"))
	if err != nil {
		return false, err
	}
	comm := strings.TrimSpace(string(commBytes))
	expectedNorm := normalizeProcName(expectedName)
	if len(expectedNorm) > linuxCommMaxLen {
		expectedNorm = expectedNorm[:linuxCommMaxLen]
	}
	return normalizeProcName(comm) == expectedNorm, nil
}
