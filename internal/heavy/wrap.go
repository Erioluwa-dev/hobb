package heavy

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// busy is the exit status a command that was not started ends with.
const busy = "75"

var (
	sessionID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	// What a command reads from the one before it, which a prelude would change.
	previous = regexp.MustCompile(`\$\?|\$\{[#!]?\?|PIPESTATUS|\$_([^A-Za-z0-9_]|$)|\$\{_\}|!!`)
)

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Prelude is the line that moves the calling shell under limits. With --gate,
// enter succeeds only to say "no room, try later": a missing, old or crashing
// enter lets the command run. The line reads no variable, because an agent's
// permission check refuses a command whose variables it cannot follow.
func Prelude(exe, session string, background bool, wait time.Duration) string {
	line := "! " + quote(exe) + " enter --session " + quote(session) + " --gate"
	if background {
		line += " --background"
	}
	if wait > 0 {
		line += " --wait " + wait.String()
	}
	return line + " </dev/null || exit " + busy
}

// Wrap puts the prelude on its own line before command, which it leaves as it
// was. It refuses when that would be unsafe or has been done already.
func Wrap(command, exe, session string, background bool, wait time.Duration) (string, bool) {
	// exe is a Unix path wherever the shell is, even in tests run on Windows.
	if !path.IsAbs(exe) && !filepath.IsAbs(exe) || !sessionID.MatchString(session) {
		return "", false
	}
	line, _, _ := strings.Cut(command, "\n")
	if strings.Contains(line, " enter --session ") && strings.HasSuffix(line, "exit "+busy) {
		return "", false
	}
	r := split(command)
	for _, p := range r.parts {
		if len(p.words) > 1 && path.Base(p.words[0]) == "hobb" && p.words[1] == "enter" {
			return "", false
		}
	}
	// The first pipeline reads what came before the line, in every command of
	// it; where it ends is only sure without a compound command. LINENO counts
	// the line wherever it is read.
	first := command[:r.pipeEnd]
	if r.compound {
		first = command
	}
	if previous.MatchString(first) || strings.Contains(command, "LINENO") {
		return "", false
	}
	return Prelude(exe, session, background, wait) + "\n" + command, true
}
