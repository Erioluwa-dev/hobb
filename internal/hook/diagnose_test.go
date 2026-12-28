package hook

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/notice"
	"github.com/Erioluwa-dev/hobb/internal/oom"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// diagnosing is a harness whose hook may also diagnose and deliver notes.
type diagnosing struct {
	*acting
	notes  string
	kills  []oom.Kill
	asked  int
	scopes map[int32]string
	// envs is what each process's environment names; a pid not in it is one
	// whose environment cannot be read.
	envs map[int32][]string
}

func newDiagnosing(t *testing.T) *diagnosing {
	a := &diagnosing{acting: newActing(t), scopes: map[int32]string{}, envs: map[int32][]string{}}
	a.notes = filepath.Join(filepath.Dir(a.path), "notices.jsonl")
	return a
}

func (a *diagnosing) run(t *testing.T, event map[string]any) string {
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
	d.Out, d.Exe, d.Enter, d.NoticePath = &a.out, exe, a.enter, a.notes
	d.Kills = func(time.Time) ([]oom.Kill, error) { a.asked++; return a.kills, nil }
	d.ScopeOf = func(pid int32) (string, bool) { id, ok := a.scopes[pid]; return id, ok }
	d.EnvSessions = func(pid int32) []string { return a.envs[pid] }
	_ = Handle(bytes.NewReader(b), d)
	return a.out.String()
}

func (a *diagnosing) pre(t *testing.T, id string, input map[string]any) string {
	t.Helper()
	return a.run(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": id, "tool_input": input})
}

// succeeded runs one call that ended well and returns what was printed.
func (a *diagnosing) succeeded(t *testing.T, command, stdout string) string {
	t.Helper()
	a.pre(t, "t1", map[string]any{"command": command})
	a.now = a.now.Add(time.Second)
	return a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "t1",
		"tool_input":    map[string]any{"command": command},
		"tool_response": map[string]any{"stdout": stdout, "stderr": ""}})
}

// failed runs one failed call and returns what the agent is told.
func (a *diagnosing) failed(t *testing.T, command, errText string) string {
	t.Helper()
	a.pre(t, "t1", map[string]any{"command": command})
	a.now = a.now.Add(time.Second)
	out := a.run(t, map[string]any{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "t1",
		"tool_input": map[string]any{"command": command}, "error": errText})
	if out == "" {
		return ""
	}
	got := one(t, out)
	if got["hookEventName"] != "PostToolUseFailure" {
		t.Fatalf("%+v", got)
	}
	return got["additionalContext"].(string)
}

func TestAPortInAFileThatWasReadIsNotTaken(t *testing.T) {
	a := newDiagnosing(t)
	for _, line := range []string{
		`	const busy = "Exit code 1\nError: listen EADDRINUSE: address already in use :::3000"`,
		`internal/hook/diagnose_test.go:86:// EADDRINUSE: address already in use :::3000`,
		`src/server.ts-12-  // port 3000 is already in use`,
	} {
		if got := a.failed(t, "grep -rn x . && false", "Exit code 1\n"+line); strings.Contains(got, "3000") {
			t.Errorf("%s: %q", line, got)
		}
	}
	for _, line := range []string{
		"Error: listen EADDRINUSE: address already in use 127.0.0.1:3000",
		"2026/12/26 12:00:00 listen tcp :3000: bind: address already in use",
		"main.go:12: listen tcp :3000: bind: address already in use\nlisten tcp :3000: bind: address already in use",
	} {
		if got := a.failed(t, "node app.js", "Exit code 1\n"+line); !strings.Contains(got, "3000") {
			t.Errorf("%s: missed, %q", line, got)
		}
	}
}

