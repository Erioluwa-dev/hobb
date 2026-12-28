package autoarchive

import (
	"fmt"
	"os"
)

// HasTTY says whether pid has a controlling terminal.
func HasTTY(pid int32) (bool, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false, err
	}
	return parseTTY(b)
}
