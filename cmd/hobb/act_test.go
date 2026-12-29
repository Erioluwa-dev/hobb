package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/act"
	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/notice"
)

// rig drives the CPU duty with a fake clock and a fake machine.
type rig struct {
	t                 *testing.T
	a                 *actor
	d                 *cpuDuty
	now               time.Time
	seen              sight
	records           []govern.Record
	applied, undone   []string
	applyErr, undoErr error
	postErr, listErr  error
	notes             []notice.Note
	out, errs         bytes.Buffer
}

func newRig(t *testing.T, dry bool) *rig {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOBB_HOME", dir)
	r := &rig{t: t, now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}
	r.a = &actor{out: &r.out, errs: &r.errs, log: filepath.Join(dir, "actions.jsonl"), dry: dry,
		now:  func() time.Time { return r.now },
		post: func(n notice.Note) error { r.notes = append(r.notes, n); return r.postErr }}
	r.d = newCPUDuty(filepath.Join(dir, "act.json"))
	r.d.list = func() ([]govern.Record, error) { return slices.Clone(r.records), r.listErr }
	r.d.apply = func(s activity.Session, j activity.Job, _ uint64) (govern.Record, error) {
		r.applied = append(r.applied, s.ID)
		if r.applyErr != nil {
			return govern.Record{}, r.applyErr
		}
		rec := govern.Record{ID: "job-20", State: govern.RecordApplied, Session: s.ID, Pid: j.Pid, Start: 200, Label: "make", Auto: true}
		r.records = append(r.records, rec)
		return rec, nil
	}
	r.d.undo = func(id string) ([]string, error) {
		r.undone = append(r.undone, id)
		if r.undoErr == govern.ErrLeftover {
			r.records[0].State = govern.RecordLeftover
		}
		if r.undoErr == nil {
			r.records = slices.DeleteFunc(r.records, func(o govern.Record) bool { return o.ID == id })
		}
		return nil, r.undoErr
	}
	r.d.again = func() (activity.Report, error) { return r.seen.report, nil }
	r.a.duties = []duty{r.d}
	r.seen = busy()
	return r
}

// busy is a machine short of CPU behind one job, pid 20 of session s1.
func busy() sight {
	return sight{ok: true,
		report: activity.Report{
			Sessions: []activity.Session{{ID: "s1", Pid: 10, Jobs: []activity.Job{{Pid: 20, Command: "make all --token=hunter2", Proven: true}}}},
			Uses: []activity.Use{
				{Member: activity.Member{Pid: 10, StartTicks: 100}},
				{Member: activity.Member{Pid: 20, StartTicks: 200}, Job: 20},
				{Member: activity.Member{Pid: 21, StartTicks: 210}, Job: 20},
			},
		},
		advice: govern.Advice{Short: []string{"cpu"}, Items: []govern.Item{
			{Resource: "cpu", Session: "s1", Pid: 20, Command: "hobb limit 20 --weight 20"},
		}},
	}
}

// run takes a look every 15s for d.
func (r *rig) run(d time.Duration) {
	for end := r.now.Add(d); r.now.Before(end); {
		r.now = r.now.Add(15 * time.Second)
		r.a.round(r.seen)
	}
}

func (r *rig) free() { r.seen.advice = govern.Advice{} }

func (r *rig) actions() []action {
	var all []action
	for l := range strings.SplitSeq(strings.TrimSpace(r.out.String()), "\n") {
		if l == "" {
			continue
		}
		var a action
		if err := json.Unmarshal([]byte(l), &a); err != nil {
			r.t.Fatalf("not JSON: %q: %v", l, err)
		}
		all = append(all, a)
	}
	return all
}

