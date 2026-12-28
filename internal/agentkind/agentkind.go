// Package agentkind knows the coding agents by the programs they run as.
package agentkind

import (
	"path/filepath"
	"slices"
	"strings"
)

// names are what an agent's own process is called, by agent.
var names = map[string][]string{
	"claude": {"claude"}, "codex": {"codex"}, "opencode": {"opencode"}, "agy": {"agy"}, "gemini": {"gemini"}, "aider": {"aider"},
	"vibe": {"vibe"},
	// Its short name is cmd, which is also Windows' shell, so that never counts.
	"commandcode": {"commandcode", "command-code", "cmdc"},
}

// packages are the npm packages of agents that run on node, bun or deno.
var packages = [][2]string{
	{"@anthropic-ai/claude-code", "claude"}, {"@openai/codex", "codex"}, {"opencode-ai", "opencode"}, {"@google/gemini-cli", "gemini"},
	{"node_modules/command-code", "commandcode"},
}

// Name is the agent whose process is called name, or "".
func Name(name string) string {
	for agent, all := range names {
		if slices.Contains(all, name) {
			return agent
		}
	}
	return ""
}

// Script is the agent a JS runtime runs with this script, or "". A command
// installed by npm is a link, whose name alone may say nothing.
func Script(path string) string {
	if a := inPackage(path); a != "" || !filepath.IsAbs(path) {
		return a
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return inPackage(real)
}

func inPackage(path string) string {
	path = strings.ReplaceAll(path, `\`, "/") + "/"
	for _, p := range packages {
		if strings.Contains(path, p[0]+"/") {
			return p[1]
		}
	}
	return ""
}
