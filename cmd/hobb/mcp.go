package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/mcp"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

// mcpCmd serves the MCP tools on stdin/stdout. Stdout belongs to the
// protocol, so every warning goes to stderr.
func mcpCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "print" {
		return mcpPrint(stdout, stderr)
	}
	if len(args) != 0 {
		fmt.Fprintf(stderr, "usage: hobb mcp [print]\n")
		return 2
	}
	warn := func(w string) { fmt.Fprintf(stderr, "hobb mcp: warning: %s\n", w) }
	srv := mcp.New(mcp.Deps{
		Snapshot: func() (engine.Snapshot, error) {
			s, err := platform.Take()
			if err != nil {
				return nil, err
			}
			if s.PortErr != nil {
				warn(fmt.Sprintf("ports unavailable: %v", s.PortErr))
			}
			return s, nil
		},
		Git:    gitinfo.New(),
		Killer: platform.Terminator{},
		List:   platform.List,
		Now:    time.Now,
		Sleep:  time.Sleep,
		Getwd:  os.Getwd,
		Du:     app.Du,
		Warn:   warn,
	})
	if err := srv.Serve(stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "hobb mcp: %v\n", err)
		return 1
	}
	return 0
}

func mcpPrint(stdout, stderr io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: cannot find my own path, so the snippet would not run: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(mcpSnippet(exe)); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

type mcpServerEntry struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func mcpSnippet(exe string) map[string]map[string]mcpServerEntry {
	return map[string]map[string]mcpServerEntry{"mcpServers": {"hobb": {Command: exe, Args: []string{"mcp"}}}}
}
