package disk

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// identify opens the file itself, not a link target, with attribute-only
// access so files other processes hold open can still be read.
func identify(path string) (FileID, uint32, error) {
	p, err := windows.UTF16PtrFromString(extendedPath(path))
	if err != nil {
		return FileID{}, 0, fmt.Errorf("path %s: %w", path, err)
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return FileID{}, 0, fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &d); err != nil {
		return FileID{}, 0, fmt.Errorf("file information of %s: %w", path, err)
	}
	id := FileID{Volume: uint64(d.VolumeSerialNumber), Index: uint64(d.FileIndexHigh)<<32 | uint64(d.FileIndexLow)}
	return id, d.NumberOfLinks, nil
}

// listingHasIdentity is false, so identities are cached between scans.
const listingHasIdentity = false

// identifyInfo reports ok false: Win32FileAttributeData from a directory
// listing has no file index or link count, so identify(path) must open the
// file by handle.
func identifyInfo(fs.FileInfo) (FileID, uint32, bool) {
	return FileID{}, 0, false
}

// extendedPath adds the \\?\ prefix CreateFile needs past MAX_PATH, which deep
// node_modules trees routinely exceed.
func extendedPath(path string) string {
	if len(path) < 248 || strings.HasPrefix(path, `\\?\`) {
		return path
	}
	path = filepath.Clean(path)
	if strings.HasPrefix(path, `\\`) {
		return `\\?\UNC\` + path[2:]
	}
	return `\\?\` + path
}

// isLink reports entries that must not be followed or counted. Any reparse
// directory (symlink, junction, mount point) is checked by its attribute so a
// junction is never mistaken for a plain directory. A reparse file that is
// not a symlink (dedup, cloud placeholder) still holds bytes of its own, so
// only symlinks are excluded among files.
func isLink(info fs.FileInfo) bool {
	if info.Mode()&fs.ModeSymlink != 0 {
		return true
	}
	a, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return info.IsDir() && info.Mode()&fs.ModeIrregular != 0
	}
	const reparseDir = windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_DIRECTORY
	return a.FileAttributes&reparseDir == reparseDir
}
