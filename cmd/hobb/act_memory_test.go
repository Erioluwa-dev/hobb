package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/oom"
)

// memoryRig adds the memory duty, over a fake kernel log, to the CPU rig.
func memoryRig(t *testing.T, dry bool) (*rig, *memoryDuty, *[]oom.Kill, *[]time.Time) {
	r := newRig(t, dry)
	kills, asked := &[]oom.Kill{}, &[]time.Time{}
	state := filepath.Join(filepath.Dir(r.a.log), "oom.json")
	d := newMemoryDuty(state)
	d.since = func(from time.Time) ([]oom.Kill, error) {
		*asked = append(*asked, from)
		var out []oom.Kill
		for _, k := range *kills {
			if !k.At.Before(from) {
				out = append(out, k)
			}
		}
		return out, nil
	}
	d.comm = func(int32) string { return "python3" }
	r.a.duties = []duty{d}
	return r, d, kills, asked
}

const heavyID = "abcdefgh-1234"

func kill9(r *rig, seq uint64, pid int, group, limit string) oom.Kill {
	return oom.Kill{At: r.now, Pid: pid, Program: "python3", RSS: 3 << 29, Group: group, Limit: limit, Boot: "boot-1", Seq: seq}
}

func TestMemoryKillIsToldToTheSessionItWasIn(t *testing.T) {
	r, _, kills, _ := memoryRig(t, false)
	r.run(time.Minute) // the reports name pid 20 as s1's
	group := "/hobb.slice/hobb-" + heavyID + "-0000beef.scope"
	*kills = []oom.Kill{
		kill9(r, 1, 999, group, group),
		kill9(r, 2, 20, "/user.slice/session-1.scope", "/hobb.slice"),
		kill9(r, 3, 555, "/system.slice/cron.service", ""),
	}
	r.seen.report = activity.Report{} // the dead are gone from this look
	r.run(time.Minute)

	if len(r.notes) != 2 {
		t.Fatalf("notes %+v", r.notes)
	}
	for i, want := range []struct{ session, key, cause string }{
		{heavyID, "oom:boot-1:1", "the job's own memory cap"},
		{"s1", "oom:boot-1:2", "the memory cap that all heavy jobs share"},
	} {
		n := r.notes[i]
		if n.Session != want.session || n.Key != want.key {
			t.Errorf("note %d: %+v", i, n)
		}
		for _, s := range []string{"python3", "1.5 GB", want.cause, "fewer threads or workers", "not the same way again"} {
			if !strings.Contains(n.Text, s) {
				t.Errorf("note %d lacks %q: %s", i, s, n.Text)
			}
		}
	}
	got := r.actions()
	if len(got) != 3 || got[2].Action != "told" || got[2].Session != "" || !strings.Contains(got[2].Text, "the whole machine ran out") {
		t.Fatalf("actions %+v", got)
	}
}

// A pid is told to a session only while it is the program the look saw there.
func TestMemoryKillOfAReusedPidIsInNoSession(t *testing.T) {
	r, d, kills, _ := memoryRig(t, false)
	d.comm = func(pid int32) string {
		return map[int32]string{10: "claude", 20: "a-very-long-program-name"}[pid]
	}
	r.run(time.Minute)
	long, other, unnamed := kill9(r, 1, 20, "", ""), kill9(r, 2, 10, "", ""), kill9(r, 3, 21, "", "")
	long.Program = "a-very-long-pro" // the kernel keeps 15 bytes
	unnamed.Program = ""
	*kills = []oom.Kill{long, other, unnamed}
	r.run(time.Minute)
	got := r.actions()
	if len(got) != 3 || got[0].Session != "s1" || got[1].Session != "" || got[2].Session != "" {
		t.Fatalf("actions %+v", got)
	}
}

func TestMemoryKillOfAHobbTestIsOnlyRecorded(t *testing.T) {
	r, _, kills, _ := memoryRig(t, false)
	r.run(time.Minute)
	own := "/fpe2ea1.slice/hobb-" + heavyID + "-0000beef.scope"
	*kills = []oom.Kill{
		kill9(r, 1, 999, own, own),
		kill9(r, 2, 20, "/hobbspike.slice/fpspike-b.scope", "/hobbspike.slice/fpspike-b.scope"),
	}
	r.run(time.Minute)
	got := r.actions()
	if len(r.notes) != 0 || len(got) != 2 || got[0].Session != "" || got[1].Session != "" {
		t.Fatalf("notes %+v actions %+v", r.notes, got)
	}
}

func TestMemoryKillIsHandledOnceOverOverlapAndRestart(t *testing.T) {
	r, d, kills, asked := memoryRig(t, false)
	start := r.now
	r.run(30 * time.Second)
	// Looks never reach back before the watcher first started.
	if slices.ContainsFunc(*asked, func(at time.Time) bool { return at.Before(start) }) {
		t.Fatalf("looked before the start: %v", *asked)
	}
	*kills = []oom.Kill{kill9(r, 1, 20, "", "")}
	r.run(45 * time.Second) // within the overlap of a minute
	again := newMemoryDuty(d.state)
	again.since = d.since
	r.a.duties = []duty{again}
	r.run(30 * time.Second)
	if len(r.notes) != 1 || len(r.actions()) != 1 {
		t.Fatalf("notes %+v actions %+v", r.notes, r.actions())
	}
	// What the kernel killed while no watcher ran is still told.
	r.now = r.now.Add(time.Hour)
	*kills = append(*kills, kill9(r, 2, 7, "", ""))
	r.now = r.now.Add(time.Hour)
	last := newMemoryDuty(d.state)
	last.since = d.since
	r.a.duties = []duty{last}
	r.run(30 * time.Second)
	if len(r.actions()) != 2 {
		t.Fatalf("actions %+v", r.actions())
	}
}

func TestMemoryLogUnreadableIsSaidOnce(t *testing.T) {
	r, d, _, _ := memoryRig(t, false)
	d.since = func(time.Time) ([]oom.Kill, error) { return nil, errors.New("needs root") }
	r.a.duties = []duty{d, r.d}
	r.run(6 * time.Minute)
	if n := strings.Count(r.errs.String(), "needs root"); n != 1 || len(r.applied) != 1 {
		t.Fatalf("said %d times, limited %v: %s", n, r.applied, r.errs.String())
	}
}

func TestMemoryDryRunWritesNothing(t *testing.T) {
	r, _, kills, _ := memoryRig(t, true)
	r.run(time.Minute)
	*kills = []oom.Kill{kill9(r, 1, 20, "", "")}
	r.run(time.Minute)
	left, err := os.ReadDir(filepath.Dir(r.a.log))
	if err != nil || len(left) != 0 || len(r.notes) != 0 || strings.Count(r.out.String(), "python3") != 1 {
		t.Fatalf("left %v (%v), notes %v, out %s", left, err, r.notes, r.out.String())
	}
}

func TestMemoryStateIsSavedOnlyWhenItMatters(t *testing.T) {
	r, d, kills, _ := memoryRig(t, false)
	saved := func() string {
		b, err := os.ReadFile(d.state)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	r.run(15 * time.Second)
	first := saved()
	r.run(9 * time.Minute)
	if saved() != first {
		t.Fatal("saved again with nothing handled")
	}
	r.run(time.Minute)
	later := saved()
	if later == first {
		t.Fatal("not saved after ten minutes")
	}
	*kills = []oom.Kill{kill9(r, 1, 20, "", "")}
	r.run(15 * time.Second)
	if !strings.Contains(saved(), "oom:boot-1:1") {
		t.Fatalf("handled kill not saved at once: %s", saved())
	}
}
