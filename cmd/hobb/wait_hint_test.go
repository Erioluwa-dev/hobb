package main

import (
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

func TestFirstWaitNeedsBothResources(t *testing.T) {
	now := time.Now()
	b := scope.Budget{Total: 100, CPUs: 4, Waiting: []scope.Use{{Memory: 50, CPUs: 2}}, Holding: []scope.Use{{Since: now, For: 10 * time.Second, Memory: 20, CPUs: 2}, {Since: now, For: 5 * time.Second, Memory: 50, CPUs: 1}}}
	if got := firstWait(b, now); got != 10*time.Second {
		t.Fatalf("wait %s", got)
	}
	b.Holding[0].For = 0
	if got := firstWait(b, now); got != 0 {
		t.Fatalf("unknown wait %s", got)
	}
	b.Holding[0].For = time.Second
	if got := firstWait(b, now.Add(time.Minute)); got != 0 {
		t.Fatalf("overdue wait %s", got)
	}
}