func TestActLimitsAfterFiveMinutesAndUndoes(t *testing.T) {
	r := newRig(t, false)
	r.run(4 * time.Minute)
	if len(r.applied) != 0 {
		t.Fatalf("limited too early: %v", r.applied)
	}
	r.run(2 * time.Minute)
	if len(r.applied) != 1 {
		t.Fatalf("applied = %v", r.applied)
	}
	r.free()
	r.run(6 * time.Minute)
	if len(r.undone) != 1 || r.undone[0] != "job-20" {
		t.Fatalf("undone = %v", r.undone)
	}
	got := r.actions()
	if len(got) != 2 || got[0].Action != "limit" || got[1].Action != "undo" || got[0].Type != "action" || got[0].Session != "s1" {
		t.Fatalf("actions = %+v", got)
	}
	if len(r.notes) != 2 || r.notes[0].Session != "s1" || !strings.Contains(r.notes[0].Text, "othing is lost") {
		t.Fatalf("notes = %+v", r.notes)
	}
	for _, text := range []string{got[0].Text, r.notes[0].Text} {
		if strings.Contains(text, "hunter2") {
			t.Errorf("a command line got out: %q", text)
		}
	}
	logged, err := readActions(r.a.log)
	if err != nil || len(logged.all) != 2 {
		t.Fatalf("log = %+v, %v", logged, err)
	}
	var s act.State
	if err := loadJSON(r.d.state, &s); err != nil || len(s.Jobs) != 1 {
		t.Fatalf("state = %+v, %v", s, err)
	}
	if r.errs.Len() != 0 {
		t.Errorf("stderr: %s", r.errs.String())
	}
}

func TestActLeavesExcludedJobsAlone(t *testing.T) {
	for name, change := range map[string]func(*rig){
		"an agent's own process": func(r *rig) {
			r.seen.report.Sessions = append(r.seen.report.Sessions, activity.Session{ID: "s2", Pid: 21})
		},
		"hobb itself":            func(r *rig) { r.d.own = func(m []activity.Member) bool { return len(m) == 2 } },
		"tied by a command line": func(r *rig) { r.seen.report.Sessions[0].Jobs[0].Proven = false },
		"no named session":       func(r *rig) { r.seen.advice.Items[0].Session = "" },
		"advice without a limit": func(r *rig) { r.seen.advice.Items[0].Command = "" },
		"not short":              func(r *rig) { r.seen.advice.Short = nil },
		"machine not read":       func(r *rig) { r.seen.ok = false },
		"limits not read":        func(r *rig) { r.listErr = errors.New("unreadable") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			change(r)
			r.run(10 * time.Minute)
			if len(r.applied) != 0 {
				t.Errorf("applied = %v", r.applied)
			}
		})
	}
}

func TestActOwnProcessesAndService(t *testing.T) {
	procs := []model.ProcInfo{{Pid: 5}, {Pid: 7, PPid: 5}}
	groups := map[int32]string{7: "/a/hobb.service", 30: "/a/hobb.service/sub", 31: "/a/other.service", 40: "/a/s.scope", 41: "/a/s.scope"}
	cgroup := func(pid int32) string { return groups[pid] }
	own := ownProcesses(procs, 7, cgroup)
	for pid, want := range map[int32]bool{5: true, 7: true, 30: true, 31: false, 99: false} {
		if got := own([]activity.Member{{Pid: pid}}); got != want {
			t.Errorf("own(%d) = %v, want %v", pid, got, want)
		}
	}
	// A login session is shared with the agents; only a service is our own.
	if ownProcesses(procs, 40, cgroup)([]activity.Member{{Pid: 41}}) {
		t.Error("a shared scope counted as hobb's own")
	}
}

type countDuty struct{ rounds int }

func (c *countDuty) round(a *actor, _ sight) {
	c.rounds++
	a.record("told", "s9", "hello")
}

func TestActRunsEveryDuty(t *testing.T) {
	r := newRig(t, false)
	c := &countDuty{}
	r.a.duties = append(r.a.duties, c)
	r.run(time.Minute)
	if c.rounds != 4 || len(r.actions()) != 4 {
		t.Fatalf("rounds = %d, actions = %v", c.rounds, r.actions())
	}
}

