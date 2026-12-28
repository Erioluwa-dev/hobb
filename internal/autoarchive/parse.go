package autoarchive

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The readers here refuse what they cannot read whole: a skipped line could be
// the one that says a session is in use.

// parsePanes reads "pane_pid session_attached" lines into whether any terminal
// shows each pane's process.
func parsePanes(out []byte) (map[int32]bool, error) {
	panes := map[int32]bool{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("unexpected pane line %q", strings.TrimSpace(line))
		}
		pid, err := strconv.ParseInt(f[0], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("unexpected pane pid: %w", err)
		}
		clients, err := strconv.ParseUint(f[1], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("unexpected client count: %w", err)
		}
		panes[int32(pid)] = panes[int32(pid)] || clients > 0
	}
	if len(panes) == 0 {
		return nil, errors.New("no panes were listed")
	}
	return panes, nil
}

// parseTTY reads /proc/<pid>/stat and says whether it names a controlling
// terminal.
func parseTTY(stat []byte) (bool, error) {
	// comm may hold spaces, so fields are counted from its closing bracket:
	// state, ppid, pgrp, session, tty_nr.
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return false, errors.New("unexpected process status")
	}
	f := strings.Fields(string(stat[end+1:]))
	if len(f) < 5 {
		return false, errors.New("unexpected process status")
	}
	tty, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil {
		return false, fmt.Errorf("unexpected process status: %w", err)
	}
	return tty != 0, nil
}

// parseListeners reads a /proc/net/tcp table into the port of each listening
// socket, by inode.
func parseListeners(table []byte) (map[string]uint32, error) {
	bad := errors.New("unexpected socket table")
	head, rows, _ := strings.Cut(string(table), "\n")
	if !strings.Contains(head, "local_address") {
		return nil, bad
	}
	out := map[string]uint32{}
	for line := range strings.Lines(rows) {
		f := strings.Fields(line)
		if len(f) < 10 {
			return nil, bad
		}
		if f[3] != "0A" { // listening
			continue
		}
		_, hex, _ := strings.Cut(f[1], ":")
		port, err := strconv.ParseUint(hex, 16, 16)
		if err != nil {
			return nil, bad
		}
		out[f[9]] = uint32(port)
	}
	return out, nil
}
