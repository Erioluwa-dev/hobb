package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/heavy"
)

func TestPreToolUseWrapsOnlyWhereTheLineIsAllowed(t *testing.T) {
	a := newActing(t)
	a.noRules = true
	heavy := func(mode string) string {
		return a.run(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "t", "cwd": wtA,
			"permission_mode": mode, "tool_input": map[string]any{"command": "make"}})
	}
	for _, mode := range []string{"default", "acceptEdits", "plan", "dontAsk", "something-new", ""} {
		if out := heavy(mode); out != "" {
			t.Errorf("%q wrapped without rules: %q", mode, out)
		}
	}
	a.asked = nil
	for _, mode := range []string{"bypassPermissions", "auto"} {
		if out := heavy(mode); !strings.Contains(out, " enter --session ") {
			t.Errorf("%q: %q", mode, out)
		}
	}
	if len(a.asked) != 0 {
		t.Errorf("settings read though nothing can prompt: %v", a.asked)
	}
	a.noRules = false
	if out := heavy("default"); !strings.Contains(out, " enter --session ") {
		t.Errorf("rules in force: %q", out)
	}
	if len(a.asked) != 1 || a.asked[0] != wtA {
		t.Errorf("asked about %v", a.asked)
	}
	a.asked = nil
	a.pre(t, "t", map[string]any{"command": "ls -la"})
	if len(a.asked) != 0 {
		t.Errorf("a light command read the settings: %v", a.asked)
	}
}

func TestSessionStartNamesTheRulesWhenNothingIsCapped(t *testing.T) {
	a := newActing(t)
	a.noRules = true
	start := map[string]any{"hook_event_name": "SessionStart", "source": "startup", "cwd": wtA}
	out := a.run(t, start)
	first, _, _ := strings.Cut(out, "\n")
	for _, w := range []string{"not capped", "in your user settings", "Bash(" + exe + " enter:*)", "Bash(exit 75)"} {
		if !strings.Contains(first, w) {
			t.Errorf("%q lacks %q", first, w)
		}
	}
	if strings.Contains(out, "start by themselves") {
		t.Errorf("claims to cap: %q", out)
	}
	start["permission_mode"] = "bypassPermissions"
	if out := a.run(t, start); !strings.Contains(out, "start by themselves") {
		t.Errorf("%q", out)
	}
}

