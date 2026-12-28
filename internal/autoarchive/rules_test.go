package autoarchive_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// Many rules cover each other on a real report, so these change one thing in a
// built report and its facts: each case can then be decided by one rule only.

type built struct {
	r activity.Report
	s activity.Session
	f autoarchive.Facts
}

// answered is an inquiry that no longer counts as open.
func answered(w *world, q inquiry.Inquiry) inquiry.State {
	st, _ := inquiry.Fold([]inquiry.Event{
		{Kind: inquiry.Ask, ID: "abc123", Time: now.Add(-time.Hour), Root: q.Root, RootCreated: q.RootCreated, Session: q.Session},
		{Kind: inquiry.Answer, ID: "abc123", Time: now.Add(-time.Minute), Verdict: model.Release},
	})
	return st
}

func TestEachRuleDecidesAlone(t *testing.T) {
	// An empty why means the session may be archived.
	cases := map[string]struct {
		change func(*testing.T, *world, *built)
		why    string
	}{
		"busy though reported unused":  {func(_ *testing.T, _ *world, b *built) { b.s.Status = activity.Busy }, "status is not idle"},
		"a job though reported unused": {func(_ *testing.T, _ *world, b *built) { b.s.Jobs = []activity.Job{{Pid: 101}} }, "jobs running"},
		"its agent runs this, members unlisted": {func(_ *testing.T, _ *world, b *built) {
			// A session made by hand lists no members.
			b.s = activity.Session{ID: idA, Agent: "claude", Status: activity.Idle, Pid: 100, Cwd: "/work/a", LastActive: b.s.LastActive, Unused: true}
			b.f.Ancestors[100] = true
		}, "running this"},
		"a dami run that is a member, elsewhere": {func(_ *testing.T, _ *world, b *built) {
			b.r.Runs = []activity.Run{{Pid: 101, Cwd: "/elsewhere"}}
		}, "dami run"},
		"a dead dami run": {func(_ *testing.T, _ *world, b *built) {
			b.r.Runs = []activity.Run{{Pid: 101, Cwd: "/work/a", Dead: true}}
		}, ""},
		"unknown folder":     {func(_ *testing.T, _ *world, b *built) { b.s.Cwd = "" }, "folder is unknown"},
		"a keep prefix of 7": {func(_ *testing.T, _ *world, b *built) { b.f.Keep = []string{idA[:7]} }, ""},
		"a kept folder's link": {func(t *testing.T, _ *world, b *built) {
			dir := t.TempDir()
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(dir, link); err != nil {
				t.Skip(err)
			}
			b.s.Cwd, b.f.Keep = dir, []string{link}
		}, "keep list"},
		"no creation times": {func(_ *testing.T, _ *world, b *built) { b.f.Created = nil }, "process table"},
		"a closed inquiry": {func(_ *testing.T, w *world, b *built) {
			b.f.Claims = answered(w, inquiry.Inquiry{Root: 101, RootCreated: 1010, Session: idA})
		}, ""},
		"an inquiry about a gone process": {func(_ *testing.T, w *world, b *built) {
			ask(w, inquiry.Inquiry{Root: 999, RootCreated: 9990, Session: idA})
			b.f.Claims = w.facts.Claims
		}, ""},
		"an inquiry about a recycled pid": {func(_ *testing.T, w *world, b *built) {
			ask(w, inquiry.Inquiry{Root: 101, RootCreated: 1, Session: idA})
			b.f.Claims = w.facts.Claims
		}, ""},
		"an inquiry, creation time unreadable": {func(_ *testing.T, w *world, b *built) {
			ask(w, inquiry.Inquiry{Root: 101, RootCreated: 1010, Session: idA})
			b.f.Claims, b.f.Created[101] = w.facts.Claims, 0
		}, "open inquiry"},
		"a port on a group it was asked about": {func(_ *testing.T, w *world, b *built) {
			w.proc(900, 1, "node").Ports = []uint32{3000}
			b.f.Created[900], b.f.Parents[900] = 9000, 1
			b.f.Claims = answered(w, inquiry.Inquiry{Root: 900, RootCreated: 9000, Session: idA})
		}, "listening"},
		"a port on a member the table missed": {func(_ *testing.T, w *world, b *built) {
			w.procs[101].Ports = []uint32{3000}
			delete(b.f.Created, 101)
			delete(b.f.Parents, 101)
		}, "listening"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := quiet(t)
			l := w.look(12 * time.Hour)
			b := &built{r: l.Report, s: l.Report.Sessions[0], f: l.Facts}
			c.change(t, w, b)
			ok, why := autoarchive.Archivable(b.r, b.s, b.f, now, 12*time.Hour)
			if ok != (c.why == "") || !strings.Contains(why, c.why) {
				t.Fatalf("ok=%v why=%q, want %q", ok, why, c.why)
			}
		})
	}
}

