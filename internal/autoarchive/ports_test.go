package autoarchive_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// launched records a group pid started for idA that has left its tree and
// dropped its markers, so only the hook's record ties it to the session.
func launched(w *world, pid int32) {
	w.facts.Recorded = []session.Session{{ID: idA, Groups: []session.Group{{Root: pid, Created: int64(pid) * 10}}}}
}

func TestPortsTheAgentItselfListensOnDoNotBlock(t *testing.T) {
	w := quiet(t)
	w.procs[100].Ports = []uint32{33557}
	if ok, why := w.check(t, idA, 12*time.Hour); !ok {
		t.Fatal(why)
	}
}

func TestPortsBelowOrLaunchedByTheAgentBlock(t *testing.T) {
	cases := map[string]struct {
		change func(*world)
		why    string
	}{
		"a helper": {func(w *world) { w.procs[101].Ports = []uint32{3000} }, "something it started is listening"},
		"a helper sharing the agent's port": {func(w *world) {
			w.procs[100].Ports, w.procs[101].Ports = []uint32{3000}, []uint32{3000}
		}, "something it started is listening"},
		"a child the report does not credit to it": {func(w *world) {
			w.tweak = func(*activity.Report) { w.proc(200, 101, "node").Ports = []uint32{3000} }
		}, "something it started is listening"},
		"a launched group": {func(w *world) {
			w.proc(900, 1, "node").Ports = []uint32{3000}
			launched(w, 900)
		}, "something it started is listening"},
		"below a launched group": {func(w *world) {
			w.proc(900, 1, "sh")
			w.proc(901, 900, "node").Ports = []uint32{3000}
			launched(w, 900)
		}, "something it started is listening"},
		"a port nobody is seen to own": {func(w *world) {
			w.procs[100].Ports = []uint32{3000}
			w.facts.Listening = func(int32) ([]uint32, error) { return nil, nil }
		}, "cannot tell who owns port 3000"},
		"the agent's ports unreadable": {func(w *world) {
			w.facts.Listening = failingFor(100)
		}, "cannot tell what is listening"},
		"a helper's ports unreadable": {func(w *world) {
			w.facts.Listening = failingFor(101)
		}, "cannot tell what is listening"},
		"ports not looked at":  {func(w *world) { w.facts.Listening = nil }, "cannot tell what is listening"},
		"process tree unknown": {func(w *world) { w.tweakFacts = func(p map[int32]int32) map[int32]int32 { return nil } }, "process table"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := quiet(t)
			c.change(w)
			if ok, why := w.check(t, idA, 12*time.Hour); ok || !strings.Contains(why, c.why) {
				t.Fatalf("ok=%v why=%q, want %q", ok, why, c.why)
			}
		})
	}
}

// A recycled pid is not the group that was launched.
func TestARecycledGroupPidDoesNotBlock(t *testing.T) {
	w := quiet(t)
	w.proc(900, 1, "node").Ports = []uint32{3000}
	w.facts.Recorded = []session.Session{{ID: idA, Groups: []session.Group{{Root: 900, Created: 1}}}}
	if ok, why := w.check(t, idA, 12*time.Hour); !ok {
		t.Fatal(why)
	}
}

func failingFor(bad int32) func(int32) ([]uint32, error) {
	return func(pid int32) ([]uint32, error) {
		if pid == bad {
			return nil, errors.New("denied")
		}
		return nil, nil
	}
}
