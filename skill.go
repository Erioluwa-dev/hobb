// Package hobb holds what the program carries with it.
package hobb

import _ "embed"

// Skill teaches an agent to use hobb. The plugin ships the same file.
//
//go:embed plugin/skills/hobb/SKILL.md
var Skill string
