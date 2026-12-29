package autoarchive_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

const (
	idA = "aaaaaaaa-1111-2222-3333-444444444444"
	idB = "bbbbbbbb-1111-2222-3333-444444444444"
)

var now = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// world builds looks the way the real scan does, through activity.Build.
type world struct {
	procs  map[int32]*activity.Proc
	recs   []activity.ClaudeRecord
	runs   []activity.Run
	hidden int
	facts  autoarchive.Facts
	tweak  func(*activity.Report)
	// tweakFacts changes the process tree the facts hold.
	tweakFacts func(map[int32]int32) map[int32]int32
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Setenv("HOBB_HOME", t.TempDir())
	t.Setenv(kill.LogEnv, "")
	w := &world{procs: map[int32]*activity.Proc{}, facts: autoarchive.Facts{
		Ancestors: map[int32]bool{},
		Attached:  func(activity.Session) (bool, error) { return false, nil },
	}}
	// Record reads the same records the looks are built from, as the files do.
	w.facts.Record = func(pid int32, start uint64) (activity.ClaudeRecord, error) {
		for _, r := range w.recs {
			if r.Pid == pid && r.ProcStart == itoa(int32(start)) {
				return r, nil
			}
		}
		return activity.ClaudeRecord{}, errors.New("no record")
	}
	w.facts.Listening = func(pid int32) ([]uint32, error) {
		if p := w.procs[pid]; p != nil {
			return p.Ports, nil
		}
		return nil, nil
	}
	return w
}

func (w *world) proc(pid, ppid int32, comm string, args ...string) *activity.Proc {
	p := &activity.Proc{Pid: pid, PPid: ppid, Comm: comm, Args: append([]string{comm}, args...), Cwd: "/work/a",
		StartTicks: uint64(pid), Started: now.Add(-20 * time.Hour), Private: 1 << 20}
	w.procs[pid] = p
	return p
}

func (w *world) claude(pid int32, id string, quiet time.Duration) {
	w.proc(pid, 1, "claude")
	w.recs = append(w.recs, activity.ClaudeRecord{Pid: pid, ProcStart: itoa(pid), SessionID: id, Cwd: "/work/a",
		Status: "idle", UpdatedAt: now.Add(-quiet).UnixMilli()})
}

func (w *world) mcp(pid, agent int32, id string) *activity.Proc {
	p := w.proc(pid, agent, "node", "server.js")
	p.Env.Claude = id
	p.Started = w.procs[agent].Started.Add(time.Second)
	return p
}