func TestRunNeverLooksWithALimitBelowAnHour(t *testing.T) {
	w := quiet(t)
	var asked []time.Duration
	_, err := autoarchive.Run(autoarchive.Deps{Now: func() time.Time { return now }, Killer: &killer{},
		Look: func(a time.Duration) (autoarchive.Look, error) {
			asked = append(asked, a)
			return w.look(a), nil
		}}, time.Minute)
	if err != nil || len(asked) == 0 || slices.Min(asked) != time.Hour {
		t.Fatalf("%v %v", asked, err)
	}
}

func TestRunStopsNothingItCouldNotLog(t *testing.T) {
	w := quiet(t)
	// Nowhere to place the state, on any system.
	for _, env := range []string{home.Env, kill.LogEnv, "HOME", "LOCALAPPDATA", "XDG_STATE_HOME"} {
		t.Setenv(env, "")
	}
	k := &killer{}
	res, err := autoarchive.Run(autoarchive.Deps{Now: func() time.Time { return now }, Killer: k,
		Look: func(a time.Duration) (autoarchive.Look, error) { return w.look(a), nil }}, 12*time.Hour)
	if err == nil || len(k.killed) != 0 || len(res) != 0 {
		t.Fatalf("err %v, killed %v, results %+v", err, k.killed, res)
	}
}

func TestRunLeavesWhatTheSecondLookCannotConfirm(t *testing.T) {
	cases := map[string]func(*autoarchive.Look){
		"the session moved to another pid seen before": func(l *autoarchive.Look) {
			l.Report.Sessions[0].Pid = 101
			for i := range l.Report.Uses {
				l.Report.Uses[i].Command = "node" // nothing below it looks like an agent
			}
		},
		"no creation time for the agent": func(l *autoarchive.Look) { l.Facts.Created[100] = 0 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := quiet(t)
			k, looks := &killer{}, 0
			res, err := autoarchive.Run(autoarchive.Deps{Now: func() time.Time { return now }, Killer: k,
				Look: func(a time.Duration) (autoarchive.Look, error) {
					l := w.look(a)
					if looks++; looks > 1 {
						change(&l)
					}
					return l, nil
				}}, 12*time.Hour)
			if err != nil || len(k.killed) != 0 || len(res) != 0 {
				t.Fatalf("err %v, killed %v, results %+v", err, k.killed, res)
			}
		})
	}
}

func TestRunLeavesAHelperThatWasNotItsOwnAtTheFirstLook(t *testing.T) {
	w := quiet(t)
	p := w.proc(200, 1, "node", "server.js")
	p.Started = w.procs[100].Started.Add(time.Second)
	_, k := auto(t, w, func() { p.PPid, p.Env.Claude = 100, idA })
	if !slices.Equal(k.killed, []int32{100, 101}) {
		t.Fatalf("killed %v", k.killed)
	}
}

