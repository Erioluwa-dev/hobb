//go:build !linux

package activity

import (
	"errors"
	"time"
)

// Take needs /proc; other systems have no reader yet.
func Take(time.Duration, time.Duration, func(string)) (Report, error) {
	return Report{}, errors.New("agent activity is only available on Linux so far")
}

// Ticks needs /proc too.
func Ticks() uint64 { return 0 }

func Using([]string) (UsingResult, error) {
	return UsingResult{}, errors.New("cannot tell which processes use a folder on this system yet")
}

// SessionIDs needs /proc too.
func SessionIDs(int32) []string { return nil }
