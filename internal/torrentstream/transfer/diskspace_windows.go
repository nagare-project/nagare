//go:build windows

package transfer

import (
	"math"

	"golang.org/x/sys/windows"
)

// VolumeSpace returns total and available bytes on the volume containing dir.
func VolumeSpace(dir string) (totalBytes, freeBytes int64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var freeAvail, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &total, &totalFree); err != nil {
		return 0, 0, err
	}
	clamp := func(v uint64) int64 {
		if v > math.MaxInt64 {
			return math.MaxInt64
		}
		return int64(v)
	}
	return clamp(total), clamp(freeAvail), nil
}

func sameDevice(a, b string) bool {
	volSerial := func(path string) (uint32, bool) {
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return 0, false
		}
		h, err := windows.CreateFile(
			p,
			0,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS,
			0,
		)
		if err != nil {
			return 0, false
		}
		defer func() { _ = windows.CloseHandle(h) }()
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			return 0, false
		}
		return info.VolumeSerialNumber, true
	}
	sa, okA := volSerial(a)
	sb, okB := volSerial(b)
	return okA && okB && sa == sb
}

func syncDir(string) error {
	return nil
}