func TestStop(t *testing.T) {
	all := map[int32]int64{100: 1000, 101: 1010}
	denied := errors.New("denied")
	cases := map[string]struct {
		created map[int32]int64
		fail    map[int32]error
		stopped []int32
		freed   uint64
		resume  bool
		err     error
	}{
		"both stopped":                 {all, nil, []int32{100, 101}, 7, true, nil},
		"no creation time, no signal":  {map[int32]int64{100: 1000}, nil, []int32{100}, 7, true, nil},
		"a helper already gone":        {all, map[int32]error{101: kill.ErrGone}, []int32{100}, 7, true, nil},
		"all already gone":             {all, map[int32]error{100: kill.ErrGone, 101: kill.ErrGone}, nil, 0, true, nil},
		"a helper that would not stop": {all, map[int32]error{101: denied}, []int32{100}, 7, false, denied},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOBB_HOME", t.TempDir())
			t.Setenv(kill.LogEnv, "")
			s := activity.Session{ID: idA, Agent: "claude", Pid: 100, Cwd: "/work/a", Private: 7}
			res, err := autoarchive.Stop(s, []int32{100, 101}, c.created, "why", &killer{fail: c.fail}, now)
			if !errors.Is(err, c.err) || !slices.Equal(res.Stopped, c.stopped) || res.Freed != c.freed || (res.Resume != "") != c.resume {
				t.Fatalf("%+v, %v", res, err)
			}
			path, _ := kill.LogPath()
			entries, _, err := kill.ReadLog(path)
			if (len(entries) == 1) != (len(c.stopped) > 0) || err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("logged %+v, %v", entries, err)
			}
		})
	}
}

// link makes a symlink to a new folder, both as real paths.
func link(t *testing.T) (dir, to string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, to = filepath.Join(root, "dir"), filepath.Join(root, "link")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, to); err != nil {
		t.Skip(err)
	}
	return dir, to
}

func TestKeepStoresTheRealFolder(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	dir, ln := link(t)
	if got, err := autoarchive.Keep(ln); err != nil || got != dir {
		t.Fatalf("%q %v, want %q", got, err, dir)
	}
}

func TestKeepRefusesAShortID(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	if _, err := autoarchive.Keep(idA[:7]); err == nil {
		t.Fatal("kept a 7 character id")
	}
}

func TestUnkeepRemovesAFolderByItsListedPath(t *testing.T) {
	state := t.TempDir()
	t.Setenv("HOBB_HOME", state)
	_, ln := link(t)
	// A list edited by hand may hold the link itself.
	b := []byte(`["` + filepath.ToSlash(ln) + `"]`)
	if err := os.WriteFile(filepath.Join(state, "archive-keep.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := autoarchive.Unkeep(filepath.ToSlash(ln)); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestADuplicateAskDoesNotRefuseTheClaims(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	path, _ := inquiry.Path()
	for range 2 {
		if err := inquiry.Append(path, inquiry.Event{Kind: inquiry.Ask, ID: "abc123", Time: now, Root: 1, RootCreated: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := autoarchive.LoadClaims(); err != nil || len(st.Inquiries) != 1 {
		t.Fatalf("%+v %v", st.Inquiries, err)
	}
}

func TestAPartlyReadableLaunchFileIsRefused(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	path, _ := session.Path()
	if err := os.WriteFile(path, []byte("{torn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := autoarchive.LoadRecorded(); err == nil {
		t.Fatalf("read as %+v", got)
	}
}

func TestAttachedWhenTmuxIsNotEnough(t *testing.T) {
	procs := []model.ProcInfo{{Pid: 10, PPid: 1, Name: "tmux: server"}, {Pid: 20, PPid: 10, Name: "bash"},
		{Pid: 30, PPid: 20, Name: "claude"}, {Pid: 50, PPid: 1, Name: "SCREEN"}, {Pid: 60, PPid: 50, Name: "claude"}}
	listed := func(out string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(out), err }
	}
	tty := func(int32) (bool, error) { return true, nil }
	if _, err := autoarchive.Attached(60, "", procs, listed("", nil), tty); err == nil {
		t.Error("screen was answered for")
	}
	if on, err := autoarchive.Attached(30, "", procs, listed("20 0\n", errors.New("cut off")), tty); err == nil {
		t.Errorf("output beside an error was believed: %v", on)
	}
	// The panes come in no fixed order, so ask often.
	for range 100 {
		if on, err := autoarchive.Attached(30, "", procs, listed("30 1\n20 0\n10 0\n", nil), tty); !on || err != nil {
			t.Fatalf("one attached pane of several: %v %v", on, err)
		}
	}
	// A pane linked into two sessions is listed once for each.
	if on, err := autoarchive.Attached(30, "", procs, listed("20 1\n20 0\n", nil), tty); !on || err != nil {
		t.Errorf("attached through the first link: %v %v", on, err)
	}
}
