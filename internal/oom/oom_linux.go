package oom

import (
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// System is this machine's kernel log. Reading it needs root.
func System() Log {
	return Log{
		Open: func() (io.ReadCloser, error) {
			// Not os.OpenFile: Go would wait for new records instead of
			// saying there are no more.
			fd, err := syscall.Open("/dev/kmsg", syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if err != nil {
				return nil, &os.PathError{Op: "open", Path: "/dev/kmsg", Err: err}
			}
			return kmsg(fd), nil
		},
		Boot: func() (string, error) {
			b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
			return strings.TrimSpace(string(b)), err
		},
		Clock: func() (time.Time, time.Duration, error) {
			var ts unix.Timespec
			err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
			return time.Now(), time.Duration(ts.Nano()), err
		},
	}
}

type kmsg int

func (k kmsg) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(k), p)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (k kmsg) Close() error { return syscall.Close(int(k)) }
