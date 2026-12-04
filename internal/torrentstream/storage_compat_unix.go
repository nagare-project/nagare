//go:build unix

package torrentstream

import (
	"errors"
	"syscall"
)

// isSeekDataUnsupported 判断错误是否来自文件系统不支持 lseek(SEEK_DATA)。
// macOS exFAT（fskit）返回 ENOTTY；部分 FAT / 网络文件系统返回 EINVAL / ENOTSUP / EOPNOTSUPP。
func isSeekDataUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTTY) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP)
}
