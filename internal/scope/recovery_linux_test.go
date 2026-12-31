package scope_test

import (
	"fmt"
	"testing"
	"time"
)

// A client killed while it waits must not keep its place in the queue.
func TestAnAbandonedWaiterIsForgotten(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 0
	r := want("session-a", 2*gib, 1)
	r.Wait = time.Second
	checked := false
	b.onSleep = func() {
		if checked {
			return
		}
		checked = true
		b.dead[job1] = true
		got, err := e.Budget(0)
		if err != nil || len(got.Waiting) != 0 {
			t.Errorf("the abandoned waiter is still listed: %+v, %v", got, err)
		}
	}
	if _, err := e.Start(job1, r, nil); err == nil {
		t.Fatal("the job started with no room")
	}
	got, err := e.Budget(0)
	if err != nil || len(got.Waiting) != 0 || len(got.Holding) != 0 {
		t.Errorf("after the refusal: %+v, %v", got, err)
	}
}

// A client killed while it runs gives its promise back once its scope is empty.
func TestAnAbandonedRunInAnEmptyScopeGivesItsPlaceBack(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 2), nil); err != nil {
		t.Fatal(err)
	}
	b.dead[job1] = true
	if n := e.Outstanding(); n != 0 {
		t.Errorf("an empty scope still holds %d", n)
	}
	got, err := e.Budget(0)
	if err != nil || len(got.Holding) != 0 || got.Cores != 4 {
		t.Errorf("budget %+v, %v", got, err)
	}
	if _, err := e.Start(job2, want("session-b", 4*gib, 1), nil); err != nil {
		t.Errorf("after the client ended: %v", err)
	}
}

// What a dead client left running in its scope keeps the promise until the scope
// is empty again.
func TestAPopulatedOrphanScopeStillHoldsItsPlace(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.fills(e, j, gib, 1)
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)})
	b.available = 4 * gib
	b.dead[job1] = true
	if n := e.Outstanding(); n != 2*gib {
		t.Errorf("the orphan holds %d, want 2 GiB", n)
	}
	got, err := e.Budget(0)
	if err != nil || len(got.Holding) != 1 || got.Holding[0].Used != gib || got.Cores != 2 {
		t.Errorf("budget %+v, %v", got, err)
	}
	if _, err := e.Start(job2, want("session-b", 2*gib, 1), nil); err == nil {
		t.Error("a job started beside the populated orphan")
	}
	// Once empty, it holds nothing and is forgotten.
	b.fills(e, j, 0, 0)
	b.slice(e, map[string]string{"memory.current": "0"})
	b.available = 5 * gib
	if n := e.Outstanding(); n != 0 {
		t.Errorf("the emptied orphan still holds %d", n)
	}
	if _, err := e.Start(job2, want("session-b", 2*gib, 1), nil); err != nil {
		t.Errorf("after the orphan emptied: %v", err)
	}
}

// A dead waiter whose pid now belongs to another process is forgotten too.
func TestAReusedPidForgetsAnAbandonedWaiter(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 0
	const reused = uint64(9000)
	r := want("session-a", 2*gib, 1)
	r.Wait = time.Second
	checked := false
	b.onSleep = func() {
		if checked {
			return
		}
		checked = true
		b.dead[job1] = true
		e.Born = func(pid int32) (uint64, bool) {
			if pid == job1 {
				return reused, true
			}
			return uint64(pid), !b.dead[pid]
		}
		got, err := e.Budget(0)
		if err != nil || len(got.Waiting) != 0 {
			t.Errorf("the waiter survived pid reuse: %+v, %v", got, err)
		}
	}
	if _, err := e.Start(job1, r, nil); err == nil {
		t.Fatal("the job started with no room")
	}
}

// A populated orphan keeps holding its place when its dead pid is reused by
// another process, and is dropped when its own scope empties.
func TestAReusedPidKeepsAPopulatedOrphanScope(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.fills(e, j, gib, 1)
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)})
	b.available = 4 * gib
	const reused = uint64(9000)
	e.Born = func(pid int32) (uint64, bool) {
		if pid == job1 {
			return reused, true
		}
		return uint64(pid), !b.dead[pid]
	}
	if n := e.Outstanding(); n != 2*gib {
		t.Errorf("the reused pid holds %d, want 2 GiB for the orphan", n)
	}
	got, err := e.Budget(0)
	if err != nil || len(got.Holding) != 1 || got.Holding[0].Used != gib {
		t.Errorf("budget %+v, %v", got, err)
	}
	// A new job for the reused pid gets its own place beside the orphan.
	b.dead = map[int32]bool{}
	b.cgroups[job1] = own
	if _, err := e.Start(job1, want("session-b", gib, 1), nil); err != nil {
		t.Errorf("the new owner of the pid: %v", err)
	}
	// When the old scope empties it is dropped, leaving the new job.
	b.fills(e, j, 0, 0)
	b.slice(e, map[string]string{"memory.current": "0"})
	if n := e.Outstanding(); n != gib {
		t.Errorf("outstanding %d, want only the new job's 1 GiB", n)
	}
}
