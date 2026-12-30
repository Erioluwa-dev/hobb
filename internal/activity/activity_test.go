package activity

import (
	"maps"
	"strings"
	"testing"
	"time"
)

const (
	idA = "aaaaaaaa-0000-4000-8000-000000000001"
	idB = "bbbbbbbb-0000-4000-8000-000000000002"
)

var now = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

type world struct{ in Input }

func newWorld() *world {
	w := &world{Input{Now: now, Self: 999, Procs: map[int32]*Proc{}, IdleLimit: 30 * time.Minute}}
	w.add(1, 0, "systemd", "/sbin/init")
	return w
}

// add starts a process pid seconds after the world began, ten hours ago.
func (w *world) add(pid, ppid int32, comm string, args ...string) *Proc {
	p := &Proc{Pid: pid, PPid: ppid, Comm: comm, Args: append([]string{comm}, args...), StartTicks: uint64(pid),
		Started: now.Add(-10*time.Hour + time.Duration(pid)*time.Second), Cwd: "/w"}
	w.in.Procs[pid] = p
	return p
}

func (w *world) claude(pid, ppid int32, id string, status Status, quiet time.Duration) *Proc {
	w.in.Claude = append(w.in.Claude, ClaudeRecord{Pid: pid, ProcStart: utoa(uint64(pid)), SessionID: id, Status: string(status), UpdatedAt: now.Add(-quiet).UnixMilli()})
	return w.add(pid, ppid, "claude")
}

