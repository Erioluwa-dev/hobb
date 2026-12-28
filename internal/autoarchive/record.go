package autoarchive

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

// ReadRecord reads Claude Code's record of one running process from the files
// activity reads. None, or more than one, is an error.
func ReadRecord(pid int32, startTicks uint64) (activity.ClaudeRecord, error) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return activity.ClaudeRecord{}, fmt.Errorf("find the home directory: %w", err)
		}
		dir = filepath.Join(home, ".claude")
	}
	files, err := filepath.Glob(filepath.Join(dir, "sessions", "*.json"))
	if err != nil {
		return activity.ClaudeRecord{}, err
	}
	ticks := strconv.FormatUint(startTicks, 10)
	read := func(f string) (activity.ClaudeRecord, bool) {
		var r activity.ClaudeRecord
		b, err := os.ReadFile(f)
		return r, err == nil && json.Unmarshal(b, &r) == nil && r.Pid == pid && r.ProcStart == ticks
	}
	var found []string
	for _, f := range files {
		// Another process's broken file is skipped; a broken own one is not found.
		if _, ok := read(f); ok {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		return activity.ClaudeRecord{}, fmt.Errorf("%d readable records for process %d in %s", len(found), pid, dir)
	}
	// Read last: a prompt may have landed while the other files were read.
	r, ok := read(found[0])
	if !ok {
		return activity.ClaudeRecord{}, fmt.Errorf("the record of process %d changed while it was read: %s", pid, found[0])
	}
	return r, nil
}
