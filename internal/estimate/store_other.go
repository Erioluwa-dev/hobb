//go:build !windows

package estimate

import "os"

func readHistoryFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func replaceHistoryFile(from, to string) error {
	return os.Rename(from, to)
}
