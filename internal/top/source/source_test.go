//go:build linux

package source

import (
	"encoding/json"
	"fmt"
	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"github.com/Erioluwa-dev/hobb/internal/top"
	"os"
	"reflect"
	"testing"
	"time"
	"unsafe"
)

func TestAgents(t *testing.T) {
	now := time.Now()
	report := activity.Report{Time: now, Sessions: []activity.Session{
		{ID: "idle", Agent: "codex", Cwd: "/tmp/project", Status: activity.Idle},
		{ID: "wait", Name: "worker", Status: activity.Busy, Jobs: []activity.Job{{Pid: 1, Command: "bash -c bunx next start -H 127.0.0.1 -p 3110"}}},
		{ID: "end", Status: activity.Ended},
		{ID: "busy", Status: activity.Busy, Jobs: []activity.Job{{Command: "go test secret-token"}}},
	}}
	got := agents(report, scope.Budget{Waiting: []scope.Use{{Session: "wait"}}})
	if len(got) != 4 || got[0].ID != "busy" || got[1].State != top.Waiting || got[2].Name != "project" || got[3].State != top.Ended {
		t.Fatalf("agents: %+v", got)
	}
	if got[0].Jobs[0].Name != "go test" || got[1].Jobs[0].Name != "next start" {
		t.Fatalf("jobs: %+v %+v", got[0].Jobs, got[1].Jobs)
	}
}

func TestShortEvent(t *testing.T) {
	if got := shortEvent("something happened. More detail."); got != "something happened" {
		t.Fatal(got)
	}
}

