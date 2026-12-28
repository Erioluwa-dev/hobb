//go:build !linux

package autoarchive

import "errors"

// HasTTY is unknown off Linux, so nothing is archived unasked there.
func HasTTY(int32) (bool, error) {
	return false, errors.New("cannot tell whether a terminal is attached on this system")
}