func TestSettingsRules(t *testing.T) {
	enter, exit := "Bash("+exe+" enter:*)", "Bash(exit 75)"
	rules := func(kind string, r ...string) string {
		b, err := json.Marshal(map[string]any{"permissions": map[string]any{kind: r}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	allow := func(r ...string) string { return rules("allow", r...) }
	both := allow(enter, exit)
	for name, c := range map[string]struct {
		files map[string]string
		want  bool
	}{
		"no files":        {nil, false},
		"user settings":   {map[string]string{"cfg/settings.json": both}, true},
		"both user files": {map[string]string{"cfg/settings.json": allow(enter), "cfg/settings.local.json": allow(exit)}, true},
		// Project allow rules are ignored in a folder the user has not trusted.
		"split over two files":     {map[string]string{"cfg/settings.local.json": allow(enter), "repo/.claude/settings.json": allow(exit)}, false},
		"project local":            {map[string]string{"repo/.claude/settings.local.json": both}, false},
		"parent up to the root":    {map[string]string{"repo/sub/.claude/settings.json": allow(enter), "repo/.claude/settings.json": allow(exit)}, false},
		"all of Bash, by project":  {map[string]string{"repo/.claude/settings.json": allow("Bash")}, false},
		"above the git root":       {map[string]string{".claude/settings.json": both}, false},
		"deny above the git root":  {map[string]string{"cfg/settings.json": both, ".claude/settings.json": rules("deny", "Bash")}, true},
		"only one":                 {map[string]string{"cfg/settings.json": allow(enter)}, false},
		"other exe":                {map[string]string{"cfg/settings.json": allow("Bash(/other/hobb enter:*)", exit)}, false},
		"all of Bash":              {map[string]string{"cfg/settings.json": allow("Bash")}, true},
		"Bash(*)":                  {map[string]string{"cfg/settings.json": allow("Bash(*)")}, true},
		"space star":               {map[string]string{"cfg/settings.json": allow("Bash("+exe+" enter *)", exit)}, true},
		"denied":                   {map[string]string{"cfg/settings.json": both, "repo/.claude/settings.json": rules("deny", "Bash(exit:*)")}, false},
		"asked":                    {map[string]string{"cfg/settings.json": both, "repo/.claude/settings.json": rules("ask", enter)}, false},
		"denied by a wildcard":     {map[string]string{"cfg/settings.json": both, "cfg/settings.local.json": rules("deny", "Bash(*hobb*)")}, false},
		"ask for every command":    {map[string]string{"cfg/settings.json": both, "cfg/settings.local.json": rules("ask", "Bash")}, false},
		"an unrelated deny":        {map[string]string{"cfg/settings.json": both, "cfg/settings.local.json": rules("deny", "Bash(rm:*)", "Read(*)")}, true},
		"malformed":                {map[string]string{"cfg/settings.json": "{"}, false},
		"malformed beside a good":  {map[string]string{"cfg/settings.json": "[]", "cfg/settings.local.json": both}, true},
		"another shape of the key": {map[string]string{"cfg/settings.json": `{"permissions":{"allow":"Bash"}}`}, false},
	} {
		dir := t.TempDir()
		for _, d := range []string{"repo/.git", "repo/sub"} {
			if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for f, content := range c.files {
			p := filepath.Join(dir, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := Settings{UserDir: filepath.Join(dir, "cfg"), Read: os.ReadFile, Exists: exists}
		if got := s.Allows(exe, filepath.Join(dir, "repo", "sub")); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Holds looks at the line as this call generates it, and takes a settings file
// it cannot understand for a rule against it.
func TestSettingsHold(t *testing.T) {
	line := "! '" + exe + "' enter --session 'abcd1234-ef56' --gate --background --wait 3s </dev/null || exit 75"
	deny := func(r string) string {
		b, err := json.Marshal(map[string]any{"permissions": map[string]any{"deny": []string{r}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, c := range map[string]struct {
		file, content string
		want          bool
	}{
		"no files":            {"", "", false},
		"only allow rules":    {"cfg/settings.json", `{"permissions":{"allow":["Bash"]}}`, false},
		"unrelated deny":      {"cfg/settings.json", deny("Bash(rm:*)"), false},
		"the background flag": {"cfg/settings.json", deny("Bash(*--background*)"), true},
		"this wait":           {"repo/.claude/settings.json", deny("Bash(*--wait 3s*)"), true},
		"another wait":        {"cfg/settings.json", deny("Bash(*--wait 1s*)"), false},
		"the quoted session":  {"cfg/settings.json", deny("Bash(*'abcd1234-ef56'*)"), true},
		"the bare session":    {"cfg/settings.json", deny("Bash(*--session abcd1234-ef56 *)"), true},
		"the program":         {"repo/.claude/settings.local.json", deny("Bash(" + exe + " enter:*)"), true},
		"the program, quoted": {"cfg/settings.json", deny("Bash('" + exe + "' enter *)"), true},
		"input redirection":   {"cfg/settings.json", deny("Bash(*</dev/null)"), true},
		"the exit":            {"cfg/settings.local.json", deny("Bash(exit:*)"), true},
		"ask":                 {"cfg/settings.json", `{"permissions":{"ask":["Bash"]}}`, true},
		"malformed user":      {"cfg/settings.json", "{", true},
		"malformed project":   {"repo/.claude/settings.json", "[]", true},
		"another shape":       {"cfg/settings.json", `{"permissions":{"deny":"Bash"}}`, true},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "repo", ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		if c.file != "" {
			p := filepath.Join(dir, c.file)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := Settings{UserDir: filepath.Join(dir, "cfg"), Read: os.ReadFile, Exists: exists}
		if got := s.Holds(filepath.Join(dir, "repo"), line); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	unreadable := Settings{UserDir: t.TempDir(), Exists: exists,
		Read: func(string) ([]byte, error) { return nil, os.ErrPermission }}
	if !unreadable.Holds("", line) {
		t.Error("a file that cannot be read holds nothing back")
	}
}

// Auto and bypass modes need no allow rule, but a deny or ask rule still counts.
func TestPreToolUseHeldBackInEveryMode(t *testing.T) {
	a := newActing(t)
	a.held = true
	for _, mode := range []string{"bypassPermissions", "auto", "default"} {
		a.lines = nil
		out := a.run(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "t", "cwd": wtA,
			"permission_mode": mode, "tool_input": map[string]any{"command": "make", "run_in_background": true}})
		want := "! '" + exe + "' enter --session '" + sid + "' --gate --background </dev/null || exit 75"
		if out != "" || len(a.lines) != 1 || a.lines[0] != want {
			t.Errorf("%q: out %q, asked about %q", mode, out, a.lines)
		}
	}
	a.lines = nil
	a.pre(t, "t", map[string]any{"command": "ls -la"})
	if len(a.lines) != 0 {
		t.Errorf("a light command read the settings: %q", a.lines)
	}
}

func TestSettingsOutsideARepository(t *testing.T) {
	var read []string
	s := Settings{
		Read:   func(p string) ([]byte, error) { read = append(read, filepath.ToSlash(p)); return nil, os.ErrPermission },
		Exists: func(string) bool { return false },
	}
	dir := t.TempDir()
	if s.Allows(exe, dir) {
		t.Fatal("unreadable files allowed the line")
	}
	// With no git root only the folder itself counts, and no user folder is
	// guessed.
	want := filepath.ToSlash(dir) + "/.claude/settings"
	if len(read) != 2 || read[0] != want+".json" || read[1] != want+".local.json" {
		t.Fatalf("read %v", read)
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// A SessionStart carries no permission mode, so without the rules the line
// must hold in every mode.
func TestSessionStartWithoutAModeSaysBothTruths(t *testing.T) {
	a := newActing(t)
	a.noRules = true
	start := map[string]any{"cwd": wtA, "hook_event_name": "SessionStart", "session_id": sid,
		"source": "startup", "transcript_path": "/t.jsonl"}
	first, _, _ := strings.Cut(a.run(t, start), "\n")
	for _, w := range []string{"capped by themselves", "auto and bypass modes", "other modes", "not capped", "Bash(" + exe + " enter:*)", "Bash(exit 75)"} {
		if !strings.Contains(first, w) {
			t.Errorf("%q lacks %q", first, w)
		}
	}
	a.noRules = false
	if out := a.run(t, start); !strings.Contains(out, "start by themselves") {
		t.Errorf("rules in force: %q", out)
	}
}

// A rule names the program as it is on disk, apostrophes included.
func TestSettingsSeeAProgramWithAnApostrophe(t *testing.T) {
	const bin = "/home/o'brien/bin/hobb"
	line, ok := heavy.Wrap("make", bin, "abcd1234-ef56", false, 0)
	if !ok {
		t.Fatal("not wrapped")
	}
	line, _, _ = strings.Cut(line, "\n")
	quoted := `'/home/o'\''brien/bin/hobb'`
	for _, rule := range []string{"Bash(" + bin + " enter:*)", "Bash(" + quoted + " enter:*)"} {
		b, err := json.Marshal(map[string]any{"permissions": map[string]any{
			"allow": []string{"Bash"}, "deny": []string{rule},
		}})
		if err != nil {
			t.Fatal(err)
		}
		s := Settings{UserDir: t.TempDir(), Read: os.ReadFile, Exists: exists}
		if err := os.WriteFile(filepath.Join(s.UserDir, "settings.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if !s.Holds("", line) {
			t.Errorf("Holds misses %s", rule)
		}
		if s.Allows(bin, "") {
			t.Errorf("Allows misses %s", rule)
		}
	}
}

// A file too large to be real settings is not read whole.
func TestUserSettingsReadOnlySoMuch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	body := "{}" + strings.Repeat(" ", 5<<20)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if !UserSettings().Holds("", "make") {
		t.Error("an oversized file was read and trusted")
	}
}