func itoa(n int32) string {
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func (w *world) look(after time.Duration) autoarchive.Look {
	r := activity.Build(activity.Input{Now: now, Procs: w.procs, Claude: w.recs, Runs: w.runs, IdleLimit: after, Hidden: w.hidden})
	if w.tweak != nil {
		w.tweak(&r)
	}
	f := w.facts
	f.Created, f.Parents = map[int32]int64{}, map[int32]int32{}
	for _, p := range w.procs {
		f.Created[p.Pid], f.Parents[p.Pid] = int64(p.StartTicks)*10, p.PPid
	}
	if w.tweakFacts != nil {
		f.Parents = w.tweakFacts(f.Parents)
	}
	return autoarchive.Look{Report: r, Facts: f}
}

func (w *world) check(t *testing.T, id string, after time.Duration) (bool, string) {
	t.Helper()
	l := w.look(max(after, autoarchive.MinIdle))
	for _, s := range l.Report.Sessions {
		if s.ID == id {
			return autoarchive.Archivable(l.Report, s, l.Facts, now, after)
		}
	}
	t.Fatalf("no session %s in %+v", id, l.Report.Sessions)
	return false, ""
}

// quiet is a session that may be archived: the base every rule test changes.
func quiet(t *testing.T) *world {
	w := newWorld(t)
	w.claude(100, idA, 14*time.Hour)
	w.mcp(101, 100, idA)
	return w
}

// A group credited to session X only by the id in its environment is work, so
// archiving X must not stop it. Base a89a757 already treats a non-tree job as
// work; this guards that environment attribution stays inferred.
func TestArchiveDoesNotStopEnvironmentOnlyGroup(t *testing.T) {
	w := quiet(t)
	p := w.proc(200, 50, "node", "env-server.js")
	p.Env.Claude = idA
	p.Started = w.procs[100].Started.Add(time.Second)
	if ok, why := w.check(t, idA, 12*time.Hour); ok || !strings.Contains(why, "job") {
		t.Fatalf("ok=%v why=%q, want refusal for a running job", ok, why)
	}
	k := &killer{}
	res, err := autoarchive.Run(autoarchive.Deps{
		Look:   func(after time.Duration) (autoarchive.Look, error) { return w.look(after), nil },
		Killer: k,
		Now:    func() time.Time { return now },
	}, 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 0 || len(k.killed) != 0 {
		t.Fatalf("archived %+v, killed %v", res, k.killed)
	}
}

func TestIdleSessionWithItsMCPServerIsArchivable(t *testing.T) {
	ok, why := quiet(t).check(t, idA, 12*time.Hour)
	if !ok || why != "idle for 14h" {
		t.Fatalf("ok=%v why=%q", ok, why)
	}
}

func ask(w *world, q inquiry.Inquiry) {
	st, _ := inquiry.Fold([]inquiry.Event{{Kind: inquiry.Ask, ID: "abc123", Time: now.Add(-time.Hour), Root: q.Root, RootCreated: q.RootCreated, Session: q.Session, FromSession: q.FromSession}})
	w.facts.Claims = st
}

func keepClaim(w *world, root int32, created int64) {
	st, _ := inquiry.Fold([]inquiry.Event{{Kind: inquiry.Claim, Time: now.Add(-time.Hour), Root: root, RootCreated: created, Verdict: model.Keep, Until: now.Add(time.Hour)}})
	w.facts.Claims = st
}

func TestEveryRuleRefuses(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]struct {
		change func(*world)
		why    string
	}{
		"not Claude": {func(w *world) {
			w.procs[100].Comm, w.procs[100].Args = "codex", []string{"codex"}
		}, "only Claude"},
		"status shell":   {func(w *world) { w.recs[0].Status = "shell" }, "background command"},
		"status waiting": {func(w *world) { w.recs[0].Status = "waiting" }, "waiting"},
		"status unknown": {func(w *world) { w.recs[0].Status = "" }, "status unknown"},
		"short id":       {func(w *world) { w.recs[0].SessionID = "aaaaaaaa" }, "full session id"},
		"no last use":    {func(w *world) { w.recs[0].UpdatedAt = 0 }, "last used"},
		"used recently":  {func(w *world) { w.recs[0].UpdatedAt = now.Add(-11 * time.Hour).UnixMilli() }, "idle for 11h"},
		"a job": {func(w *world) {
			w.proc(200, 100, "python3", "train.py").Env.ClaudePid = 100
		}, "1 job"},
		"a listening helper": {func(w *world) { w.procs[101].Ports = []uint32{3000} }, "listening"},
		"an agent below it": {func(w *world) {
			p := w.mcp(102, 100, idA)
			p.Comm, p.Args = "claude", []string{"claude", "-p"}
		}, "agent"},
		"a live session it launched": {func(w *world) {
			w.claude(300, idB, 14*time.Hour)
			w.procs[300].PPid = 101
		}, "launched"},
		"a live dami run of its own": {func(w *world) {
			w.proc(400, 1, "node", "run.js")
			w.runs = []activity.Run{{ID: "r1", Hub: "h", Status: "running", Pid: 400, Cwd: "/work/a", Started: now.Add(-20 * time.Hour).UnixMilli()}}
		}, "dami run"},
		"it is a dami run": {func(w *world) {
			w.proc(50, 1, "node", "hub.js")
			w.procs[100].PPid = 50
			w.runs = []activity.Run{{ID: "r1", Hub: "h", Status: "running", Pid: 50, Cwd: "/elsewhere", Started: now.Add(-20 * time.Hour).UnixMilli()}}
		}, "dami run"},
		"two sessions in the process": {func(w *world) {
			w.tweak = func(r *activity.Report) {
				other := r.Sessions[0]
				other.ID = idB
				r.Sessions = append(r.Sessions, other)
			}
		}, "also runs"},
		"own ancestor":         {func(w *world) { w.facts.Ancestors[100] = true }, "running this"},
		"ancestors unknown":    {func(w *world) { w.facts.Ancestors = nil }, "cannot tell"},
		"kept folder":          {func(w *world) { w.facts.Keep = []string{"/work"} }, "keep list"},
		"kept id":              {func(w *world) { w.facts.Keep = []string{idA[:8]} }, "keep list"},
		"keep list unreadable": {func(w *world) { w.facts.KeepErr = boom }, "keep list"},
		"inquiry to it":        {func(w *world) { ask(w, inquiry.Inquiry{Root: 101, RootCreated: 1010, Session: idA}) }, "open inquiry"},
		"inquiry by it":        {func(w *world) { ask(w, inquiry.Inquiry{Root: 101, RootCreated: 1010, FromSession: idA}) }, "open inquiry"},
		"claims unreadable":    {func(w *world) { w.facts.ClaimsErr = boom }, "claims"},
		"keep on a member":     {func(w *world) { keepClaim(w, 101, 1010) }, "keep claim"},
		"keep on a launched group": {func(w *world) {
			w.facts.Recorded = []session.Session{{ID: idA, Groups: []session.Group{{Root: 900, Created: 9000}}}}
			keepClaim(w, 900, 9000)
		}, "keep claim"},
		"launch records unreadable": {func(w *world) { w.facts.RecordedErr = boom }, "launched"},
		"terminal attached": {func(w *world) {
			w.facts.Attached = func(activity.Session) (bool, error) { return true, nil }
		}, "terminal"},
		"terminal unknown": {func(w *world) {
			w.facts.Attached = func(activity.Session) (bool, error) { return false, boom }
		}, "terminal"},
		"terminal not looked at": {func(w *world) { w.facts.Attached = nil }, "terminal"},
		"warnings in the scan":   {func(w *world) { w.facts.Warnings = []string{"bad record"} }, "incomplete"},
		"hidden processes":       {func(w *world) { w.hidden = 1 }, "could not be read"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "kept folder" && runtime.GOOS == "windows" {
				t.Skip("/work is not an absolute path there, and archiving runs on Linux only")
			}
			w := quiet(t)
			c.change(w)
			id := idA
			if w.recs[0].SessionID != idA {
				id = w.recs[0].SessionID
			}
			if w.procs[100].Comm == "codex" {
				l := w.look(12 * time.Hour)
				s := l.Report.Sessions[0]
				if ok, why := autoarchive.Archivable(l.Report, s, l.Facts, now, 12*time.Hour); ok || !strings.Contains(why, c.why) {
					t.Fatalf("ok=%v why=%q", ok, why)
				}
				return
			}
			if ok, why := w.check(t, id, 12*time.Hour); ok || !strings.Contains(why, c.why) {
				t.Fatalf("ok=%v why=%q, want %q", ok, why, c.why)
			}
		})
	}
}

