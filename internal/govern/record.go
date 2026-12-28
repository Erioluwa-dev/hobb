package govern

import (
	"errors"
	"fmt"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

// RecordState tells a planned change written before touching the system from
// one verified after applying it.
type RecordState string

const (
	RecordPending RecordState = "pending"
	RecordApplied RecordState = "applied"
	// RecordLeftover: undone, except for what someone else changed since.
	RecordLeftover RecordState = "leftover"
)

var (
	// ErrUnproven: the job only names its session on a command line, which is
	// too little to limit it unasked.
	ErrUnproven = errors.New("only a command line ties this job to its session, so it is not limited unasked")
	// ErrNotAutomatic: a person set this limit, or has taken it over.
	ErrNotAutomatic = errors.New("a person set this limit; only hobb limit --undo takes it off")
	// ErrLeftover: an automatic limit is undone as far as it can be. The rest
	// was changed by someone else, so it is not to be tried again.
	ErrLeftover = errors.New("part of this limit was changed since and is left alone; hobb limit --undo forgets it")
)

// Target holds the before and set values for one systemd unit or one process
// thread so undo restores only what still holds hobb's value.
type Target struct {
	Unit         string `json:"unit,omitempty"`
	InvocationID string `json:"invocation_id,omitempty"`
	Pid          int32  `json:"pid,omitempty"`
	Tid          int32  `json:"tid,omitempty"`
	Start        uint64 `json:"start_ticks,omitempty"`
	Before       string `json:"before"`
	Set          string `json:"set"`
}

// changed says that the value set differs from the one before.
func (t Target) changed() bool { return t.Before != t.Set }

// Record is one entry in limits.json. It keeps a short label rather than raw
// command arguments so secrets never land on disk.
type Record struct {
	ID           string      `json:"id"`
	State        RecordState `json:"state"`
	BootID       string      `json:"boot_id"`
	Unit         string      `json:"unit,omitempty"`
	InvocationID string      `json:"invocation_id,omitempty"`
	Pid          int32       `json:"pid"`
	Start        uint64      `json:"start_ticks"`
	Label        string      `json:"label"`
	Session      string      `json:"session,omitempty"`
	Weight       int         `json:"cpu_weight,omitempty"`
	Quota        int         `json:"cpu_quota_percent,omitempty"`
	At           time.Time   `json:"at"`
	Targets      []Target    `json:"targets"`
	// Auto: hobb set it without being asked, and may take it off again.
	Auto bool `json:"auto,omitempty"`
	// Ticks is when it was planned, in the kernel's start time units, and Leaders
	// are the members that lead a process group or session. Together they find
	// children that inherited the nice value and outlived their parents.
	Ticks   uint64            `json:"ticks,omitempty"`
	Leaders []activity.Member `json:"leaders,omitempty"`
}

// Way says what the limit changes and what that helps against.
func (r Record) Way() string {
	if r.Unit == "" {
		return fmt.Sprintf("raises %d threads to nice 15; it yields to work in the same service or login only", r.raised())
	}
	t := r.Targets[0]
	return fmt.Sprintf("%s from %q to %q; it yields to other services, not to work in login sessions", r.Unit, t.Before, t.Set)
}

// raised counts the threads that change; the others are recorded because they
// had the value before, so that undo leaves it to them.
func (r Record) raised() int {
	n := 0
	for _, t := range r.Targets {
		if t.changed() {
			n++
		}
	}
	return n
}
