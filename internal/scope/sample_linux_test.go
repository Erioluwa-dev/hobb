package scope

import (
	"runtime"
	"testing"
	"time"
)

func TestSampledCores(t *testing.T) {
	at := time.Unix(1000, 0)
	before := lookSample{key: "a", at: at, idle: 100, all: 200, granted: []time.Duration{time.Second}}
	// 400ms later: half the ticks were idle, and the grant used 0.4 core.
	good := func() lookSample {
		return lookSample{key: "a", at: at.Add(400 * time.Millisecond), idle: 150, all: 300,
			granted: []time.Duration{time.Second + 160*time.Millisecond}}
	}
	want := max(0, float64(runtime.NumCPU())/2-0.4)
	if got, ok := sampledCores(before, good()); !ok || got < want-1e-9 || got > want+1e-9 {
		t.Errorf("sampledCores = %v, %v; want %v, true", got, ok, want)
	}
	for _, d := range []time.Duration{300 * time.Millisecond, 500 * time.Millisecond} {
		c := good()
		c.at = at.Add(d)
		if _, ok := sampledCores(before, c); !ok {
			t.Errorf("an interval of %s was refused", d)
		}
	}
	for name, change := range map[string]func(*lookSample){
		"another grant, same count": func(c *lookSample) { c.key = "b" },
		"too brief":                 func(c *lookSample) { c.at = at.Add(299 * time.Millisecond) },
		"stale":                     func(c *lookSample) { c.at = at.Add(501 * time.Millisecond) },
		"total stood still":         func(c *lookSample) { c.all = 200 },
		"total went back":           func(c *lookSample) { c.all = 199 },
		"idle went back":            func(c *lookSample) { c.idle = 99 },
		"more idle than total":      func(c *lookSample) { c.idle = 201 },
		"grant counter went back":   func(c *lookSample) { c.granted[0] = 0 },
		"grant counter missing":     func(c *lookSample) { c.granted = nil },
	} {
		c := good()
		change(&c)
		if got, ok := sampledCores(before, c); ok {
			t.Errorf("%s: sampledCores = %v, true; want it refused", name, got)
		}
	}
}

func TestRememberKeepsAUsableSample(t *testing.T) {
	start := time.Unix(1000, 0)
	sample := func(key string, d time.Duration) lookSample {
		n := uint64(d / time.Millisecond)
		return lookSample{key: key, at: start.Add(d), idle: n, all: 2*n + 1}
	}
	for _, ms := range []int{1, 50, 99, 100, 101, 150, 200} {
		every := time.Duration(ms) * time.Millisecond
		var history []lookSample
		for d := time.Duration(0); d < 3*time.Second; d += every {
			current := sample("a", d)
			if _, ok := recentCores(history, current); !ok && d >= 400*time.Millisecond {
				t.Fatalf("calls every %s: no usable sample at %s", every, d)
			}
			history = remember(history, current)
			if len(history) > 6 {
				t.Fatalf("calls every %s: history grew to %d", every, len(history))
			}
		}
	}

	// A cold look samples before and after its sleep. The next call still
	// has the one from before.
	history := remember(remember(nil, sample("a", 0)), sample("a", Look))
	if _, ok := recentCores(history, sample("a", Look+time.Millisecond)); !ok {
		t.Error("the sample from before the sleep was lost")
	}
	if got := remember(history, sample("a", 0)); len(got) != len(history) {
		t.Error("a late, older sample changed the history")
	}
	changed := remember(history, sample("b", 400*time.Millisecond))
	if len(changed) != 1 || changed[0].key != "b" {
		t.Errorf("after the grants changed the history is %v", changed)
	}
}