func TestPortTakenSaysWhose(t *testing.T) {
	const busy = "Exit code 1\nError: listen EADDRINUSE: address already in use :::3000"
	for name, c := range map[string]struct {
		setup func(t *testing.T, a *diagnosing)
		want  []string
	}{
		"own": {func(t *testing.T, a *diagnosing) {
			a.snap.add(40, 13, 500, "node", wtA, "node server.js")
			a.snap.ports = map[int32][]uint32{40: {3000}}
		}, []string{"3000", "this session", "pid 40", "reuse", "hobb ask :3000"}},
		"another": {func(t *testing.T, a *diagnosing) {
			if err := a.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart"}`); err != nil {
				t.Fatal(err)
			}
			a.snap.add(50, 45, 500, "node", wtB, "node server.js")
			a.snap.ports = map[int32][]uint32{50: {3000}}
			a.scopes[50] = sid2
		}, []string{"session 99887766", "(a)", "hobb ask :3000", "another port"}},
		"nobody's": {func(t *testing.T, a *diagnosing) {
			a.snap.add(60, 1, 500, "postgres", "/var/lib", "postgres")
			a.snap.ports = map[int32][]uint32{60: {3000}}
		}, []string{"no agent session", "postgres", "another port"}},
		"gone": {func(t *testing.T, a *diagnosing) {}, []string{"nothing", "3000"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newDiagnosing(t)
			c.setup(t, a)
			got := a.failed(t, "node app.js", busy)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
		})
	}
}

// A server started with & in a folder outside git is detached from the agent
// and has no record; its environment still names the session.
func TestPortHolderIsNamedByItsEnvironment(t *testing.T) {
	const unrecorded = "ffff0000-0000-4000-8000-000000000009"
	own := "this session started earlier"
	for name, c := range map[string]struct {
		envs  []string
		setup func(t *testing.T, a *diagnosing)
		want  string
	}{
		"own":        {envs: []string{sid}, want: own},
		"unreadable": {want: "no agent session"},
		"another's": {envs: []string{sid2}, setup: func(t *testing.T, a *diagnosing) {
			if err := a.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart"}`); err != nil {
				t.Fatal(err)
			}
		}, want: "another agent: session 99887766 (a)"},
		"unrecorded": {envs: []string{unrecorded}, want: "another agent: session ffff0000."},
		// Nested agents leave both ids; the caller's own is enough.
		"both agents'": {envs: []string{unrecorded, sid}, want: own},
		"hostile":      {envs: []string{"a\x1b[2J"}, want: "another agent: session a [2J."},
		"scope first": {envs: []string{sid}, setup: func(t *testing.T, a *diagnosing) {
			a.scopes[60] = unrecorded
		}, want: "session ffff0000"},
		"recorded launch first": {envs: []string{sid}, setup: func(t *testing.T, a *diagnosing) {
			e := session.Event{Kind: session.Launch, Time: a.now, Session: sid2, Root: 60, RootCreated: 500, Proven: true}
			if err := session.Append(a.path, e); err != nil {
				t.Fatal(err)
			}
		}, want: "session 99887766"},
		// A record inferred from the worktree is a guess, not a launch.
		"environment over a guess": {envs: []string{sid}, setup: func(t *testing.T, a *diagnosing) {
			recordLaunch(t, a.harness, sid2, 60, 500)
		}, want: own},
	} {
		t.Run(name, func(t *testing.T) {
			a := newDiagnosing(t)
			a.snap.add(60, 1, 500, "node", "/tmp/new", "node server.js")
			a.snap.ports = map[int32][]uint32{60: {3000}}
			if c.envs != nil {
				a.envs[60] = c.envs
			}
			if c.setup != nil {
				c.setup(t, a)
			}
			got := a.failed(t, "node app.js", "Exit code 1\nError: listen EADDRINUSE: address already in use :::3000")
			if !strings.Contains(got, c.want) || strings.ContainsRune(got, 0x1b) {
				t.Errorf("%q lacks %q", got, c.want)
			}
		})
	}
}

func TestPortNumberForms(t *testing.T) {
	for _, c := range []struct{ command, text, want string }{
		{"x", "listen tcp 127.0.0.1:8080: bind: address already in use", "8080"},
		{"x", "Port 5173 is already in use", "5173"},
		{"x", "Bind for 0.0.0.0:5432 failed: port is already allocated", "5432"},
		{"python3 -m http.server 8000", "OSError: [Errno 98] Address already in use", "8000"},
		{"serve --port=4000", "Error: EADDRINUSE", "4000"},
		{"x", "OSError: [Errno 98] Address already in use", ""},
		{"x", "Port 5173 is in use, trying another one", ""},
	} {
		a := newDiagnosing(t)
		got := a.failed(t, c.command, c.text)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, "ort "+c.want) {
			t.Errorf("%q %q: %q", c.command, c.text, got)
		}
	}
}

