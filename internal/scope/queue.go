package scope

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Grant is what one job was given.
type Grant struct {
	ID      string `json:"id"`
	Session string `json:"session,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Label   string `json:"label,omitempty"`
	Memory  uint64 `json:"memory_bytes"`
	// Sized says the memory was asked for, and so is the job's cap.
	Sized bool `json:"sized,omitempty"`
	// Cap is the memory its scope may use.
	Cap   uint64 `json:"cap_bytes,omitempty"`
	CPUs  int    `json:"cpus,omitempty"`
	Pid   int32  `json:"pid"`
	Start uint64 `json:"start_ticks"`
	Boot  string `json:"boot_id"`
	// Scope is the job's cgroup, from the root of the tree.
	Scope string        `json:"scope,omitempty"`
	At    time.Time     `json:"at"`
	For   time.Duration `json:"for,omitempty"`
	// Enter marks the short place enter holds for a command it has moved.
	Enter bool `json:"enter,omitempty"`
	// Failed says the command is over: what it left running holds only what it uses.
	Failed bool `json:"failed,omitempty"`
}

// Waiter is a grant not yet given. At is when it asked.
type Waiter struct {
	Grant
	// Seen is when it last looked: one that is stopped must block nobody.
	Seen     time.Time `json:"seen"`
	Passed   int       `json:"passed,omitempty"`
	PassedAt time.Time `json:"passed_at,omitzero"`
	// ClosedAt is since when nobody may pass it.
	ClosedAt time.Time `json:"closed_at,omitzero"`
}

// Look is how long a budget measures the CPU.
const Look = 300 * time.Millisecond

const (
	passes     = 3
	passedFor  = 10 * time.Minute
	closedFor  = 10 * time.Minute
	silentFrom = 10 * time.Second
)

// room is what is free for one more start, and what would be with every heavy
// job gone.
type room struct {
	Memory, Most  uint64
	CPUs, AllCPUs int
}

func (r room) fits(w Waiter) bool     { return w.Memory <= r.Memory && w.CPUs <= r.CPUs }
func (r room) possible(w Waiter) bool { return w.Memory <= r.Most && w.CPUs <= r.AllCPUs }

// closed reports whether w has been passed as often, or as long, as anyone may be.
func (w Waiter) closed(now time.Time) bool {
	return w.Passed >= passes || !w.PassedAt.IsZero() && now.Sub(w.PassedAt) >= passedFor
}

// tend opens the way past w again once it was closed long enough: what w waits
// for may run for hours, and the others would stand idle beside free room.
func (w *Waiter) tend(now time.Time) {
	switch {
	case !w.closed(now):
	case w.ClosedAt.IsZero():
		w.ClosedAt = now
	case now.Sub(w.ClosedAt).Abs() >= closedFor:
		w.Passed, w.PassedAt, w.ClosedAt = 0, time.Time{}, time.Time{}
	}
}

// silent reports whether w stopped looking.
func (w Waiter) silent(now time.Time) bool { return now.Sub(w.Seen).Abs() >= silentFrom }

// turn is the order among those waiting: the session with the fewest jobs, then
// the one served longest ago, then whoever asked first.
func turn(held map[string]int, served map[string]time.Time) func(a, b Waiter) int {
	return func(a, b Waiter) int {
		return cmp.Or(cmp.Compare(held[a.Session], held[b.Session]),
			served[a.Session].Compare(served[b.Session]),
			a.At.Compare(b.At), strings.Compare(a.ID, b.ID))
	}
}

// next returns the waiters that may start now, in the order they would.
func next(waiting []Waiter, held map[string]int, served map[string]time.Time, r room, now time.Time) []string {
	left := slices.DeleteFunc(slices.Clone(waiting), func(w Waiter) bool { return w.silent(now) })
	held, served = maps.Clone(held), maps.Clone(served)
	if held == nil {
		held = map[string]int{}
	}
	if served == nil {
		served = map[string]time.Time{}
	}
	var out []string
	for len(left) > 0 {
		slices.SortFunc(left, turn(held, served))
		// Nobody passes a closed one, so the first of them that could ever
		// start is next, or nobody is.
		at := -1
		for i, w := range left {
			if w.closed(now) && r.possible(w) && (at < 0 || w.At.Before(left[at].At)) {
				at = i
			}
		}
		if at < 0 {
			at = slices.IndexFunc(left, r.fits)
		}
		if at < 0 || !r.fits(left[at]) {
			break
		}
		w := left[at]
		out = append(out, w.ID)
		r.Memory -= w.Memory
		r.CPUs -= w.CPUs
		held[w.Session]++
		served[w.Session] = now
		left = slices.Delete(left, at, at+1)
	}
	return out
}

// Request is what a job asks for.
type Request struct {
	Session, Agent, Label string
	// Memory is 0 when the size is not known.
	Memory uint64
	// Max is what the job may grow to, 0 for no more than Memory.
	Max       uint64
	CPUs      int
	For, Wait time.Duration
	// Strict requires a nested job's limits to match the scope it already holds.
	Strict bool
}

// Job is a granted request. Its scope holds the process that asked.
type Job struct {
	Grant
	// Nested says the grant is one that was held already.
	Nested bool
	dir    string
}

// Use is one line of the budget: a job that holds something, or waits for it.
type Use struct {
	Session string        `json:"session,omitempty"`
	Agent   string        `json:"agent,omitempty"`
	Label   string        `json:"label,omitempty"`
	Memory  uint64        `json:"memory_bytes"`
	Used    uint64        `json:"used_bytes"`
	CPUs    int           `json:"cpus,omitempty"`
	Since   time.Time     `json:"since"`
	For     time.Duration `json:"expected_ns,omitempty"`
}

// Budget is what may be used now. It reserves nothing.
type Budget struct {
	Memory uint64 `json:"memory_free_bytes"`
	Total  uint64 `json:"memory_total_bytes"`
	Cores  int    `json:"cpus_free"`
	CPUs   int    `json:"cpus"`
	// Unreserved is used by heavy jobs that asked for nothing.
	Unreserved uint64 `json:"unreserved_bytes"`
	Holding    []Use  `json:"holding"`
	Waiting    []Use  `json:"waiting"`
}

func use(g Grant, used uint64) Use {
	return Use{g.Session, g.Agent, g.Label, g.Memory, used, g.CPUs, g.At, g.For}
}

// Size writes memory the way hobb run reads it.
func Size(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}

// Line says who u is and what it has, as of now.
func (u Use) Line(now time.Time) string {
	who := cmp.Or(u.Agent, "session")
	if u.Session != "" {
		who += " " + u.Session
	}
	s := fmt.Sprintf("%s, %s, %s", who, cmp.Or(u.Label, "a heavy command"), Size(u.Memory))
	if u.CPUs > 0 {
		s += fmt.Sprintf(", %d cpus", u.CPUs)
	}
	s += fmt.Sprintf(", since %s", max(0, now.Sub(u.Since)).Round(time.Second))
	if u.For > 0 {
		s += fmt.Sprintf(" of about %s", u.For)
	}
	return s
}
