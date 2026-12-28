package act

import (
	"errors"
	"os"
	"syscall"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

// Lock takes the right to act, held until release or the process's end. ok is
// false when another has it.
func Lock(path string) (release func(), ok bool, err error) {
	if err := home.Folder(path); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = nil
		}
		return nil, false, err
	}
	return func() { f.Close() }, true, nil
}
