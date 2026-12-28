package govern

import (
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

func TestAdviceCarriesProcessStartTime(t *testing.T) {
	started := time.Unix(1_700_000_000, 0)
	a := Advise(machine(), report(activity.Job{Pid: 10, Command: "render", CPU: 290, Started: started}), nil)
	if len(a.Items) != 1 || a.Items[0].Started == nil || !a.Items[0].Started.Equal(started) {
		t.Fatalf("advice lost process start time: %+v", a.Items)
	}
}

func machine() Machine {
	return Machine{CPUs: 4, CPUNow: 70, CPUMinute: 60, MemoryTotal: 8 << 30, MemoryFree: 5 << 30}
}

func report(jobs ...activity.Job) activity.Report {
	return activity.Report{Sessions: []activity.Session{{ID: "s1", Agent: "claude", Name: "film", Jobs: jobs}, {ID: "s2", Agent: "claude", Name: "old", Unused: true, Private: 90 << 20}}}
}

func TestAdviceNamesOnlyTheHog(t *testing.T) {
	r := report(activity.Job{Pid: 10, Command: "render", CPU: 290}, activity.Job{Pid: 11, Command: "lint", CPU: 40}, activity.Job{Pid: 12, Command: "tsc", CPU: 105})
	a := Advise(machine(), r, nil)
	if len(a.Items) != 1 || a.Items[0].Pid != 10 || !strings.Contains(a.Items[0].Command, "limit 10") || a.Room.OK {
		t.Fatalf("%+v", a)
	}
	a = Advise(machine(), r, map[int32]bool{10: true})
	if len(a.Items) != 1 || a.Items[0].Command != "" {
		t.Fatalf("a limited job is offered again: %+v", a.Items)
	}
}

func TestNoAdviceWithoutAShortage(t *testing.T) {
	r := report(activity.Job{Pid: 10, Command: "render", CPU: 390})
	for name, m := range map[string]Machine{
		"busy but nothing waits": {CPUs: 4, CPUNow: 5, CPUMinute: 5, MemoryTotal: 8 << 30, MemoryFree: 5 << 30},
		"a blip":                 {CPUs: 4, CPUNow: 90, CPUMinute: 10, MemoryTotal: 8 << 30, MemoryFree: 5 << 30},
		"an old spike":           {CPUs: 4, CPUNow: 3, CPUMinute: 60, MemoryTotal: 8 << 30, MemoryFree: 5 << 30},
	} {
		if a := Advise(m, r, nil); len(a.Items) != 0 || !a.Room.OK {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestManySmallJobsHaveNoCulprit(t *testing.T) {
	var jobs []activity.Job
	for i := range 8 {
		jobs = append(jobs, activity.Job{Pid: int32(10 + i), CPU: 50})
	}
	if a := Advise(machine(), report(jobs...), nil); len(a.Items) != 1 || a.Items[0].Pid != 0 || a.Items[0].Command != "" {
		t.Fatalf("%+v", a.Items)
	}
}

func TestShortMemoryOffersUnusedSessionsNeverACap(t *testing.T) {
	m := Machine{CPUs: 4, MemoryTotal: 8 << 30, MemoryFree: 500 << 20}
	a := Advise(m, report(activity.Job{Pid: 10, Command: "tsc", Private: 4 << 30}), nil)
	if a.Room.OK || len(a.Items) != 2 || !strings.Contains(a.Items[0].Command, "archive session s2") || a.Items[1].Pid != 10 || a.Items[1].Command != "" {
		t.Fatalf("%+v", a)
	}
}

func TestAdviceCarriesNoYesAndNoArguments(t *testing.T) {
	m := machine()
	m.MemoryFree, m.MemoryStall = 1<<29, 20
	job := activity.Job{Pid: 10, Command: "/opt/bin/render --token=hunter2 film.py", CPU: 390, Private: 4 << 30}
	a := Advise(m, report(job), nil)
	if len(a.Items) < 3 {
		t.Fatalf("%+v", a.Items)
	}
	for _, i := range a.Items {
		if strings.Contains(i.Command, "--yes") || strings.Contains(i.Text+i.Command, "hunter2") {
			t.Errorf("%+v", i)
		}
	}
}

func TestAJobInHobbsSliceYieldsAlready(t *testing.T) {
	const scoped, plain = "/hobb.slice/hobb-a.scope", "/user.slice/session-1.scope"
	for name, c := range map[string]struct {
		groups map[int32]string
		yields bool
	}{
		"scoped":           {map[int32]string{10: scoped, 11: scoped}, true},
		"one has ended":    {map[int32]string{10: scoped}, true},
		"mixed":            {map[int32]string{10: scoped, 11: plain}, false},
		"not scoped":       {map[int32]string{10: plain, 11: plain}, false},
		"a name like it":   {map[int32]string{10: "/my-hobb.slice.d/a", 11: scoped}, false},
		"nothing to go by": {nil, false},
	} {
		got := inYieldSlice([]activity.Member{{Pid: 10}, {Pid: 11}}, func(pid int32) string { return c.groups[pid] })
		if got != c.yields {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestPromisedMemoryIsNoRoom(t *testing.T) {
	m := Machine{CPUs: 4, MemoryTotal: 8 << 30, MemoryFree: 4 << 30}
	if r := Room(m); !r.OK {
		t.Fatalf("%+v", r)
	}
	m.Promised = 3 << 30
	if r := Room(m); r.OK || r.Short != "memory" || !strings.Contains(r.Reason, "1024 MB") {
		t.Errorf("%+v", r)
	}
	m.Promised = 9 << 30 // more than is free, for a moment
	if r := Room(m); r.OK {
		t.Errorf("%+v", r)
	}
}
