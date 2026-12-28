//go:build !linux

package reclaim

import "errors"

// Take needs /proc to tell what is in use; other systems have no reader yet.
func Take([]string, func(string)) (Report, error) {
	return Report{}, errors.New("reclaim is only available on Linux so far")
}
