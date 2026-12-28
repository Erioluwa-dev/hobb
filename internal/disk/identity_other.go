//go:build !windows

package disk

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

func identify(path string) (FileID, uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileID{}, 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}, 0, fmt.Errorf("no inode for %s", path)
	}
	return FileID{Volume: uint64(st.Dev), Index: uint64(st.Ino)}, uint32(st.Nlink), nil
}

func isLink(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0
}
