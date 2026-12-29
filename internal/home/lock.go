package home

import (
	"errors"
	"os"
	"time"
)

// ErrLocked says another process held path's lock for as long as we waited.
var ErrLocked = errors.New("the file is locked by another process")

// Lock is a held exclusive lock on path's sidecar .lock file.
type Lock struct {
	f *os.File
}

// TryLock takes the exclusive lock on path+".lock", retrying until wait has
// passed. A busy lock returns ErrLocked.
func TryLock(path string, wait time.Duration) (*Lock, error) {
	if err := Folder(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(wait)
	for {
		err := tryLockFile(f)
		if err == nil {
			return &Lock{f: f}, nil
		}
		if !lockBusy(err) {
			_ = f.Close()
			return nil, err
		}
		if wait <= 0 || !time.Now().Before(end) {
			_ = f.Close()
			return nil, ErrLocked
		}
		time.Sleep(500 * time.Microsecond)
	}
}

// Close releases the lock and its file. Closing also unlocks on Windows.
func (l *Lock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	return l.f.Close()
}
