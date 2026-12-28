package scope

import (
	"slices"
	"testing"
	"time"
)

var t0 = time.Unix(100000, 0)

// asks is a waiter that asked n seconds after t0 and has just looked.
func asks(id, session string, mem uint64, n int) Waiter {
	return Waiter{Grant: Grant{ID: id, Session: session, Memory: mem, CPUs: 1, At: t0.Add(time.Duration(n) * time.Second)}, Seen: t0}
}

func starts(t *testing.T, want []string, w []Waiter, held map[string]int, served map[string]time.Time, r room) {
	t.Helper()
	if got := next(w, held, served, r, t0); !slices.Equal(got, want) {
		t.Errorf("may start %q, want %q", got, want)
	}
}

func TestSessionsTakeTurns(t *testing.T) {
	big := room{Memory: 100, Most: 100, CPUs: 8, AllCPUs: 8}
	one := room{Memory: 1, Most: 100, CPUs: 8, AllCPUs: 8}
	// a asked first twice, b once: a, b, a.
	w := []Waiter{asks("a1", "a", 1, 1), asks("a2", "a", 1, 2), asks("b1", "b", 1, 3)}
	starts(t, []string{"a1", "b1", "a2"}, w, nil, nil, big)
	// Fewest live grants first.
	starts(t, []string{"b1"}, w, map[string]int{"a": 1}, nil, one)
	// Then the one served longest ago.
	starts(t, []string{"b1"}, w, nil, map[string]time.Time{"a": t0, "b": t0.Add(-time.Minute)}, one)
	starts(t, []string{"a1"}, w, nil, nil, one)
}

func TestCoresAreNotGivenTwice(t *testing.T) {
	w := []Waiter{asks("a1", "a", 1, 1), asks("b1", "b", 1, 2)}
	starts(t, []string{"a1"}, w, nil, nil, room{Memory: 10, Most: 10, CPUs: 1, AllCPUs: 4})
}

func TestPassingHasABound(t *testing.T) {
	r := room{Memory: 2, Most: 100, CPUs: 8, AllCPUs: 8}
	big, small := asks("big", "a", 5, 1), asks("small", "b", 1, 2)
	for name, c := range map[string]struct {
		passed int
		since  time.Duration
		want   []string
	}{
		"never passed":    {0, 0, []string{"small"}},
		"passed twice":    {2, time.Minute, []string{"small"}},
		"passed 3 times":  {3, time.Minute, nil},
		"for ten minutes": {1, 10 * time.Minute, nil},
	} {
		t.Run(name, func(t *testing.T) {
			big := big
			big.Passed = c.passed
			if c.passed > 0 {
				big.PassedAt = t0.Add(-c.since)
			}
			starts(t, c.want, []Waiter{big, small}, nil, nil, r)
		})
	}
	// Once it fits it goes first, whatever the turns say.
	big.Passed = 3
	starts(t, []string{"big"}, []Waiter{small, big}, map[string]int{"a": 5}, nil, room{Memory: 5, Most: 100, CPUs: 8, AllCPUs: 8})
}

func TestTheHopelessBlockNobody(t *testing.T) {
	big := asks("big", "a", 50, 1)
	big.Passed, big.PassedAt = 9, t0.Add(-time.Hour)
	starts(t, []string{"small"}, []Waiter{big, asks("small", "b", 1, 2)}, nil, nil, room{Memory: 2, Most: 40, CPUs: 8, AllCPUs: 8})
}

func TestAWaiterThatStoppedLookingIsSkipped(t *testing.T) {
	stuck := asks("stuck", "a", 1, 1)
	stuck.Seen = t0.Add(-time.Minute)
	stuck.Passed, stuck.PassedAt = 9, t0.Add(-time.Hour)
	starts(t, []string{"b1"}, []Waiter{stuck, asks("b1", "b", 1, 2)}, nil, nil, room{Memory: 9, Most: 9, CPUs: 8, AllCPUs: 8})
}
