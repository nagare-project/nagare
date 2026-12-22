//go:build windows

package procutil

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// AttachChild configures Windows-specific child attributes (hiding console window).
func AttachChild(cmd *exec.Cmd) {
	HideConsole(cmd)
}

// KillProcess verifies that pid is alive and its executable name matches expectedName
// before terminating it on Windows.
func KillProcess(pid int, expectedName string) error {
	if pid <= 0 {
		return fmt.Errorf("procutil: invalid pid %d", pid)
	}
	if normalizeProcName(expectedName) == "" {
		return errors.New("procutil: expected process name is required")
	}

	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		return fmt.Errorf("procutil: open pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)

	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err == nil && code != 259 { // STILL_ACTIVE = 259
		return nil
	}

	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return fmt.Errorf("procutil: query pid %d image name: %w", pid, err)
	}
	actual := syscall.UTF16ToString(buf[:size])
	if !matchesProcessName(actual, expectedName) {
		return fmt.Errorf("procutil: refusing to kill pid %d (%q): does not match %q", pid, actual, expectedName)
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("procutil: terminate pid %d: %w", pid, err)
	}
	return nil
}
