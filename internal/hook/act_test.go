package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const exe = "/usr/local/bin/hobb"

// acting is a harness whose hook may rewrite commands.
type acting struct {
	*harness
	out   bytes.Buffer
	enter bool
	// noRules says the settings allow neither of the two lines; asked records
	// each time they were looked at.
	noRules bool
	asked   []string
	// held says a rule is against the line; lines records each one asked about.
	held  bool
	lines []string
}

func newActing(t *testing.T) *acting {
	a := &acting{harness: newHarness(t), enter: true}
	startSession(t, a.harness)
	return a
}

func (a *acting) run(t *testing.T, event map[string]any) string {
	t.Helper()
	a.out.Reset()
	if _, ok := event["session_id"]; !ok {
		event["session_id"] = sid
	}
	b, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	d := a.deps()
	d.Out, d.Exe, d.Enter = &a.out, exe, a.enter
	d.Allowed = func(cwd string) bool {
		a.asked = append(a.asked, cwd)
		return !a.noRules
	}
	d.Held = func(_, line string) bool {
		a.lines = append(a.lines, line)
		return a.held
	}
	_ = Handle(bytes.NewReader(b), d)
	return a.out.String()
}

func (a *acting) pre(t *testing.T, id string, input map[string]any) string {
	t.Helper()
	return a.run(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": id, "tool_input": input})
}

type output struct {
	HookSpecificOutput map[string]any `json:"hookSpecificOutput"`
}

// one reads exactly one JSON object and nothing else.
func one(t *testing.T, out string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var o output
	if err := dec.Decode(&o); err != nil || o.HookSpecificOutput == nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if dec.More() {
		t.Fatalf("more than one object: %q", out)
	}
	if strings.Contains(out, "permissionDecision") {
		t.Fatalf("decided a permission: %q", out)
	}
	return o.HookSpecificOutput
}

func TestPreToolUseWrapsAHeavyCommand(t *testing.T) {
	a := newActing(t)
	out := a.pre(t, "t1", map[string]any{"command": "go test ./... 2>&1", "description": "tests", "timeout": 600000, "later_field": []any{1.0, "x"}})
	if !strings.Contains(out, "2>&1") {
		t.Fatalf("shell characters escaped: %q", out)
	}
	got := one(t, out)
	if got["hookEventName"] != "PreToolUse" {
		t.Fatalf("%+v", got)
	}
	in := got["updatedInput"].(map[string]any)
	cmd := in["command"].(string)
	if !strings.HasPrefix(cmd, "! '"+exe+"' enter --session ") {
		t.Fatalf("command %q", cmd)
	}
	if !strings.Contains(cmd, "--wait 10s ") || strings.Contains(cmd, "--background") || !strings.HasSuffix(cmd, "\ngo test ./... 2>&1") {
		t.Fatalf("command %q", cmd)
	}
	if in["description"] != "tests" || in["timeout"] != 600000.0 || len(in["later_field"].([]any)) != 2 || len(in) != 4 {
		t.Fatalf("lost fields: %+v", in)
	}
}

func TestPreToolUseWaitFitsTheCall(t *testing.T) {
	a := newActing(t)
	for _, c := range []struct {
		input map[string]any
		want  []string
		not   string
	}{
		{map[string]any{"command": "make"}, []string{"--wait 10s "}, "--background"},
		{map[string]any{"command": "make", "timeout": 30000}, []string{"--wait 3s "}, "--background"},
		{map[string]any{"command": "make", "timeout": 1}, []string{"--wait 100ms "}, "--background"},
		{map[string]any{"command": "make", "run_in_background": true}, []string{"--background "}, "--wait"},
		{map[string]any{"command": "make", "run_in_background": true, "timeout": 100000}, []string{"--background ", "--wait 10s "}, "--wait 1m0s"},
	} {
		cmd := one(t, a.pre(t, "t", c.input))["updatedInput"].(map[string]any)["command"].(string)
		line, _, _ := strings.Cut(cmd, "\n")
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Errorf("%v: %q lacks %q", c.input, line, w)
			}
		}
		if strings.Contains(line, c.not) {
			t.Errorf("%v: %q has %q", c.input, line, c.not)
		}
	}
}

func TestPreToolUseSaysNothing(t *testing.T) {
	a := newActing(t)
	for _, c := range []string{"ls -la", "npm run dev", "echo $?; make", ""} {
		if out := a.pre(t, "t", map[string]any{"command": c}); out != "" {
			t.Errorf("%q: %q", c, out)
		}
	}
	a.enter = false
	if out := a.pre(t, "t", map[string]any{"command": "make"}); out != "" {
		t.Errorf("switched off: %q", out)
	}
	a.enter = true
	// A broken input must not break the call, and the mark is still kept.
	if out := a.run(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": "not an object"}); out != "" {
		t.Errorf("%q", out)
	}
	if n := len(a.sessions(t)[0].Marks); n != 6 {
		t.Fatalf("%d marks", n)
	}
}

func TestFailedCallClosesItsMark(t *testing.T) {
	a := newActing(t)
	a.pre(t, "t1", map[string]any{"command": "false"})
	a.now = time.UnixMilli(3000)
	if out := a.run(t, map[string]any{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "t1", "error": "Exit code 1"}); out != "" {
		t.Fatalf("%q", out)
	}
	if m := a.sessions(t)[0].Marks[0]; !m.Done.Equal(time.UnixMilli(3000)) {
		t.Fatalf("mark still open: %+v", m)
	}
}

func TestSessionStartSaysWhatHappensByItself(t *testing.T) {
	a := newActing(t)
	for _, source := range []string{"startup", "resume", "clear", "compact"} {
		out := a.run(t, map[string]any{"hook_event_name": "SessionStart", "source": source, "cwd": wtA})
		if n := strings.Count(out, "\n"); n < 1 || n > 3 || !strings.Contains(out, "75") || !strings.Contains(out, "capped") {
			t.Errorf("%s: %q", source, out)
		}
	}
	if out := a.run(t, map[string]any{"hook_event_name": "SessionStart", "source": "other", "cwd": wtA}); out != "" {
		t.Errorf("%q", out)
	}
	a.enter = false
	if out := a.run(t, map[string]any{"hook_event_name": "SessionStart", "source": "startup", "cwd": wtA}); out != "" {
		t.Errorf("switched off: %q", out)
	}
}
