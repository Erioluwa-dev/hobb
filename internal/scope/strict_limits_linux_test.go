package scope_test

import "testing"

// A strict nested max-only run asks for a cap equal to its --max, not the
// outer job's larger memory.
func TestAStrictNestedMaxOnlyRunMustMatchItsScopesCap(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 3*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	b.cgroups[job2] = b.cgroups[job1]
	r := want("session-a", 0, 1)
	r.Max = gib
	r.Strict = true
	calls := len(b.calls)
	in, err := e.Start(job2, r, nil)
	if err == nil || in.Nested || len(b.calls) != calls {
		t.Errorf("err = %v, job %+v, %d new calls", err, in, len(b.calls)-calls)
	}
}

// A strict nested max-only run with the same cap as its outer scope is accepted.
func TestAStrictNestedMaxOnlyRunWithTheSameCapIsAccepted(t *testing.T) {
	b, e := newRunBox(t)
	r := want("session-a", 0, 1)
	r.Max = 3 * gib
	r.Strict = true
	outer, err := e.Start(job1, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.cgroups[job2] = b.cgroups[job1]
	calls := len(b.calls)
	in, err := e.Start(job2, r, nil)
	if err != nil || !in.Nested || in.ID != outer.ID || in.Cap != outer.Cap || len(b.calls) != calls {
		t.Errorf("err = %v, job %+v, outer %+v, %d new calls", err, in, outer, len(b.calls)-calls)
	}
}

// A strict fresh grant with a max below the minimum room must not be raised
// above the max it asked for.
func TestAStrictFreshRunDoesNotExceedItsRequestedMax(t *testing.T) {
	_, e := newRunBox(t)
	r := want("session-a", 0, 1)
	r.Max = gib / 2
	r.Strict = true
	j, err := e.Start(job1, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j.Memory != r.Max || j.Cap != r.Max || e.Outstanding() != r.Max {
		t.Errorf("job %+v, outstanding %d, asked max %d", j, e.Outstanding(), r.Max)
	}
}

// A strict fresh max-only grant above the minimum room keeps the maximum room.
func TestAStrictFreshMaxOnlyRunKeepsItsMaxAboveTheMinimumRoom(t *testing.T) {
	_, e := newRunBox(t)
	r := want("session-a", 0, 1)
	r.Max = 3 * gib
	r.Strict = true
	j, err := e.Start(job1, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j.Memory != gib || j.Cap != 3*gib {
		t.Errorf("job %+v", j)
	}
}
