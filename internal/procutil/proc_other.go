//go:build !windows

package procutil

import (
	"os"
	"os/exec"
)

// HideConsole 仅在 Windows 上配置隐藏子进程控制台窗口，其余平台为空操作。
func HideConsole(*exec.Cmd) {}

// BindKillOnExit 仅在 Windows 上将子进程绑定到 KILL_ON_JOB_CLOSE 作业对象，其余平台为空操作。
func BindKillOnExit(*os.Process) error { return nil }
