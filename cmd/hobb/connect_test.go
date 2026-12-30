package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb"
)

func TestConnect(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".agents", "skills", "hobb", "SKILL.md")
	do := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := connect(args, home, "/opt/hobb", func(p string) (string, error) {
			if p == "vibe" || p == "agy" {
				return "/bin/" + p, nil
			}
			return "", errors.New("no")
		}, &out, &out)
		return code, out.String()
	}
	read := func() string { b, _ := os.ReadFile(file); return string(b) }

	code, out := do()
	if code != 0 || !strings.Contains(out, "would write") || read() != "" {
		t.Errorf("plan: %d %q", code, out)
	}
	for _, want := range []string{"Mistral Vibe reads the skill", "--command /opt/hobb --arg mcp", "Antigravity does not read", "any other agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "Codex") {
		t.Error("names an agent that is not here")
	}
	if code, out = do("--yes"); code != 0 || read() != hobb.Skill {
		t.Errorf("yes: %d %q", code, out)
	}
	if _, out = do("--yes"); !strings.Contains(out, "in place") {
		t.Errorf("again: %q", out)
	}
	// An older version of ours is replaced.
	if err := os.WriteFile(file, []byte(skillHead+"old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if do("--yes"); read() != hobb.Skill {
		t.Error("not updated")
	}
	if code, out = do("--remove"); code != 0 || !strings.Contains(out, "would remove") || read() == "" {
		t.Errorf("remove plan: %d %q", code, out)
	}
	if code, _ = do("--remove", "--yes"); code != 0 || read() != "" {
		t.Error("not removed")
	}
	// Somebody else's skill of that name stays.
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--yes"}, {"--remove", "--yes"}} {
		if code, _ = do(args...); code != 1 || read() != "mine" {
			t.Errorf("%q: exit %d, now %q", args, code, read())
		}
	}
}

func TestConnectAdviceRequiresLimitsOptIn(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex", "AGENTS.md")
	do := func(args ...string) string {
		var out bytes.Buffer
		connect(args, home, "/opt/hobb", func(p string) (string, error) {
			if p == "codex" {
				return p, nil
			}
			return "", errors.New("no")
		}, &out, &out)
		return out.String()
	}
	out := do()
	for _, text := range []string{out, note} {
		for _, want := range []string{"--require-limits", "exit 69", "setup failure", "silently retry"} {
			if !strings.Contains(text, want) {
				t.Errorf("guidance lacks %q in\n%s", want, text)
			}
		}
		for _, want := range []string{"without a budget", "exit 75"} {
			if !strings.Contains(text, want) {
				t.Errorf("default guidance lacks %q in\n%s", want, text)
			}
		}
	}
	do("--yes")
	got := readFile(t, codex)
	if got != note {
		t.Fatalf("written note differs:\n%q", got)
	}
}

func TestConnectNoteUpdatePreservesUserText(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex", "AGENTS.md")
	do := func(args ...string) string {
		var out bytes.Buffer
		connect(args, home, "/opt/hobb", func(p string) (string, error) {
			if p == "codex" {
				return p, nil
			}
			return "", errors.New("no")
		}, &out, &out)
		return out.String()
	}
	const mine = "# Mine\n\nkeep this\n"
	old := mine + "\n" + noteStart + "old advice\n" + noteEnd
	if err := os.MkdirAll(filepath.Dir(codex), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codex, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	do("--yes")
	got := readFile(t, codex)
	if got != mine+"\n"+note || strings.Count(got, noteStart) != 1 {
		t.Errorf("update did not replace old note in place:\n%q", got)
	}
	do("--remove", "--yes")
	if after := readFile(t, codex); after != mine {
		t.Errorf("removal did not restore user text:\n%q", after)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConnectNotes(t *testing.T) {
	home := t.TempDir()
	codex, gemini := filepath.Join(home, ".codex", "AGENTS.md"), filepath.Join(home, ".gemini", "GEMINI.md")
	do := func(args ...string) string {
		var out bytes.Buffer
		connect(args, home, "/opt/hobb", func(p string) (string, error) {
			if p == "codex" || p == "opencode" {
				return p, nil
			}
			return "", errors.New("no")
		}, &out, &out)
		return out.String()
	}
	read := func(f string) string { b, _ := os.ReadFile(f); return string(b) }
	if out := do(); !strings.Contains(out, "would add hobb's note to "+codex) || read(codex) != "" {
		t.Errorf("plan: %s", out)
	}
	do("--yes")
	do("--yes")
	if got := read(codex); got != note || read(gemini) != "" {
		t.Errorf("%q, gemini %q", got, read(gemini))
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); err == nil {
		t.Error("OpenCode's notes were touched")
	}
	// Alone in the file, it takes the file with it.
	if do("--remove", "--yes"); read(codex) != "" {
		t.Errorf("%q", read(codex))
	}
	// A person's own text comes back as it was.
	const mine = "# Mine\n\nkeep this\n"
	if err := os.WriteFile(codex, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if do("--yes"); read(codex) != mine+"\n"+note {
		t.Errorf("%q", read(codex))
	}
	if do("--remove", "--yes"); read(codex) != mine {
		t.Errorf("%q", read(codex))
	}
	// Half a note is somebody's edit.
	half := mine + noteStart + "edited"
	if err := os.WriteFile(codex, []byte(half), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := do("--yes"); read(codex) != half || !strings.Contains(out, "has no end") {
		t.Errorf("%q %s", read(codex), out)
	}
}
