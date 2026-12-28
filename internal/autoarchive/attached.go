package autoarchive

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

// Attached says whether a terminal is showing the process pid. recorded is the
// tmux pane the agent says it is in, panes lists "pane_pid session_attached"
// per tmux pane, and hasTTY tells of a controlling terminal. A multiplexer
// that cannot be asked is an error.
func Attached(pid int32, recorded string, procs []model.ProcInfo, panes func() ([]byte, error), hasTTY func(int32) (bool, error)) (bool, error) {
	table := map[int32]model.ProcInfo{}
	for _, p := range procs {
		table[p.Pid] = p
	}
	if _, ok := table[pid]; !ok {
		return false, errors.New("its process is not in the process table")
	}
	chain := map[int32]bool{}
	tmux := recorded != ""
	for p, ok := table[pid]; ok && !chain[p.Pid]; p, ok = table[p.PPid] {
		chain[p.Pid] = true
		name := strings.ToLower(p.Name)
		if name == "screen" {
			return false, errors.New("it runs under screen, which hobb cannot ask")
		}
		tmux = tmux || strings.HasPrefix(name, "tmux")
	}
	if !tmux {
		return hasTTY(pid)
	}
	out, err := panes()
	if err != nil {
		return false, fmt.Errorf("ask tmux: %w", err)
	}
	listed, err := parsePanes(out)
	if err != nil {
		return false, fmt.Errorf("read what tmux said: %w", err)
	}
	found, attached := false, false
	for pane, on := range listed {
		if chain[pane] {
			found, attached = true, attached || on
		}
	}
	if !found {
		return false, errors.New("its tmux pane was not found on the default tmux server")
	}
	return attached, nil
}
