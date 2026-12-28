package act_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/act"
)

var (
	start = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	jobA  = act.Job{Session: "session-a", Pid: 41, Start: 100}
	jobB  = act.Job{Session: "session-b", Pid: 42, Start: 200}
)

// rig feeds a machine one look a minute and applies what it decides.
type rig struct {
	t      *testing.T
	m      *act.Machine
	now    time.Time
	limits []act.Limit
}

func newRig(t *testing.T) *rig { return &rig{t: t, m: act.New(act.State{}), now: start} }

func (r *rig) step(ok, short bool, culprits ...act.Job) act.Decision {
	r.now = r.now.Add(time.Minute)
	d := r.m.Next(act.Look{Now: r.now, OK: ok, Short: short, Culprits: culprits, Limits: r.limits})
	for _, j := range d.Limit {
		r.m.Limited(j, r.now)
		r.limits = append(r.limits, act.Limit{ID: id(j), Job: j})
	}
	for _, u := range d.Undo {
		r.m.Undone(u.Job, r.now)
		r.drop(u.ID)
	}
	return d
}

func (r *rig) drop(gone string) {
	var keep []act.Limit
	for _, l := range r.limits {
		if l.ID != gone {
			keep = append(keep, l)
		}
	}
	r.limits = keep
}

func id(j act.Job) string { return j.Session + "-limit" }

// run repeats a look n times and returns how many minutes in it first acted.
func (r *rig) run(n int, ok, short bool, culprits ...act.Job) (limited, undone int) {
	for i := 1; i <= n; i++ {
		d := r.step(ok, short, culprits...)
		if len(d.Limit) > 0 && limited == 0 {
			limited = i
		}
		if len(d.Undo) > 0 && undone == 0 {
			undone = i
		}
	}
	return limited, undone
}

// A look that starts a timer is minute 1, so five minutes are full at look 6.
const held = 6

func TestLimitsAfterFiveMinutesAndUndoesAfterFiveCalm(t *testing.T) {
	r := newRig(t)
	if got, _ := r.run(held, true, true, jobA); got != held {
		t.Fatalf("limited at look %d", got)
	}
	// The limited job leaves the advice; pressure alone judges recovery.
	if _, got := r.run(held, true, true); got != 0 {
		t.Fatalf("undone while short at %d", got)
	}
	if _, got := r.run(held, true, false); got != held {
		t.Fatalf("undone at look %d", got)
	}
}

func TestNothingWithoutAnUnbrokenFiveMinutes(t *testing.T) {
	for name, gap := range map[string]func(r *rig){
		"flapping":       func(r *rig) { r.step(true, false) },
		"failed reading": func(r *rig) { r.step(false, true, jobA) },
		"other culprit":  func(r *rig) { r.step(true, true, jobB) },
		"watcher asleep": func(r *rig) { r.now = r.now.Add(time.Hour) },
		"other start":    func(r *rig) { r.step(true, true, act.Job{Session: "session-a", Pid: 41, Start: 101}) },
	} {
		r := newRig(t)
		for range 4 {
			if got, _ := r.run(4, true, true, jobA); got != 0 {
				t.Fatalf("%s: limited", name)
			}
			gap(r)
		}
	}
}

func TestCulpritsThatSwapPlacesKeepTheirTimes(t *testing.T) {
	r := newRig(t)
	for range 3 {
		r.step(true, true, jobA, jobB)
		r.step(true, true, jobB, jobA)
	}
	if len(r.limits) != 1 {
		t.Fatalf("%+v", r.limits)
	}
	r.step(true, true, jobA, jobB)
	if len(r.limits) != 2 {
		t.Fatalf("one a look: %+v", r.limits)
	}
}

func TestFailedReadingTriggersNothingAndRestartsRecovery(t *testing.T) {
	r := newRig(t)
	r.run(held, true, true, jobA)
	r.run(4, true, false)
	r.limits[0].Ended = true
	if d := r.step(false, false); len(d.Undo)+len(d.Limit) != 0 {
		t.Fatalf("acted on a failed reading: %+v", d)
	}
	r.limits[0].Ended = false
	if _, got := r.run(held, true, false); got != held {
		t.Fatalf("undone at look %d", got)
	}
}

func TestJobThatEndedIsUndoneAtOnce(t *testing.T) {
	r := newRig(t)
	r.run(held, true, true, jobA)
	r.limits[0].Ended = true
	if _, got := r.run(1, true, true); got != 1 {
		t.Fatal("not undone")
	}
}

func TestAgainOnlyAfterAQuarterHourAndTheThirdTimeStays(t *testing.T) {
	r := newRig(t)
	r.run(held, true, true, jobA)
	r.run(held, true, false)
	// 5 minutes of holding it is not enough, 15 must have passed.
	if got, _ := r.run(20, true, true, jobA); got != 15 {
		t.Fatalf("limited again at look %d", got)
	}
	r.run(held, true, false)
	if got, _ := r.run(20, true, true, jobA); got != 15 {
		t.Fatalf("third limit at look %d", got)
	}
	if _, got := r.run(30, true, false); got != 0 {
		t.Fatalf("third limit undone at look %d", got)
	}
	r.limits[0].Ended = true
	if _, got := r.run(1, true, false); got != 1 {
		t.Fatal("not undone when the job ended")
	}
}

func TestRestartKeepsCountsAndAdoptsLimits(t *testing.T) {
	r := newRig(t)
	r.run(held, true, true, jobA)
	restart := func() {
		b, err := json.Marshal(r.m.State())
		if err != nil {
			t.Fatal(err)
		}
		var s act.State
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		r.m = act.New(s)
	}
	r.run(4, true, false)
	restart()
	if _, got := r.run(held, true, false); got != held {
		t.Fatalf("adopted limit undone at look %d", got)
	}
	restart()
	if got, _ := r.run(10, true, true, jobA); got != 0 {
		t.Fatalf("cooldown forgotten, limited at %d", got)
	}
}

func TestPendingLimitIsUndone(t *testing.T) {
	r := newRig(t)
	r.limits = []act.Limit{{ID: id(jobA), Job: jobA, Pending: true}}
	if _, got := r.run(1, true, true); got != 1 {
		t.Fatal("pending limit kept")
	}
}

// A person who takes the limit off, or over, has decided.
func TestLimitAPersonTookIsLeftAlone(t *testing.T) {
	r := newRig(t)
	r.run(held, true, true, jobA)
	r.step(true, true)
	r.limits = nil
	if got, _ := r.run(60, true, true, jobA); got != 0 {
		t.Fatalf("limited again at look %d", got)
	}
}

func TestRefusedLimitIsTriedAgainLater(t *testing.T) {
	m := act.New(act.State{})
	var tried []int
	for i := range 12 {
		now := start.Add(time.Duration(i) * time.Minute)
		d := m.Next(act.Look{Now: now, OK: true, Short: true, Culprits: []act.Job{jobA}})
		for _, j := range d.Limit {
			tried = append(tried, i)
			m.Refused(j)
		}
	}
	if len(tried) != 2 || tried[0] != 5 || tried[1] != 11 {
		t.Fatalf("tried at %v", tried)
	}
}
