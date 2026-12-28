//go:build !linux

package autoarchive

import "errors"

// Listening is unknown off Linux, so nothing is archived unasked there.
func Listening(int32) ([]uint32, error) {
	return nil, errors.New("cannot tell what a process listens on on this system")
}