// A successful call that only mentions the words, with no port beside them,
// says nothing.
func TestSuccessWithoutAPortIsQuiet(t *testing.T) {
	a := newDiagnosing(t)
	a.pre(t, "t1", map[string]any{"command": "serve -p 4000"})
	out := a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "t1",
		"tool_input":    map[string]any{"command": "serve -p 4000"},
		"tool_response": map[string]any{"stdout": "// handles EADDRINUSE", "stderr": ""}})
	if out != "" {
		t.Fatal(out)
	}
}

func TestMemoryKillIsExplainedOnlyWithProof(t *testing.T) {
	mine := "/hobb.slice/hobb-" + sid + "-0a1b2c3d.scope"
	other := "/hobb.slice/hobb-" + sid2 + "-0a1b2c3d.scope"
	at := time.UnixMilli(markMs + 500)
	kill := func(group, limit string, pid int) oom.Kill {
		return oom.Kill{At: at, Pid: pid, Program: "ffmpeg\x1b[2J", RSS: 3 << 30, Group: group, Limit: limit}
	}
	for name, c := range map[string]struct {
		kills []oom.Kill
		want  []string
	}{
		"own cap":       {[]oom.Kill{kill(mine, mine, 7)}, []string{"ffmpeg", "3.0 GiB", "this job's own cap", "smaller"}},
		"shared cap":    {[]oom.Kill{kill(mine, "/hobb.slice", 7)}, []string{"shared by all heavy jobs"}},
		"machine":       {[]oom.Kill{kill(mine, "", 7)}, []string{"whole machine"}},
		"by job pid":    {[]oom.Kill{kill("/user.slice/x.scope", "/", 40)}, []string{"whole machine"}},
		"someone else":  {[]oom.Kill{kill(other, other, 7)}, nil},
		"too late":      {[]oom.Kill{{At: at.Add(time.Hour), Pid: 7, Group: mine}}, nil},
		"too early":     {[]oom.Kill{{At: time.UnixMilli(1), Pid: 7, Group: mine}}, nil},
		"nothing found": {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			a := newDiagnosing(t)
			recordLaunch(t, a.harness, sid, 40, 500)
			a.kills = c.kills
			got := a.failed(t, "ffmpeg -i a b.mp4", "Exit code 137\nKilled")
			if c.want == nil && got != "" || strings.ContainsRune(got, 0x1b) {
				t.Fatalf("%q", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
		})
	}
}

func TestQuietCallsDoNotReadTheKernelLog(t *testing.T) {
	a := newDiagnosing(t)
	a.pre(t, "t1", map[string]any{"command": "ls"})
	a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "t1",
		"tool_response": map[string]any{"stdout": "a b", "stderr": ""}})
	if a.asked != 0 {
		t.Fatal("read the kernel log for a call that ended well")
	}
	a.failed(t, "make", "Exit code 75\nhobb: NOT started: no room; retry later or run it smaller")
	if a.asked != 0 {
		t.Fatal("read the kernel log for a command that never started")
	}
}

func TestNotesArriveOnce(t *testing.T) {
	a := newDiagnosing(t)
	post := func(text string) {
		t.Helper()
		if err := notice.Post(a.notes, notice.Note{Session: sid, Text: text, At: a.now}); err != nil {
			t.Fatal(err)
		}
	}
	post("first note")
	got := one(t, a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash"}))
	if got["hookEventName"] != "PostToolUse" || !strings.Contains(got["additionalContext"].(string), "first note") {
		t.Fatalf("%+v", got)
	}
	if out := a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash"}); out != "" {
		t.Fatalf("twice: %q", out)
	}
	post("at the prompt")
	out := a.run(t, map[string]any{"hook_event_name": "UserPromptSubmit"})
	if !strings.Contains(out, "at the prompt") || strings.HasPrefix(out, "{") {
		t.Fatalf("%q", out)
	}
	post("with a diagnosis")
	both := a.failed(t, "x", "listen EADDRINUSE :::3000")
	if !strings.Contains(both, "with a diagnosis") || !strings.Contains(both, "3000") {
		t.Fatalf("%q", both)
	}
}

