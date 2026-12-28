package platform

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

// grace is how long a process gets to act on SIGTERM before SIGKILL.
const grace = 3 * time.Second

// Terminator kills processes for real: SIGTERM, then SIGKILL after grace.
type Terminator struct{}

// Kill opens a pidfd before checking the creation time. The pidfd pins the
// process, so the one checked is the one signalled even if the pid is recycled.
func (Terminator) Kill(pid int32, created int64) error {
	fd, err := unix.PidfdOpen(int(pid), 0)
	if errors.Is(err, unix.ESRCH) {
		return kill.ErrGone
	}
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer unix.Close(fd)

	// A fresh Process, since gopsutil caches the creation time on the value.
	p, err := process.NewProcess(pid)
	if errors.Is(err, process.ErrorProcessNotRunning) || zombie(pid) {
		return kill.ErrGone
	}
	if err != nil {
		return fmt.Errorf("read process: %w", err)
	}
	now, err := p.CreateTime()
	if err != nil {
		return fmt.Errorf("read creation time: %w", err)
	}
	if now != created {
		return &kill.ReusedError{Created: now}
	}
	for _, sig := range []unix.Signal{unix.SIGTERM, unix.SIGKILL} {
		err := unix.PidfdSendSignal(fd, sig, nil, 0)
		if errors.Is(err, unix.ESRCH) {
			// Gone before SIGTERM means someone else ended it; after, we did.
			if sig == unix.SIGTERM {
				return kill.ErrGone
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("send %v: %w", sig, err)
		}
		exited, err := waitExit(fd, grace)
		if err != nil {
			return err
		}
		if exited {
			return nil
		}
	}
	return errors.New("still running after SIGKILL")
}

// waitExit polls the pidfd, which becomes readable when the process exits.
func waitExit(fd int, d time.Duration) (bool, error) {
	deadline := time.Now().Add(d)
	for {
		left := max(0, time.Until(deadline))
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(left.Milliseconds()))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("wait for exit: %w", err)
		}
		return n > 0, nil
	}
}

// zombie reports a process that has exited but was not reaped yet.
func zombie(pid int32) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	return strings.HasPrefix(s[strings.LastIndexByte(s, ')')+1:], " Z")
}
