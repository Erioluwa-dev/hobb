//go:build windows

package session

import "time"

const compactBytes = 512 << 10

var compactReadHook func()
var compactRenameHook func()

func Compact(path string, now time.Time) (bool, error)      { return false, nil }
func CompactIfDue(path string, now time.Time) (bool, error) { return false, nil }
