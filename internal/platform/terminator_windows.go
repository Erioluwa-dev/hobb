package platform

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

// stillActive is the exit code Windows reports for a process that has not
// exited.
const stillActive = 259

// Terminator kills processes for real. Windows has no dependable graceful
// stop for console processes, so Kill terminates outright.
type Terminator struct{}

// Kill checks the creation time and terminates through one handle. A handle
// pins the process object, so the process checked is the process killed even
// if its pid is recycled in between.
func (Terminator) Kill(pid int32, created int64) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return kill.ErrGone
	}
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(h)

	// An exited process stays openable while anyone holds a handle to it.
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return fmt.Errorf("read exit code: %w", err)
	}
	if code != stillActive {
		return kill.ErrGone
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return fmt.Errorf("read creation time: %w", err)
	}
	// Same rounding as the snapshot's creation time, so equal means same
	// process.
	if now := creation.Nanoseconds() / 1_000_000; now != created {
		return &kill.ReusedError{Created: now}
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("terminate: %w", err)
	}
	return nil
}
