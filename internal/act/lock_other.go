//go:build !linux

package act

import "errors"

// Lock needs Linux, as limiting does.
func Lock(string) (release func(), ok bool, err error) {
	return nil, false, errors.New("this needs Linux")
}
