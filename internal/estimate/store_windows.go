//go:build windows

package estimate

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const (
	renameHistoryAttempts = 5
	renameHistoryBackoff  = 5 * time.Millisecond
	renameHistoryMaxWait  = 40 * time.Millisecond
)

func replaceHistoryFile(from, to string) error {
	return retryHistoryRename(os.Rename, from, to, time.Sleep)
}

func retryHistoryRename(rename func(string, string) error, from, to string, sleep func(time.Duration)) error {
	delay := renameHistoryBackoff
	var err error
	for attempt := 1; attempt <= renameHistoryAttempts; attempt++ {
		err = rename(from, to)
		if err == nil || !retryableHistoryRename(err) || attempt == renameHistoryAttempts {
			return err
		}
		sleep(delay)
		if delay < renameHistoryMaxWait {
			delay *= 2
			if delay > renameHistoryMaxWait {
				delay = renameHistoryMaxWait
			}
		}
	}
	return err
}

func retryableHistoryRename(err error) bool {
	var link *os.LinkError
	if !errors.As(err, &link) || link.Op != "rename" {
		return false
	}
	return errors.Is(link.Err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(link.Err, windows.ERROR_SHARING_VIOLATION)
}

func readHistoryFile(path string) ([]byte, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, os.ErrNotExist
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)

	out := make([]byte, 0, 4096)
	buf := make([]byte, 32*1024)
	for {
		var n uint32
		if err := windows.ReadFile(h, buf, &n, nil); err != nil {
			if errors.Is(err, windows.ERROR_HANDLE_EOF) || errors.Is(err, windows.ERROR_BROKEN_PIPE) {
				break
			}
			return nil, &os.PathError{Op: "read", Path: path, Err: err}
		}
		if n == 0 {
			break
		}
		out = append(out, buf[:n]...)
	}
	return out, nil
}
