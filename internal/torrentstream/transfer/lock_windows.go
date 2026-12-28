//go:build windows

package transfer

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func acquireTransferLock(lockPath string) (*os.File, error) {
	if err := checkNoSymlinkFile(lockPath); err != nil {
		return nil, fmt.Errorf("transfer lock rejected: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open transfer lock: %w", err)
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("transfer lock is not a regular file")
	}
	if err := checkNoSymlinkFile(lockPath); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("transfer lock rejected after open: %w", err)
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("transfer lock held by another instance: %w", err)
	}
	return f, nil
}

func releaseTransferLock(f *os.File) {
	if f == nil {
		return
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
	_ = f.Close()
}
