// Package pathkey compares paths the way the OS does: ignoring case on Windows
// and exactly elsewhere, where App and app are two directories.
package pathkey

import (
	"runtime"
	"strings"
)

// Of is path in a form that is equal for equal paths.
func Of(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func Equal(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