func TestIdleLimitIsNeverBelowAnHour(t *testing.T) {
	w := newWorld(t)
	w.claude(100, idA, 30*time.Minute)
	l := w.look(time.Minute)
	if ok, why := autoarchive.Archivable(l.Report, l.Report.Sessions[0], l.Facts, now, time.Minute); ok {
		t.Fatalf("archivable: %s", why)
	}
}

type killer struct {
	killed []int32
	fail   map[int32]error
}

func (k *killer) Kill(pid int32, created int64) error {
	if err := k.fail[pid]; err != nil {
		return err
	}
	if created != int64(pid)*10 {
		return &kill.ReusedError{Created: 1}
	}
	k.killed = append(k.killed, pid)
	return nil
}

// auto runs Run over w, applying between before each look after the first.
func auto(t *testing.T, w *world, between func()) ([]autoarchive.Result, *killer) {
	t.Helper()
	k := &killer{}
	looks := 0
	res, err := autoarchive.Run(autoarchive.Deps{
		Now: func() time.Time { return now }, Killer: k,
		Look: func(after time.Duration) (autoarchive.Look, error) {
			if looks++; looks == 2 && between != nil {
				between()
			}
			return w.look(after), nil
		},
	}, 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return res, k
}

func TestRunStopsAgentThenItsHelpersAndLogs(t *testing.T) {
	w := quiet(t)
	res, k := auto(t, w, nil)
	if !slices.Equal(k.killed, []int32{100, 101}) || len(res) != 1 {
		t.Fatalf("killed %v, results %+v", k.killed, res)
	}
	r := res[0]
	if r.Freed != 2<<20 || r.Resume != "cd /work/a && claude --resume "+idA || !slices.Equal(r.Stopped, k.killed) {
		t.Fatalf("%+v", r)
	}
	path, _ := kill.LogPath()
	entries, _, err := kill.ReadLog(path)
	if err != nil || len(entries) != 1 || !slices.Equal(entries[0].Reasons, []string{"archived by hobb: idle for 14h"}) {
		t.Fatalf("%v %+v", err, entries)
	}
}

func TestRunLeavesASessionThatChangedBetweenTheLooks(t *testing.T) {
	cases := map[string]func(*world){
		"woke up":       func(w *world) { w.recs[0].Status = "busy" },
		"used and idle": func(w *world) { w.recs[0].UpdatedAt = now.Add(-13 * time.Hour).UnixMilli() },
		"reused pid": func(w *world) {
			w.procs[100].StartTicks = 7
			w.recs[0].ProcStart = "7"
		},
		"started a job": func(w *world) { w.proc(200, 100, "make").Env.ClaudePid = 100 },
		"ended":         func(w *world) { delete(w.procs, 100); delete(w.procs, 101) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := quiet(t)
			if res, k := auto(t, w, func() { change(w) }); len(k.killed) != 0 || len(res) != 0 {
				t.Fatalf("killed %v, results %+v", k.killed, res)
			}
		})
	}
}

