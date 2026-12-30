package mcp

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
)

type activityCall struct {
	sample, idle time.Duration
}

type fakeActivity struct {
	mu        sync.Mutex
	calls     []activityCall
	active    int
	maxActive int
	hold      time.Duration
}

func (f *fakeActivity) Take(sample, idle time.Duration, _ func(string)) (activity.Report, error) {
	f.mu.Lock()
	f.calls = append(f.calls, activityCall{sample, idle})
	f.active++
	if f.active > f.maxActive {
		f.maxActive = f.active
	}
	hold := f.hold
	f.mu.Unlock()
	if hold > 0 {
		time.Sleep(hold)
	}
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return activity.Report{}, nil
}

func (f *fakeActivity) snapshot() ([]activityCall, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]activityCall(nil), f.calls...), f.maxActive
}

// Repeated agents and advise calls share the server's one sampler and keep
// each tool's own cold-reading window.
func TestAgentsAndAdviseReuseServerSampler(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("advice reads the machine only on Linux")
	}
	fa := &fakeActivity{}
	h := newHarness(t, func(d *Deps) { d.Activity = fa })
	h.mustOK("agents", map[string]any{})
	h.mustOK("advise", map[string]any{})
	calls, _ := fa.snapshot()
	want := []activityCall{
		{200 * time.Millisecond, agentIdle},
		{govern.Look, 3 * time.Hour},
	}
	if len(calls) != len(want) {
		t.Fatalf("activity calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
}

// Concurrent tool calls must not enter the sampler at the same time.
func TestConcurrentActivityCallsAreSerialized(t *testing.T) {
	fa := &fakeActivity{hold: 60 * time.Millisecond}
	h := newHarness(t, func(d *Deps) { d.Activity = fa })
	for i := range 2 {
		h.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a%d","method":"tools/call","params":{"name":"agents","arguments":{}}}`, i))
	}
	for range 2 {
		m := h.recv()
		res := m["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("agents failed: %v", res)
		}
	}
	calls, maxActive := fa.snapshot()
	if len(calls) != 2 {
		t.Fatalf("%d activity calls, want 2", len(calls))
	}
	if maxActive != 1 {
		t.Fatalf("%d concurrent activity calls, want 1", maxActive)
	}
}
