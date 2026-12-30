package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Erioluwa-dev/hobb"
)

// others are agents without hobb's plugin. All read the shared skills folder
// but agy. tools is how each adds an MCP server for the user, "%s" is hobb.
// notes, below the home folder, is what each always reads; a skill is only
// opened when the agent thinks of it.
var others = []struct {
	name     string
	programs []string
	tools    string
	notes    string
}{
	{"Codex", []string{"codex"}, "codex mcp add hobb -- %s mcp", ".codex/AGENTS.md"},
	{"Command Code", []string{"commandcode", "command-code", "cmdc"}, "commandcode mcp add --scope user hobb -- %s mcp", ".commandcode/AGENTS.md"},
	{"Mistral Vibe", []string{"vibe"}, "vibe mcp add hobb --transport stdio --command %s --arg mcp", ""},
	// Its notes are not touched: with a file of its own it no longer reads Claude's.
	{"OpenCode", []string{"opencode"}, "", ""},
	{"Gemini CLI", []string{"gemini"}, "gemini mcp add --scope user hobb %s mcp", ".gemini/GEMINI.md"},
	{"Antigravity", []string{"agy"}, "agy mcp add hobb %s mcp", ""},
}

const (
	noteStart = "<!-- hobb: written by hobb connect, taken out by hobb connect --remove -->\n"
	noteEnd   = "<!-- /hobb -->\n"
	advice    = "This machine is shared with other agents. Before a build, test suite, render or any other heavy or long command, run `hobb budget`, " +
		"then start it with `hobb run --mem <size> --cpus <n> -- <command>`, not with `nice`. It waits its turn. Not for a command that only waits for work done elsewhere. \"NOT started\" with exit 75 means no room yet. " +
		"If hobb cannot set the limits, `hobb run` warns and runs the command without a budget (uncapped). For a job that must not run uncapped, add `--require-limits`: it refuses before starting with exit 69, a setup failure and not a busy machine. " +
		"Do not silently retry a job that ran uncapped or failed to set limits; opt in with `--require-limits` when retrying it.\n"
	note = noteStart + advice + noteEnd
)

// withNote is text with our note at the end, or without it. ok is false when half
// of a note is there, which is somebody's edit.
func withNote(text string, want bool) (out string, ok bool) {
	before, rest, found := strings.Cut(text, noteStart)
	if found {
		_, after, whole := strings.Cut(rest, noteEnd)
		if !whole {
			return text, false
		}
		text = strings.TrimSuffix(before, "\n") + after
		if before != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
	}
	if !want {
		return text, true
	}
	if text != "" {
		text = strings.TrimSuffix(text, "\n") + "\n\n"
	}
	return text + note, true
}

// notesPlan is one file to change.
type notesPlan struct{ file, now, next string }

// planNotes looks at the notes of the agents that are here, or at all of them
// when taking ours out.
func planNotes(home string, want bool, look func(string) (string, error), stderr io.Writer) (plans []notesPlan) {
	for _, a := range others {
		here := !want || slices.ContainsFunc(a.programs, func(p string) bool { _, err := look(p); return err == nil })
		if a.notes == "" || !here {
			continue
		}
		file := filepath.Join(home, filepath.FromSlash(a.notes))
		b, err := os.ReadFile(file) // through a link, too: writing keeps the link
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "hobb: left %s alone: %v\n", file, err)
			continue
		}
		next, ok := withNote(string(b), want)
		if !ok {
			fmt.Fprintf(stderr, "hobb: left %s alone: hobb's note in it has no end\n", file)
			continue
		}
		if next != string(b) {
			plans = append(plans, notesPlan{file, string(b), next})
		}
	}
	return plans
}

func (p notesPlan) apply() error {
	if p.next == "" {
		return os.Remove(p.file) // held nothing but our note
	}
	if err := os.MkdirAll(filepath.Dir(p.file), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p.file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(p.next)
	return errors.Join(err, f.Close())
}

// skillHead is how a file is known to be some version of our skill.
const skillHead = "---\nname: hobb\n"

func connectCmd(args []string, stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "hobb"
	}
	return connect(args, home, exe, exec.LookPath, stdout, stderr)
}

// connect puts the skill where agents other than Claude Code look for it. Their
// own settings stay theirs: it only says what to run for the tools as well.
func connect(args []string, home, exe string, look func(string) (string, error), stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	remove := fs.Bool("remove", false, "take the skill away again")
	yes := fs.Bool("yes", false, "do it instead of only showing the plan")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "connect takes only --remove and --yes")
		return 2
	}
	file := filepath.Join(home, ".agents", "skills", "hobb", "SKILL.md")
	have, err := ourSkill(file)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	verb, done, act := "write", "wrote", func() error {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(hobb.Skill), 0o644)
	}
	if *remove {
		verb, done, act = "remove", "removed", func() error {
			if err := os.Remove(file); err != nil {
				return err
			}
			_ = os.Remove(filepath.Dir(file)) // stays when something else is in it
			return nil
		}
	}
	failed := 0
	for _, p := range planNotes(home, !*remove, look, stderr) {
		what := "add hobb's note to"
		if *remove {
			what = "take hobb's note out of"
		}
		if !*yes {
			fmt.Fprintf(stdout, "would %s %s\n", what, p.file)
		} else if err := p.apply(); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			failed = 1
		} else {
			fmt.Fprintf(stdout, "done: %s %s\n", what, p.file)
		}
	}
	switch {
	case *remove && have == "":
		fmt.Fprintln(stdout, "the skill is not installed")
		return failed
	case !*remove && have == hobb.Skill:
		fmt.Fprintf(stdout, "the skill is in place: %s\n", file)
	case !*yes:
		fmt.Fprintf(stdout, "would %s %s; add --yes to do it\n", verb, file)
	default:
		if err := act(); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s %s\n", done, file)
	}
	if *remove {
		return failed
	}
	fmt.Fprintln(stdout, "\nfound here:")
	found := false
	for _, a := range others {
		for _, p := range a.programs {
			if _, err := look(p); err != nil {
				continue
			}
			found = true
			switch {
			case a.name == "Antigravity":
				fmt.Fprintf(stdout, "  %s does not read that folder; give it the tools: %s\n", a.name, fmt.Sprintf(a.tools, exe))
			case a.tools == "":
				fmt.Fprintf(stdout, "  %s reads the skill\n", a.name)
			default:
				fmt.Fprintf(stdout, "  %s reads the skill; for the tools as well: %s\n", a.name, fmt.Sprintf(a.tools, exe))
			}
			break
		}
	}
	if !found {
		fmt.Fprintln(stdout, "  no agent but perhaps Claude Code, which has the plugin")
	}
	fmt.Fprint(stdout, "\nany other agent: put this into the file it takes its instructions from\n  "+advice)
	return failed
}

// ourSkill is what is at file now, "" for nothing. A file or link somebody else
// put there is an error.
func ourSkill(file string) (string, error) {
	st, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	b := []byte(nil)
	if st.Mode().IsRegular() {
		if b, err = os.ReadFile(file); err != nil {
			return "", err
		}
	}
	if !strings.HasPrefix(strings.ReplaceAll(string(b), "\r\n", "\n"), skillHead) {
		return "", fmt.Errorf("%s is not hobb's; leaving it alone", file)
	}
	return string(b), nil
}