func TestRunStopsOnlyHelpersSeenInBothLooks(t *testing.T) {
	w := quiet(t)
	w.mcp(102, 100, idA)
	_, k := auto(t, w, func() {
		w.mcp(103, 100, idA)          // new
		w.procs[102].StartTicks = 500 // another process under the same pid
	})
	if !slices.Equal(k.killed, []int32{100, 101}) {
		t.Fatalf("killed %v", k.killed)
	}
}

func TestRunStopsAtMostThree(t *testing.T) {
	w := newWorld(t)
	for i := range 5 {
		id := strings.Replace(idA, "aaaaaaaa", strings.Repeat(itoa(int32(i+1)), 8), 1)
		w.claude(int32(100+i), id, time.Duration(13+i)*time.Hour)
	}
	res, k := auto(t, w, nil)
	// The longest unused go first.
	if len(res) != 3 || !slices.Equal(k.killed, []int32{104, 103, 102}) {
		t.Fatalf("killed %v", k.killed)
	}
}

func TestRunKeepsHelpersWhenTheAgentCannotBeStopped(t *testing.T) {
	w := quiet(t)
	k := &killer{fail: map[int32]error{100: errors.New("denied")}}
	res, err := autoarchive.Run(autoarchive.Deps{Now: func() time.Time { return now }, Killer: k,
		Look: func(a time.Duration) (autoarchive.Look, error) { return w.look(a), nil }}, 12*time.Hour)
	if err == nil || len(k.killed) != 0 || len(res) != 0 {
		t.Fatalf("err %v, killed %v, results %+v", err, k.killed, res)
	}
}

func TestKeepList(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{dir, dir, idA} {
		if _, err := autoarchive.Keep(ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := autoarchive.Keep("no-such-folder"); err == nil {
		t.Fatal("kept something that is neither a folder nor an id")
	}
	got, err := autoarchive.Kept()
	if err != nil || !slices.Equal(got, []string{dir, idA}) {
		t.Fatalf("%v %v", got, err)
	}
	if ok, err := autoarchive.Unkeep(idA); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, _ := autoarchive.Unkeep(idA); ok {
		t.Fatal("removed twice")
	}
	path := filepath.Join(os.Getenv("HOBB_HOME"), "archive-keep.json")
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 && filepath.Separator == '/' {
		t.Fatalf("%v", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := autoarchive.Kept(); err == nil {
		t.Fatal("a broken list read as empty")
	}
	if _, err := autoarchive.Keep(dir); err == nil {
		t.Fatal("a broken list was overwritten")
	}
}

func TestStrictClaims(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	if _, err := autoarchive.LoadClaims(); err != nil {
		t.Fatalf("no file is no claims: %v", err)
	}
	path, _ := inquiry.Path()
	if err := os.WriteFile(path, []byte("{torn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := autoarchive.LoadClaims(); err == nil {
		t.Fatal("a corrupt claims file was accepted")
	}
}

func TestAttached(t *testing.T) {
	procs := []model.ProcInfo{{Pid: 10, PPid: 1, Name: "tmux: server"}, {Pid: 20, PPid: 10, Name: "bash"}, {Pid: 30, PPid: 20, Name: "claude"}, {Pid: 40, PPid: 1, Name: "claude"}}
	panes := func(out string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(out), err }
	}
	tty := func(v bool) func(int32) (bool, error) { return func(int32) (bool, error) { return v, nil } }
	cases := map[string]struct {
		pid     int32
		field   string
		panes   func() ([]byte, error)
		tty     bool
		want    bool
		unknown bool
	}{
		"nobody attached":          {30, "w:@1.%1", panes("20 0\n99 1\n", nil), true, false, false},
		"someone attached":         {30, "w:@1.%1", panes("20 1\n", nil), false, true, false},
		"attached through a link":  {30, "", panes("20 0\n20 2\n", nil), false, true, false},
		"pane not found":           {30, "w:@1.%1", panes("99 0\n", nil), false, false, true},
		"tmux fails":               {30, "w:@1.%1", panes("", errors.New("no server")), false, false, true},
		"no terminal":              {40, "", panes("", errors.New("unused")), false, false, false},
		"a plain terminal":         {40, "", panes("", errors.New("unused")), true, true, false},
		"recorded tmux, not found": {40, "w:@1.%1", panes("20 0\n", nil), false, false, true},
		"process not in the table": {77, "", panes("", nil), false, false, true},
	}
	for name, c := range cases {
		got, err := autoarchive.Attached(c.pid, c.field, procs, c.panes, tty(c.tty))
		if got != c.want || (err != nil) != c.unknown {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
