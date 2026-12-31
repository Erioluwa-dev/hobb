package main

import (
	"cmp"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// firstWait assumes holders finish on schedule and nobody passes the first
// waiter. Zero means there is no useful prediction.
func firstWait(b scope.Budget, now time.Time) time.Duration {
	if len(b.Waiting) == 0 {
		return 0
	}
	w := b.Waiting[0]
	if b.Memory >= w.Memory && b.Cores >= w.CPUs {
		return 0
	}
	holders := slices.Clone(b.Holding)
	remaining := func(u scope.Use) time.Duration { return u.Since.Add(u.For).Sub(now) }
	for _, u := range holders {
		if u.For <= 0 || u.Since.After(now) || remaining(u) <= 0 {
			return 0
		}
	}
	slices.SortFunc(holders, func(a, b scope.Use) int { return cmp.Compare(remaining(a), remaining(b)) })
	mem := w.Memory - min(w.Memory, b.Memory)
	cpus := w.CPUs - min(w.CPUs, b.Cores)
	for _, u := range holders {
		mem -= min(mem, u.Memory)
		cpus -= min(cpus, u.CPUs)
		if mem == 0 && cpus == 0 {
			return remaining(u)
		}
	}
	return 0
}