func (w *world) session(t *testing.T, id string) Session {
	t.Helper()
	for _, s := range Build(w.in).Sessions {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return Session{}
}

func (w *world) wantUnused(t *testing.T, id string, want bool, why string) Session {
	t.Helper()
	s := w.session(t, id)
	if s.Unused != want || !strings.Contains(s.Why, why) {
		t.Fatalf("unused=%v why=%q, want %v with %q", s.Unused, s.Why, want, why)
	}
	return s
}

func TestIdleSessionWithOnlyMCPServersIsUnused(t *testing.T) {
	w := newWorld()
	w.claude(100, 1, idA, Idle, time.Hour)
	w.add(101, 100, "node", "dami-mcp.js").Env.Claude = idA
	w.add(5000, 100, "node", "restarted-mcp.js").Env.Claude = idA
	s := w.wantUnused(t, idA, true, "idle for 1h")
	if s.Processes != 3 || len(s.Jobs) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestLateDirectChildAndPromptDescendantStayHelpers(t *testing.T) {
	w := newWorld()
	// Session started under an outer session's tool call inherits the outer tool mark.
	outer := EnvIDs{Claude: idB, ClaudePid: 50}
	w.claude(100, 1, idA, Idle, time.Hour).Env = outer
	mcp := w.add(5000, 100, "node", "restarted-mcp.js")
	mcp.Env = EnvIDs{Claude: idA, ClaudePid: 50} // overwritten ID, inherited CLAUDE_PID
	sub := w.add(5020, 5000, "node", "mcp-subproc.js")
	sub.Env = mcp.Env
	late := w.add(6000, 100, "node", "unmarked-late-mcp.js")
	late.Env = outer
	s := w.wantUnused(t, idA, true, "idle for 1h")
	if s.Processes != 4 || len(s.Jobs) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestNotUnused(t *testing.T) {
	tool := EnvIDs{Claude: idA, ClaudePid: 100}
	cases := map[string]struct {
		set func(w *world)
		why string
	}{
		"recently active":         {func(w *world) { w.in.Claude[0].UpdatedAt = now.Add(-time.Minute).UnixMilli() }, "idle for 1m"},
		"waiting at a question":   {func(w *world) { w.in.Claude[0].Status = "waiting" }, "waiting for your answer"},
		"background command":      {func(w *world) { w.in.Claude[0].Status = "shell" }, "background command"},
		"tool call":               {func(w *world) { w.add(200, 100, "bash").Env = tool }, "1 job"},
		"tool named like an MCP":  {func(w *world) { w.add(200, 100, "python3", "train_mcp_model.py").Env = tool }, "1 job"},
		"early child without env": {func(w *world) { w.add(120, 100, "python3", "server.py") }, "1 job"},
		"late worker under MCP server": {func(w *world) {
			mcp := w.add(101, 100, "node", "dami-mcp.js")
			mcp.Env.Claude = idA
			worker := w.add(500, mcp.Pid, "python3", "worker.py")
			worker.Env.Claude = idA
		}, "1 job"},
		"reparented, by env":       {func(w *world) { w.add(200, 1, "python3", "x.py").Env = tool }, "1 job"},
		"service, by command line": {func(w *world) { w.add(200, 1, "blender", "/tmp/claude-0/"+idA+"/film.py") }, "1 job"},
		"unreadable process":       {func(w *world) { w.in.Hidden = 1 }, "could not be read"},
		"launched a busy session":  {func(w *world) { w.add(150, 100, "bash"); w.claude(200, 150, idB, Busy, 0) }, "job"},
		"detached busy session":    {func(w *world) { w.claude(200, 1, idB, Busy, 0).Env.Claude = idA }, "launched is still in use"},
		"tool call before /clear":  {func(w *world) { w.add(200, 100, "bash").Env = EnvIDs{Claude: idB, ClaudePid: 100} }, "1 job"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.claude(100, 1, idA, Idle, time.Hour)
			c.set(w)
			w.wantUnused(t, idA, false, c.why)
		})
	}
}

func TestRecycledPidDoesNotInheritASession(t *testing.T) {
	w := newWorld()
	w.claude(100, 1, idA, Idle, time.Hour)
	w.in.Claude[0].ProcStart = "7"
	for _, s := range Build(w.in).Sessions {
		if s.ID == idA || s.Unused {
			t.Fatalf("%+v", s)
		}
	}
}

func TestHostOfASessionIsNotItsJob(t *testing.T) {
	w := newWorld()
	w.add(90, 1, "tmux: server", "new-session", "claude --resume "+idA)
	w.claude(100, 90, idA, Idle, time.Hour)
	w.wantUnused(t, idA, true, "")
}

func TestOwnMarkerBeatsTheOneATmuxServerInherited(t *testing.T) {
	w := newWorld()
	w.claude(100, 1, idA, Idle, time.Hour)
	w.claude(110, 1, idB, Idle, time.Hour)
	w.add(200, 1, "tmux: server").Env = EnvIDs{Claude: idA, ClaudePid: 100}
	w.add(201, 200, "make").Env = EnvIDs{Claude: idB, ClaudePid: 110}
	if s := w.session(t, idB); len(s.Jobs) != 1 || s.Jobs[0].Pid != 201 {
		t.Fatalf("%+v", s.Jobs)
	}
}

func (w *world) codex(pid, ppid int32, quiet time.Duration, ids ...string) *Proc {
	p := w.add(pid, ppid, "codex")
	for _, id := range ids {
		p.Threads = append(p.Threads, Thread{ID: id, LastActive: now.Add(-quiet)})
	}
	return p
}

func TestQuietCodexIsUnsureNeverUnused(t *testing.T) {
	w := newWorld()
	w.codex(100, 1, 5*time.Hour, idA)
	if s := w.wantUnused(t, idA, false, "may be waiting for you"); !s.Unsure {
		t.Fatalf("%+v", s)
	}
	w.add(200, 1, "sleep").Env = EnvIDs{Codex: idA, CodexTool: true}
	if s := w.session(t, idA); s.Unsure || len(s.Jobs) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestThreadsOfOneAppServerKeepTheirOwnJobs(t *testing.T) {
	w := newWorld()
	w.codex(100, 1, time.Hour, idA, idB)
	w.add(200, 100, "make").Env = EnvIDs{Codex: idB, CodexTool: true}
	a, b := w.session(t, idA), w.session(t, idB)
	if len(a.Jobs) != 0 || len(b.Jobs) != 1 {
		t.Fatalf("a %+v b %+v", a.Jobs, b.Jobs)
	}
}

func TestCodexHelpersAndJobs(t *testing.T) {
	t.Run("early direct child and prompt descendant stay helpers", func(t *testing.T) {
		w := newWorld()
		w.codex(100, 1, 5*time.Hour, idA)
		w.add(120, 100, "node", "mcp-server.js")
		w.add(150, 120, "node", "mcp-helper.js")
		s := w.wantUnused(t, idA, false, "may be waiting for you")
		if !s.Unsure || len(s.Jobs) != 0 || s.Processes != 3 {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("late direct child without tool mark is work", func(t *testing.T) {
		w := newWorld()
		w.codex(100, 1, 5*time.Hour, idA)
		w.add(200, 100, "python3", "run.py")
		s := w.wantUnused(t, idA, false, "1 job")
		if s.Unsure || len(s.Jobs) != 1 || s.Jobs[0].Pid != 200 {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("early direct child marked as tool call is work", func(t *testing.T) {
		w := newWorld()
		w.codex(100, 1, 5*time.Hour, idA)
		w.add(120, 100, "bash").Env = EnvIDs{Codex: idA, CodexTool: true}
		s := w.wantUnused(t, idA, false, "1 job")
		if s.Unsure || len(s.Jobs) != 1 || s.Jobs[0].Pid != 120 {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("early tool call with thread marker before session is known", func(t *testing.T) {
		w := newWorld()
		w.codex(100, 1, 5*time.Hour)
		w.add(120, 100, "bash").Env = EnvIDs{Codex: idA, CodexTool: true}
		s := w.session(t, "")
		if len(s.Jobs) != 1 || s.Jobs[0].Pid != 120 {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("late worker under early helper is work", func(t *testing.T) {
		w := newWorld()
		w.codex(100, 1, 5*time.Hour, idA)
		mcp := w.add(120, 100, "node", "dami-mcp.js")
		w.add(500, mcp.Pid, "python3", "worker.py")
		s := w.wantUnused(t, idA, false, "1 job")
		if s.Unsure || len(s.Jobs) != 1 || s.Jobs[0].Pid != 500 {
			t.Fatalf("%+v", s)
		}
	})
}

func TestNestedMarkersGoToTheInnerAgent(t *testing.T) {
	both := EnvIDs{Claude: idB, ClaudePid: 200, Codex: idA, CodexTool: true}
	for _, related := range []bool{true, false} {
		w := newWorld()
		w.codex(100, 1, time.Hour, idA)
		p := w.claude(200, 1, idB, Idle, time.Hour)
		if related {
			p.Env.Codex = idA
		}
		w.add(300, 1, "sleep").Env = both
		if s := w.session(t, idB); len(s.Jobs) != 1 {
			t.Fatalf("related=%v: inner agent has %+v", related, s.Jobs)
		}
		if s := w.session(t, idA); s.Unsure {
			t.Fatalf("related=%v: outer agent offered for archiving: %s", related, s.Why)
		}
	}
}

func TestJobsOfAnEndedSessionAreShown(t *testing.T) {
	w := newWorld()
	w.add(200, 1, "node", "server.js").Env = EnvIDs{Claude: idA, ClaudePid: 100}
	if s := w.session(t, idA); s.Status != Ended || len(s.Jobs) != 1 || s.Unused {
		t.Fatalf("%+v", s)
	}
}

func TestDeadHubRun(t *testing.T) {
	w := newWorld()
	p := w.add(200, 1, "codex")
	w.in.Runs = []Run{{ID: "gone", Status: "running", Pid: 777}, {ID: "live", Status: "running", Pid: 200, Started: p.Started.UnixMilli()},
		{ID: "recycled", Status: "running", Pid: 200, Started: p.Started.Add(-time.Hour).UnixMilli()}, {ID: "done", Status: "done"}}
	r := Build(w.in)
	got := map[string]bool{}
	for _, run := range r.Runs {
		got[run.ID] = run.Dead
	}
	if len(got) != 3 || !got["gone"] || got["live"] || !got["recycled"] {
		t.Fatalf("%v", got)
	}
}

func TestChanges(t *testing.T) {
	w := newWorld()
	w.claude(100, 1, idA, Busy, 0)
	w.add(200, 100, "make").Env = EnvIDs{Claude: idA, ClaudePid: 100}
	a := Build(w.in)
	delete(w.in.Procs, 200)
	w.in.Claude[0].Status, w.in.Claude[0].UpdatedAt = "idle", now.Add(-time.Hour).UnixMilli()
	b := Build(w.in)
	delete(w.in.Procs, 100)
	c := Build(w.in)
	if n := len(Changes(a, a)); n != 0 {
		t.Fatalf("%d changes between equal reports", n)
	}
	var got []string
	for _, e := range append(Changes(a, b), Changes(b, c)...) {
		got = append(got, e.Type+" "+e.Change)
	}
	if s := strings.Join(got, ","); s != "session idle,session unused,job ended,session ended" {
		t.Fatal(s)
	}
}

func TestForkOfClaudeIsNotASession(t *testing.T) {
	w := newWorld()
	p := w.add(200, 1, "claude")
	p.Started = now.Add(-time.Second)
	if n := len(Build(w.in).Sessions); n != 0 {
		t.Fatalf("%d sessions for a fork", n)
	}
	p.Started = now.Add(-time.Minute)
	if n := len(Build(w.in).Sessions); n != 1 {
		t.Fatalf("%d sessions for a Claude without a record", n)
	}
}

func TestARemoteControlHostIsAServerEvenWithASessionRecord(t *testing.T) {
	for name, args := range map[string][]string{
		"binary": {"claude", "remote-control"},
		"script": {"node", "/x/@anthropic-ai/claude-code/cli.js", "remote-control"},
		"flags":  {"claude", "--verbose", "remote-control"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			p := w.claude(100, 1, idA, Idle, 24*time.Hour)
			p.Args = args
			if name == "script" {
				p.Comm, p.Exe = "node", "/usr/bin/node"
			}
			if s := w.wantUnused(t, idA, false, "hosts other sessions"); s.Status != Server {
				t.Fatalf("status %s", s.Status)
			}
		})
	}
}

func TestOnlyTreeAndEnvironmentProveAJob(t *testing.T) {
	w := newWorld()
	w.claude(100, 1, idA, Busy, 0)
	w.add(101, 100, "make")
	w.add(200, 1, "make").Env.Claude = idA
	w.add(300, 1, "render", "--log", idA)
	// The child carries the marker, but the job it is part of does not.
	w.add(400, 1, "render", "--log", idA)
	w.add(401, 400, "ffmpeg").Env.Claude = idA
	got := map[int32]bool{}
	for _, j := range w.session(t, idA).Jobs {
		got[j.Pid] = j.Proven
	}
	want := map[int32]bool{101: true, 200: true, 300: false, 400: false}
	if !maps.Equal(got, want) {
		t.Errorf("proven %v, want %v", got, want)
	}
}
