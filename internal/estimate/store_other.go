//go:build !windows

package estimate

import "os"

func readHistoryFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}
