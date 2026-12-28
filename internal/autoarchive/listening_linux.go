package autoarchive

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Listening is the TCP ports pid itself listens on; a process that has exited
// listens on none.
func Listening(pid int32) ([]uint32, error) { return listening("/proc", pid) }

func listening(root string, pid int32) ([]uint32, error) {
	dir := root + "/" + strconv.Itoa(int(pid))
	fds, err := os.ReadDir(dir + "/fd")
	if err != nil {
		if _, gone := os.Stat(dir); errors.Is(gone, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var sockets []string
	for _, fd := range fds {
		to, err := os.Readlink(dir + "/fd/" + fd.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue // closed since the listing
		}
		if err != nil {
			return nil, err
		}
		if inode, ok := strings.CutPrefix(to, "socket:["); ok {
			sockets = append(sockets, strings.TrimSuffix(inode, "]"))
		}
	}
	if len(sockets) == 0 {
		return nil, nil
	}
	// The process's own table: it may be in another network namespace.
	ports := map[string]uint32{}
	for _, name := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(dir + "/net/" + name)
		if name == "tcp6" && errors.Is(err, fs.ErrNotExist) {
			continue // no IPv6
		}
		if err != nil {
			return nil, err
		}
		found, err := parseListeners(b)
		if err != nil {
			return nil, err
		}
		maps.Copy(ports, found)
	}
	var out []uint32
	for _, inode := range sockets {
		if port, ok := ports[inode]; ok && !slices.Contains(out, port) {
			out = append(out, port)
		}
	}
	return out, nil
}
