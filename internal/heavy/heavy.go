// Package heavy says whether a shell command is a job heavy enough to run
// under limits, and writes the line that puts it there. It only reads text.
package heavy

import (
	"path"
	"slices"
	"strings"
)

// Heavy reports whether command surely starts a render, encode, build, install
// or test run, and names the kind, e.g. "go test". When unsure it says no.
func Heavy(command string) (kind string, ok bool) {
	v := judge(command, 0)
	if v.veto {
		return "", false
	}
	return v.kind, v.kind != ""
}

type verdict struct {
	kind string
	// veto marks a command that must not be limited as a whole: it starts a
	// server or watcher, or hands work to somewhere else.
	veto bool
	// serves narrows veto to the server or watcher itself.
	serves bool
}

var (
	veto   = verdict{veto: true}
	server = verdict{veto: true, serves: true}
)

func judge(command string, depth int) verdict {
	var out verdict
	for _, p := range split(command).parts {
		v := simple(p.words, depth)
		out.veto = out.veto || v.veto
		if p.sure && out.kind == "" {
			out.kind = v.kind
		}
	}
	return out
}

func assignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	name = strings.TrimSuffix(name, "+")
	if !ok || name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	return strings.Trim(name, "_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == ""
}

// options drops the leading flags of w; those listed in valued take the next word.
func options(w []string, valued ...string) []string {
	for len(w) > 0 && strings.HasPrefix(w[0], "-") {
		n := 1
		if slices.Contains(valued, w[0]) {
			n = 2
		}
		w = w[min(n, len(w)):]
	}
	return w
}

func has(args []string, flags ...string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return slices.Contains(flags, a) })
}

// Commands whose arguments only talk about other commands.
var talkers = []string{"echo", "printf", "grep", "egrep", "rg", "cat", "git", "sed", "awk", "which", "man", "ls", "find"}

// Program is args from the program they really start on: without variables set in
// front of it, and wrappers such as env, nice and time. Empty when there is none.
func Program(args []string) []string {
	w := args
	for len(w) > 0 {
		if assignment(w[0]) {
			w = w[1:]
			continue
		}
		args := w[1:]
		switch path.Base(w[0]) {
		case "env":
			w = options(args, "-u", "--unset", "-C", "--chdir")
		case "nice":
			w = options(args, "-n", "--adjustment")
		case "ionice":
			w = options(args, "-c", "-n")
		case "time":
			w = options(args, "-o", "-f")
		case "timeout":
			w = options(args, "-k", "--kill-after", "-s", "--signal")
			w = w[min(1, len(w)):] // the duration
		case "nohup", "stdbuf":
			w = options(args, "-i", "-o", "-e")
		case "exec":
			w = options(args, "-a")
		case "command":
			if has(args, "-v", "-V") {
				return nil
			}
			w = options(args)
		default:
			return w
		}
	}
	return nil
}

// simple judges one simple command, looking through wrappers.
func simple(w []string, depth int) verdict {
	if w = Program(w); len(w) == 0 {
		return verdict{}
	}
	switch name := path.Base(w[0]); name {
	case "bash", "sh", "zsh", "dash":
		return script(w[1:], depth)
	default:
		return tool(name, w[1:])
	}
}

// script judges the string of `bash -c`, one level deep.
func script(args []string, depth int) verdict {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			break
		}
		if !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			if depth == 0 && i+1 < len(args) {
				return judge(args[i+1], depth+1)
			}
			break
		}
	}
	return verdict{}
}
