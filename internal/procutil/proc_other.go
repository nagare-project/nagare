//go:build !windows && !linux && !darwin

package procutil

import (
	"errors"
	"os"
	"os/exec"
)

// HideConsole 仅在 Windows 上配置隐藏子进程控制台窗口，其余平台为空操作。
func HideConsole(*exec.Cmd) {}

// BindKillOnExit 仅在 Windows 上将子进程绑定到 KILL_ON_JOB_CLOSE 作业对象，其余平台为空操作。
func BindKillOnExit(*os.Process) error { return nil }

// AttachChild configures platform-specific child process lifecycle attributes.
func AttachChild(*exec.Cmd) {}

// KillProcess verifies pid and terminates it if its process name matches expectedName.
func KillProcess(pid int, expectedName string) error {
	if pid <= 0 {
		return errors.New("procutil: invalid pid")
	}
	if normalizeProcName(expectedName) == "" {
		return errors.New("procutil: expected process name is required")
	}
	return errors.New("procutil: KillProcess unsupported on this platform")
}
