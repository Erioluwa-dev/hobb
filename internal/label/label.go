// Package label makes a safe, short name for a program without retaining its arguments.
package label

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// program is what a name may look like; anything else, such as TOKEN=x or a
// title a program gave itself, may not be a name at all.
var program = regexp.MustCompile(`^[A-Za-z0-9._+@-]{1,40}$`)

// From returns the executable basename and, for common tools, their subcommand.
// Any other word may be a name someone gave: a script, a package, a target.
func From(command string) string {
	words := strings.Fields(command)
	if len(words) == 0 {
		return "unknown"
	}
	base := strings.TrimSuffix(filepath.Base(strings.Trim(words[0], `"`)), ":")
	if !program.MatchString(base) {
		return "unknown"
	}
	if len(words) > 1 && slices.Contains(kinds[base], words[1]) {
		return base + " " + words[1]
	}
	return base
}

// Shell is the kind of a job that is nothing but a shell.
const Shell = "shell"

// kinds are all the words Kind can answer with, by program. Those with verbs
// answer "program verb" for the listed ones.
var kinds = map[string][]string{
	"go": {"build", "test", "run", "vet"}, "cargo": {"build", "test", "run", "check", "clippy"},
	"npm": {"install", "ci", "test", "run"}, "pnpm": {"install", "test", "run"}, "yarn": {"install", "test", "run"}, "bun": {"install", "test", "run"},
	"docker": {"build", "run"}, "node": nil, "npx": nil, "deno": nil, "python": nil, "pytest": nil, "make": nil, "git": nil,
	"rustc": nil, "gcc": nil, "clang": nil, "java": nil, "tsc": nil, "vite": nil, "webpack": nil, "esbuild": nil,
	"chrome": nil, "chromium": nil, "ffmpeg": nil, "blender": nil, "claude": nil, "codex": nil,
}

// Kind sorts a command into a fixed list, "other" for the rest, so it can be
// kept without telling what the command was.
func Kind(command string) string {
	name, verb, _ := strings.Cut(From(command), " ")
	if strings.HasPrefix(name, "python") {
		name = "python"
	}
	switch strings.TrimPrefix(name, "-") {
	case "bash", "sh", "zsh", "dash", "fish", "timeout", "env", "nohup", "setsid", "tmux":
		return Shell
	}
	if _, ok := kinds[name]; !ok {
		return "other"
	}
	if verb != "" {
		return name + " " + verb
	}
	return name
}
