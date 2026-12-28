//go:build !linux

package govern

import "time"

func Starts(time.Time) ([]Start, error) { return nil, errLinux }
