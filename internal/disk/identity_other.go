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

// listingHasIdentity reports that a directory listing already yields every
// file's identity and current link count, so no identity cache is needed.
const listingHasIdentity = true

// identifyInfo reuses the stat already taken while listing a directory, so a
// scanned file needs one lstat instead of two. ok is false when info carries
// no identity and the caller must fall back to identify(path).
func identifyInfo(info fs.FileInfo) (FileID, uint32, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}, 0, false
	}
	return FileID{Volume: uint64(st.Dev), Index: uint64(st.Ino)}, uint32(st.Nlink), true
}

func isLink(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0
}
