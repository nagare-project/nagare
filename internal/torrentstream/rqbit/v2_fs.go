//go:build !ios

package rqbit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

func checkNoSymlinkPath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink directory %q", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory at %q", path)
	}
	return nil
}
