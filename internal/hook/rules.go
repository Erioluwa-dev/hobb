// Whether the agent's own permission rules let the line hobb adds run
// without a question. Without them a command the user already allowed would
// prompt, or be refused where nobody can answer.
package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// Settings reads Claude Code's permission rules. It never writes them.
type Settings struct {
	// UserDir holds the user's own settings; "" skips them.
	UserDir string
	Read    func(path string) ([]byte, error)
	Exists  func(path string) bool
}

// UserSettings is where this user's Claude Code reads its permission rules.
func UserSettings() Settings {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".claude")
		}
	}
	return Settings{UserDir: dir, Read: readFile, Exists: func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}}
}

// maxSettings is far above any real settings file.
const maxSettings = 4 << 20

// readFile reads a settings file without ever hanging the call: opening a pipe
// or a device could wait forever, so only an ordinary file is opened.
func readFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not an ordinary file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	if err == nil && len(b) > maxSettings {
		err = fmt.Errorf("%s is too large to be settings", path)
	}
	return b, err
}

type permissions struct {
	Permissions struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
		Ask   []string `json:"ask"`
	} `json:"permissions"`
}

// load reads one settings file. One that is not there holds no rules; any other
// failure is an error.
func (s Settings) load(path string) (f permissions, err error) {
	b, err := s.Read(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	err = json.Unmarshal(b, &f)
	return f, err
}

// unquote gives back the program and arguments the line quoted, apostrophes of
// their own included.
var unquote = strings.NewReplacer(`'\''`, "'", "'", "")

// Holds reports whether a deny or ask rule of a session in cwd may catch line,
// the line this call would add, in any mode. A settings file that is there but
// cannot be read or understood counts: it may hold such a rule.
func (s Settings) Holds(cwd, line string) bool {
	// The line, and its two commands as a rule may see them: with and without
	// the "!", the redirection and the quotes.
	forms := []string{line, "exit 75"}
	if i := strings.LastIndex(line, " || "); i >= 0 {
		enter := line[:i]
		bare := strings.TrimPrefix(enter, "! ")
		forms = append(forms, enter, bare, strings.TrimSuffix(bare, " </dev/null"))
	}
	for _, f := range forms {
		forms = append(forms, unquote.Replace(f))
	}
	user, project := s.files(cwd)
	for _, path := range append(user, project...) {
		f, err := s.load(path)
		if err != nil {
			return true
		}
		for _, r := range append(f.Permissions.Deny, f.Permissions.Ask...) {
			if slices.ContainsFunc(forms, ruleMatcher(r)) {
				return true
			}
		}
	}
	return false
}

// Rules are the two allow rules the line in front of a command needs.
func Rules(exe string) []string {
	return []string{"Bash(" + exe + " enter:*)", "Bash(exit 75)"}
}

// Allows reports whether both lines are allowed for a session in cwd, and no
// deny or ask rule catches either. Only the user's own files can allow: Claude
// Code ignores a project's allow rules in a folder the user has not trusted, and
// the line would prompt. A file that cannot be read or understood holds no rules.
func (s Settings) Allows(exe, cwd string) bool {
	var allow, hold []string
	user, project := s.files(cwd)
	for i, path := range append(user, project...) {
		f, err := s.load(path)
		if err != nil {
			continue
		}
		if i < len(user) {
			allow = append(allow, f.Permissions.Allow...)
		}
		hold = append(append(hold, f.Permissions.Deny...), f.Permissions.Ask...)
	}
	// The lines as a rule would see them, with the exe quoted and not.
	enter := " enter --session 00000000 --gate --background --wait 1s"
	quoted := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "'"
	lines := []string{exe + enter, quoted + enter, "exit 75"}
	if slices.ContainsFunc(hold, func(r string) bool { return slices.ContainsFunc(lines, ruleMatcher(r)) }) {
		return false
	}
	has := func(rules ...string) bool {
		return slices.ContainsFunc(allow, func(r string) bool { return slices.Contains(rules, r) })
	}
	all := has("Bash", "Bash(*)")
	return all || has("Bash("+exe+" enter:*)", "Bash("+exe+" enter *)") && has("Bash(exit 75)", "Bash(exit:*)", "Bash(exit *)")
}

// files are the user's settings, and those of the project: cwd and its parents
// up to the git root, or cwd alone outside a repository.
func (s Settings) files(cwd string) (user, project []string) {
	in := func(dirs ...string) (files []string) {
		for _, d := range dirs {
			files = append(files, filepath.Join(d, "settings.json"), filepath.Join(d, "settings.local.json"))
		}
		return files
	}
	if s.UserDir != "" {
		user = in(s.UserDir)
	}
	if filepath.IsAbs(cwd) {
		cwd = filepath.Clean(cwd)
		dirs := []string{filepath.Join(cwd, ".claude")}
		for d := cwd; ; d = filepath.Dir(d) {
			if d != cwd {
				dirs = append(dirs, filepath.Join(d, ".claude"))
			}
			if s.Exists(filepath.Join(d, ".git")) {
				break
			}
			if d == filepath.Dir(d) {
				dirs = dirs[:1]
				break
			}
		}
		project = in(dirs...)
	}
	return user, project
}

// ruleMatcher reports whether a deny or ask rule catches a command: * stands
// for anything, and a closing ":*" or " *" also for nothing at all.
func ruleMatcher(rule string) func(string) bool {
	if rule == "Bash" {
		return func(string) bool { return true }
	}
	pattern, bash := strings.CutPrefix(rule, "Bash(")
	pattern, closed := strings.CutSuffix(pattern, ")")
	if !bash || !closed {
		return func(string) bool { return false }
	}
	tail := ""
	for _, end := range []string{":*", " *"} {
		if p, found := strings.CutSuffix(pattern, end); found {
			pattern, tail = p, "( .*)?"
			break
		}
	}
	re := "(?s)^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + tail + "$"
	return regexp.MustCompile(re).MatchString
}
