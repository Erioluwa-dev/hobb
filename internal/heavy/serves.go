package heavy

import (
	"path"
	"slices"
	"strings"
)

// Serves reports whether the command line of one running process surely is a
// dev server or watcher. When unsure it says no. It reads words, not shell
// syntax: a process's arguments are not a script.
func Serves(cmdline string) bool { return process(cmdline).serves }

// Job reports whether the command line of one running process surely is a
// heavy job: a render, encode, build, install or test run.
func Job(cmdline string) bool {
	v := process(cmdline)
	return !v.veto && v.kind != ""
}

func process(cmdline string) verdict {
	w := strings.Fields(strings.ReplaceAll(strings.ReplaceAll(cmdline, `\`, "/"), `"`, ""))
	if len(w) == 0 {
		return verdict{}
	}
	w[0] = strings.TrimSuffix(w[0], ".exe")
	switch path.Base(w[0]) {
	case "node", "nodejs", "bun":
		// A tool installed from npm runs as node with the tool's script.
		script, rest := first(w[1:])
		if strings.Contains(script, "/node_modules/") || strings.Contains(script, "/.bin/") {
			name := path.Base(script)
			switch ext := path.Ext(name); ext {
			case ".js", ".cjs", ".mjs":
				name = strings.TrimSuffix(name, ext)
			}
			name = strings.TrimSuffix(name, "-cli") // npm-cli.js
			if slices.Contains(runnable, name) || name == "npm" || name == "pnpm" || name == "yarn" {
				return tool(name, rest)
			}
		}
	}
	return simple(w, 0)
}
