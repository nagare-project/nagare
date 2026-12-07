//go:build windows

package tray

import (
	"os/exec"

	"github.com/nagare-project/nagare/internal/procutil"
)

func hideConsole(cmd *exec.Cmd) {
	procutil.HideConsole(cmd)
}
