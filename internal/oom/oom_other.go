//go:build !linux

package oom

import (
	"errors"
	"io"
	"time"
)

// System has no log to read off Linux.
func System() Log {
	err := errors.New("finding memory kills needs Linux")
	return Log{
		Open:  func() (io.ReadCloser, error) { return nil, err },
		Boot:  func() (string, error) { return "", err },
		Clock: func() (time.Time, time.Duration, error) { return time.Time{}, 0, err },
	}
}