func TestRealEventText(t *testing.T) {
	tests := map[string]string{
		"hobb archived the session in projects: idle for 13h. That frees 55 MB. Nothing is deleted; `claude --resume id` in that folder brings it back.": "archived an idle session in projects, 55 MB freed",
		"the kernel killed java, which held 2.4 GB of memory, because the job's own memory cap ran out. Run it smaller.":                                 "java hit its memory cap at 2.4 GB",
	}
	for in, want := range tests {
		if got := shortEvent(in); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestFailureLeavesOtherParts(t *testing.T) {
	f := t.TempDir() + "/file"
	if err := os.WriteFile(f, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOBB_HOME", f)
	got, err := New(nil).Look()
	if err != nil || len(got.Problems) == 0 || got.MemTotal == 0 {
		t.Fatalf("look: %+v, %v", got, err)
	}
}

func TestPrintRealLook(t *testing.T) {
	if os.Getenv("HOBB_PRINT_LOOK") != "1" {
		return
	}
	got, err := New(nil).Look()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(string(b))
}

func TestFreshWatcherDoesNotNeedLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/watch.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	got := New(nil).watcher(dir, func(s string) { t.Error(s) })
	if !got.On {
		t.Fatal("fresh watch.json should indicate a running watcher")
	}
}

func TestJobNameShellEval(t *testing.T) {
	got := jobName("/bin/bash -c source /tmp/snapshot.sh 2>/dev/null || true && eval 'npm test' ")
	if got != "npm test" {
		t.Fatalf("got %q", got)
	}
}

func TestAgentKeysAndBusy(t *testing.T) {
	s := New(nil)
	rep := activity.Report{Time: time.Now(), Runs: []activity.Run{{Hub: "hub", ID: "run", Status: "running"}}, Sessions: []activity.Session{
		{Pid: 12, DamiRun: "hub/run"}, {Pid: 13, CPU: 6}, {ID: "session", Pid: 14},
	}}
	first := s.agents(rep, scope.Budget{})
	states := map[string]top.State{}
	for _, a := range first {
		states[a.Key] = a.State
	}
	if len(states) != 3 || states["pid:12"] != top.Busy || states["pid:13"] != top.Unknown {
		t.Fatalf("first: %+v", first)
	}
	second := s.agents(rep, scope.Budget{})
	for _, a := range second {
		if a.Key == "pid:13" && a.State != top.Busy {
			t.Fatalf("second: %+v", second)
		}
	}
}

func TestJobsFilterAndNames(t *testing.T) {
	rep := activity.Report{Sessions: []activity.Session{{ID: "session", Jobs: []activity.Job{
		{Pid: 1, Command: `/bin/sh -c node "${PLUGIN_ROOT}/bin/x.js"`},
		{Pid: 2, Command: ""}, {Pid: 3, Command: "", CPU: 2},
	}}}}
	got := New(nil).agents(rep, scope.Budget{})[0].Jobs
	if len(got) != 2 || got[0].Name != "node x.js" || got[1].Name != "unknown" {
		t.Fatalf("jobs: %+v", got)
	}
}

func TestAlertsGroupFailedServices(t *testing.T) {
	readings := []health.Reading{{Key: "unit:c", Level: health.Critical}, {Key: "unit:a", Level: health.Critical}, {Key: "unit:b", Level: health.Critical}, {Key: "memory", Text: "memory high", Level: health.Warning}}
	got := alerts(readings)
	if len(got) != 2 || got[0].Text != "3 services failed: a, b, c" || got[0].Short != "3 services failed" || got[1].Short == "" {
		t.Fatalf("alerts: %+v", got)
	}
}

func TestFirstLookSamplesCPU(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	start := time.Now()
	look, err := New(nil).Look()
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if look.CPUBusy <= 0 {
		t.Fatal("first look did not measure CPU use")
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("first look did not sample for 300 ms")
	}
}

func TestWarmLookBudgetDoesNotSleep(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	s := New(nil)
	if _, err := s.Look(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := s.Look(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) >= scope.Look {
		t.Fatalf("warm look took %v", time.Since(start))
	}
}

func BenchmarkWarmLook(b *testing.B) {
	b.Setenv("HOBB_HOME", b.TempDir())
	s := New(nil)
	if _, err := s.Look(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.Look(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDuplicateAgentKeys(t *testing.T) {
	rep := activity.Report{Sessions: []activity.Session{{ID: "same", Pid: 1}, {ID: "same", Pid: 2}, {Pid: 3}, {ID: "pid:3", Pid: 4}}}
	seen := map[string]bool{}
	for _, a := range New(nil).agents(rep, scope.Budget{}) {
		if a.Key == "" || seen[a.Key] {
			t.Fatalf("duplicate key %q", a.Key)
		}
		seen[a.Key] = true
	}
}

func TestBudgetCPUsExcludeGrantedWork(t *testing.T) {
	if got := freeCPUs(4, 3, 2*time.Second, time.Second); got != 3 {
		t.Fatalf("free CPUs: %d", got)
	}
}

func TestUnidentifiedShellJob(t *testing.T) {
	if got := jobName("/bin/bash -c source /tmp/snapshot.sh"); got != "unknown" {
		t.Fatalf("got %q", got)
	}
}

func TestInferredAgentReasons(t *testing.T) {
	s := New(nil)
	rep := activity.Report{Runs: []activity.Run{{Hub: "hub", ID: "run", Status: "running"}}, Sessions: []activity.Session{
		{ID: "run", DamiRun: "hub/run", Why: "status unknown, checking"},
		{ID: "cpu", CPU: 6, Why: "status unknown, checking"},
		{ID: "wait", Why: "status unknown, checking"},
	}}
	b := scope.Budget{Waiting: []scope.Use{{Session: "wait"}}}
	s.agents(rep, b)
	for _, a := range s.agents(rep, b) {
		want := map[string]string{"run": "hub run run is running", "cpu": "using CPU now", "wait": "waiting for room"}[a.ID]
		if a.Why != want {
			t.Errorf("%s: got %q want %q", a.ID, a.Why, want)
		}
	}
}

func TestStaleWatcherScanCached(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/watch.json"
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	original := scanWatcher
	defer func() { scanWatcher = original }()
	scans := 0
	scanWatcher = func() bool { scans++; return scans == 1 }
	s := New(nil)
	first := s.watcher(dir, func(v string) { t.Error(v) })
	second := s.watcher(dir, func(v string) { t.Error(v) })
	if !first.On || !second.On || scans != 1 {
		t.Fatalf("first=%v second=%v scans=%d", first.On, second.On, scans)
	}
	s.watchScanAt = time.Now().Add(-30 * time.Second)
	third := s.watcher(dir, func(v string) { t.Error(v) })
	if third.On || scans != 2 {
		t.Fatalf("third=%v scans=%d", third.On, scans)
	}
}

func TestNestedJobsListedOnce(t *testing.T) {
	parent := activity.Job{Pid: 10, Command: "go test"}
	members := reflect.ValueOf(&parent).Elem().FieldByName("members")
	reflect.NewAt(members.Type(), unsafe.Pointer(members.UnsafeAddr())).Elem().Set(reflect.ValueOf([]activity.Member{{Pid: 10}, {Pid: 11}}))
	child := activity.Job{Pid: 11, Command: "go build"}
	got := New(nil).agents(activity.Report{Sessions: []activity.Session{{ID: "session", Jobs: []activity.Job{parent, child}}}}, scope.Budget{})[0].Jobs
	if len(got) != 1 || got[0].Pid != 10 {
		t.Fatalf("nested jobs: %+v", got)
	}
}
