package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A stand-in tmux on PATH: the real one is never asked.
func TestTmuxPanesAsksForEveryPaneAndFailsWithTmux(t *testing.T) {
	dir := t.TempDir()
	tmux := func(script string) {
		if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	tmux(`printf '%s|' "$@"`)
	out, err := tmuxPanes()
	want := []string{"list-panes", "-a", "-F", "#{pane_pid} #{session_attached}", ""}
	if err != nil || !slices.Equal(strings.Split(string(out), "|"), want) {
		t.Fatalf("%q %v", out, err)
	}
	tmux("exit 1")
	if _, err := tmuxPanes(); err == nil {
		t.Fatal("a failing tmux was read")
	}
}