func TestSuccessNamingAPortOnTheSameLineIsExplained(t *testing.T) {
	a := newDiagnosing(t)
	got := one(t, a.succeeded(t, "npm start &", "starting\nError: listen EADDRINUSE: address already in use :::3000\n"))
	if s := got["additionalContext"].(string); got["hookEventName"] != "PostToolUse" || !strings.Contains(s, "Port 3000") {
		t.Fatalf("%+v", got)
	}
}

// The command in a failed event is the rewritten one: its first line is ours.
func TestPortFallbackSkipsThePrelude(t *testing.T) {
	a := newDiagnosing(t)
	got := a.failed(t, "! /x/hobb enter --session "+sid+" --gate --port 9999 </dev/null || exit 75\nserve --port 4000", "Error: EADDRINUSE")
	if !strings.Contains(got, "Port 4000") {
		t.Fatalf("%q", got)
	}
}

func TestOnlyTheEndOfTheOutputIsRead(t *testing.T) {
	a := newDiagnosing(t)
	got := a.failed(t, "x", "Port 5173 is already in use\n"+strings.Repeat("y\n", 10<<10))
	if got != "" {
		t.Fatalf("%q", got)
	}
}

func TestKillHintOnASuccessfulCall(t *testing.T) {
	a := newDiagnosing(t)
	group := "/hobb.slice/hobb-" + sid + "-0a1b2c3d.scope"
	a.kills = []oom.Kill{{At: time.UnixMilli(markMs + 500), Pid: 7, Program: "node", RSS: 200 << 20, Group: group, Limit: group}}
	got := one(t, a.succeeded(t, "make || true", "Killed\n"))
	if s := got["additionalContext"].(string); !strings.Contains(s, "node") || !strings.Contains(s, "200 MiB") {
		t.Fatalf("%q", s)
	}
}

// Whatever goes wrong before them, waiting notes still arrive.
func TestNotesArriveWithoutARecordedSession(t *testing.T) {
	a := newDiagnosing(t)
	if err := notice.Post(a.notes, notice.Note{Session: sid2, Text: "hello", At: a.now}); err != nil {
		t.Fatal(err)
	}
	got := one(t, a.run(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "session_id": sid2}))
	if !strings.Contains(got["additionalContext"].(string), "hello") {
		t.Fatalf("%+v", got)
	}
}

// The watcher posts its own notice of a memory kill; the one the hook has just
// explained is not told a second time, whichever of the two comes first.
func TestMemoryKillIsToldOnce(t *testing.T) {
	mine := "/hobb.slice/hobb-" + sid + "-0a1b2c3d.scope"
	for _, early := range []bool{true, false} {
		a := newDiagnosing(t)
		recordLaunch(t, a.harness, sid, 40, 500)
		a.kills = []oom.Kill{{At: time.UnixMilli(markMs + 500), Pid: 7, Program: "ffmpeg", RSS: 3 << 30, Group: mine, Limit: mine, Boot: "boot-1", Seq: 4}}
		post := func(key, text string) {
			if err := notice.Post(a.notes, notice.Note{Session: sid, Key: key, Text: text, At: a.now}); err != nil {
				t.Fatal(err)
			}
		}
		if early {
			post("oom:boot-1:4", "watcher says")
			post("oom:boot-1:5", "another kill")
		}
		got := a.failed(t, "ffmpeg -i a b.mp4", "Exit code 137\nKilled")
		if !early {
			post("oom:boot-1:4", "watcher says")
			post("oom:boot-1:5", "another kill")
			got += a.run(t, map[string]any{"hook_event_name": "UserPromptSubmit", "cwd": wtA})
		}
		if !strings.Contains(got, "own cap") || strings.Contains(got, "watcher says") || !strings.Contains(got, "another kill") {
			t.Errorf("early %v: %q", early, got)
		}
	}
}