func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		got[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestActDryRunChangesNothing(t *testing.T) {
	r := newRig(t, true)
	dir := filepath.Dir(r.a.log)
	if err := os.WriteFile(r.d.state, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := stateFiles(t, dir)
	r.run(12 * time.Minute)
	r.free()
	r.run(6 * time.Minute)
	if len(r.applied)+len(r.undone)+len(r.notes) != 0 {
		t.Fatalf("a dry run acted: %v %v %v", r.applied, r.undone, r.notes)
	}
	got := r.actions()
	if len(got) != 2 || !strings.HasPrefix(got[0].Text, "would limit ") || !strings.HasPrefix(got[1].Text, "would take ") {
		t.Fatalf("actions = %+v", got)
	}
	after := stateFiles(t, dir)
	if len(after) != len(before) || after[r.d.state] != before[r.d.state] {
		t.Errorf("state changed: %v -> %v", before, after)
	}
}

func TestActRefusedIsTriedLaterAndSaidOnce(t *testing.T) {
	r := newRig(t, false)
	r.applyErr = errors.New("systemd said no")
	r.run(6 * time.Minute)
	if len(r.applied) != 1 {
		t.Fatalf("applied = %v", r.applied)
	}
	r.run(11 * time.Minute)
	if len(r.applied) < 2 || len(r.applied) > 3 {
		t.Fatalf("a refused limit must wait five minutes again: %v", r.applied)
	}
	if n := strings.Count(r.errs.String(), "systemd said no"); n != 1 {
		t.Errorf("said %d times: %s", n, r.errs.String())
	}
	if len(r.actions()) != 0 || len(r.notes) != 0 {
		t.Errorf("a refusal is not an action: %v %v", r.actions(), r.notes)
	}
}

func TestActLeavesAPersonsLimit(t *testing.T) {
	r := newRig(t, false)
	r.applyErr = govern.ErrNotAutomatic
	r.run(30 * time.Minute)
	if len(r.applied) != 1 {
		t.Fatalf("applied = %v", r.applied)
	}

	r = newRig(t, false)
	r.run(6 * time.Minute)
	r.undoErr = govern.ErrNotAutomatic
	r.free()
	r.run(6 * time.Minute)
	r.records, r.seen = nil, busy()
	r.run(30 * time.Minute)
	if len(r.applied) != 1 {
		t.Fatalf("limited a job a person took over: %v", r.applied)
	}
}

func TestActLeftover(t *testing.T) {
	r := newRig(t, false)
	r.run(6 * time.Minute)
	r.undoErr = govern.ErrLeftover
	r.free()
	r.run(16 * time.Minute)
	if len(r.undone) != 1 {
		t.Fatalf("undone = %v", r.undone)
	}
	got := r.actions()
	if len(got) != 2 || !strings.Contains(got[1].Text, "left alone") {
		t.Fatalf("actions = %+v", got)
	}
	// Undone is not a person's doing: the job may be limited again.
	r.seen = busy()
	r.records = nil
	r.undoErr = nil
	r.run(21 * time.Minute)
	if len(r.applied) != 2 {
		t.Fatalf("applied = %v", r.applied)
	}
}

func TestActFailingNoticeDoesNotStopUndo(t *testing.T) {
	r := newRig(t, false)
	r.postErr = errors.New("mailbox locked")
	r.run(6 * time.Minute)
	r.free()
	r.run(6 * time.Minute)
	if len(r.undone) != 1 || len(r.actions()) != 2 {
		t.Fatalf("undone = %v, actions = %v", r.undone, r.actions())
	}
	if !strings.Contains(r.errs.String(), "mailbox locked") {
		t.Errorf("not said: %q", r.errs.String())
	}
}

func TestActUndoesWhatAnEndedJobLeft(t *testing.T) {
	r := newRig(t, false)
	r.records = []govern.Record{{ID: "job-90", State: govern.RecordApplied, Session: "s1", Pid: 90, Start: 9, Label: "make", Auto: true}}
	r.run(15 * time.Second)
	if len(r.undone) != 1 {
		t.Fatalf("undone = %v", r.undone)
	}
}

func TestActLogRotatesAndActionsPrints(t *testing.T) {
	r := newRig(t, false)
	var out, errs bytes.Buffer
	if code := run([]string{"actions"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "nothing") {
		t.Fatalf("empty: %d %q %q", code, out.String(), errs.String())
	}
	r.now = time.Now().Add(-72 * time.Hour)
	r.a.record("limit", "s1", "the oldest")
	big := strings.Repeat("x", 600<<10)
	r.a.record("limit", "s1", big)
	r.now = time.Now()
	r.a.record("undo", "s1", big)
	r.a.record("undo", "s1", "the newest")
	for _, path := range []string{r.a.log, r.a.log + ".1"} {
		st, err := os.Stat(path)
		if err != nil || st.Size() > actionsMax || st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
			t.Fatalf("%s: %v %v", path, st, err)
		}
	}
	out.Reset()
	if code := run([]string{"actions", "--json"}, &out, &errs); code != 0 {
		t.Fatalf("code %d: %s", code, errs.String())
	}
	var all []action
	if err := json.Unmarshal(out.Bytes(), &all); err != nil || len(all) != 4 || all[0].Text != "the oldest" || all[3].Text != "the newest" {
		t.Fatalf("all = %d, %v", len(all), err)
	}
	out.Reset()
	if code := run([]string{"actions", "--days", "1"}, &out, &errs); code != 0 {
		t.Fatalf("code %d: %s", code, errs.String())
	}
	if s := out.String(); strings.Contains(s, "the oldest") || !strings.HasSuffix(strings.TrimSpace(s), "the newest") {
		t.Errorf("days: %d bytes", len(s))
	}
	if code := run([]string{"actions", "--days", "-1"}, &out, &errs); code != 2 {
		t.Errorf("negative days: %d", code)
	}
}

func TestWatchDryRunNeedsAct(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	for _, args := range [][]string{{"watch", "--dry-run"}, {"watch", "--act", "--dry-run", "--history"}} {
		var out, errs bytes.Buffer
		if code := run(args, &out, &errs); code != 2 {
			t.Errorf("%v: %d %s", args, code, errs.String())
		}
	}
}

// The watch loop reuses what it read before, so a job is slowed only when a
// fresh look finds the same job in the same session.
func TestActLimitsOnlyWhatAFreshLookConfirms(t *testing.T) {
	for name, change := range map[string]func(*activity.Report){
		"another session":     func(r *activity.Report) { r.Sessions[0].ID = "s2" },
		"another process":     func(r *activity.Report) { r.Uses[1].StartTicks = 999 },
		"job gone":            func(r *activity.Report) { r.Sessions[0].Jobs = nil },
		"no longer proven":    func(r *activity.Report) { r.Sessions[0].Jobs[0].Proven = false },
		"became an agent":     func(r *activity.Report) { r.Sessions = append(r.Sessions, activity.Session{ID: "s3", Pid: 20}) },
		"holds another agent": func(r *activity.Report) { r.Sessions = append(r.Sessions, activity.Session{ID: "s3", Pid: 21}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.d.again = func() (activity.Report, error) {
				rep := busy().report
				change(&rep)
				return rep, nil
			}
			r.run(10 * time.Minute)
			if len(r.applied) != 0 || len(r.notes) != 0 {
				t.Fatalf("slowed %v, told %v", r.applied, r.notes)
			}
		})
	}
	r := newRig(t, false)
	r.d.again = func() (activity.Report, error) { return activity.Report{}, errors.New("no look") }
	r.run(10 * time.Minute)
	if len(r.applied) != 0 {
		t.Fatalf("slowed %v without a look", r.applied)
	}
}

// A job that a fresh look does not confirm must not hold up the next one.
func TestActUnconfirmedJobDoesNotHoldUpAnother(t *testing.T) {
	r := newRig(t, false)
	both := func() sight {
		s := busy()
		s.report.Sessions = append(s.report.Sessions, activity.Session{ID: "s2", Pid: 30, Jobs: []activity.Job{{Pid: 40, Command: "make", Proven: true}}})
		s.report.Uses = append(s.report.Uses, activity.Use{Member: activity.Member{Pid: 30, StartTicks: 300}}, activity.Use{Member: activity.Member{Pid: 40, StartTicks: 400}, Job: 40})
		s.advice.Items = append(s.advice.Items, govern.Item{Resource: "cpu", Session: "s2", Pid: 40, Command: "hobb limit 40 --weight 20"})
		return s
	}
	r.seen = both()
	r.d.again = func() (activity.Report, error) {
		rep := both().report
		rep.Sessions[0].Jobs = nil // pid 20 is gone
		return rep, nil
	}
	r.run(7 * time.Minute)
	if len(r.applied) != 1 || r.applied[0] != "s2" {
		t.Fatalf("applied = %v, want s2 only", r.applied)
	}
}
