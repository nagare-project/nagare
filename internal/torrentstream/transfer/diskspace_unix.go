//go:build unix

package transfer

import (
	"fmt"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

// VolumeSpace returns total and available (unprivileged) bytes on the volume containing dir.
func VolumeSpace(dir string) (totalBytes, freeBytes int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	if int64(st.Bsize) <= 0 {
		return 0, 0, fmt.Errorf("invalid filesystem block size %d", st.Bsize)
	}
	bsize := uint64(st.Bsize)
	total := mulClampInt64(uint64(st.Blocks), bsize)
	free := mulClampInt64(uint64(st.Bavail), bsize)
	return total, free, nil
}

func mulClampInt64(a, b uint64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > uint64(math.MaxInt64)/b {
		return math.MaxInt64
	}
	return int64(a * b)
}

func sameDevice(a, b string) bool {
	var sa, sb unix.Stat_t
	if err := unix.Stat(a, &sa); err != nil {
		return false
	}
	if err := unix.Stat(b, &sb); err != nil {
		return false
	}
	return sa.Dev == sb.Dev
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
