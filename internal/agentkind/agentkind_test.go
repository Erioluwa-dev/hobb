package agentkind

import (
	"os"
	"path/filepath"
	"testing"
)

func TestName(t *testing.T) {
	for name, want := range map[string]string{"claude": "claude", "vibe": "vibe", "cmdc": "commandcode", "command-code": "commandcode",
		"cmd": "", "node": "", "": "", "vibes": ""} {
		if got := Name(name); got != want {
			t.Errorf("Name(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestScript(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "lib", "node_modules", "command-code", "dist", "index.mjs")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "cmd")
	if err := os.Symlink(file, link); err != nil {
		t.Skip(err)
	}
	for path, want := range map[string]string{
		link: "commandcode", file: "commandcode",
		"/usr/lib/node_modules/@openai/codex/bin/codex.js":     "codex",
		`C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`: "claude",
		"/srv/app/node_modules/command-code-docs/server.js":    "",
		"/srv/command-code/server.js":                          "",
		filepath.Join(root, "gone"):                            "",
		"server.js":                                            "",
	} {
		if got := Script(path); got != want {
			t.Errorf("Script(%q) = %q, want %q", path, got, want)
		}
	}
}
