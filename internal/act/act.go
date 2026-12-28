// Package act decides when hobb limits a job nobody asked it to, and when
// it takes that limit off again. It only decides: the caller reads the machine
// and does it.
package act

import (
	"fmt"
	"time"
)

const (
	// hold is how long a job must keep the CPU short before it is limited, and
	// how long the CPU must be free before that limit comes off.
	hold = 5 * time.Minute
	// again is the least time between taking a job's limit off and the next one.
	again = 15 * time.Minute
	// last is the limit of a job that then stays until the job ends.
	last = 3
	gap  = 2 * time.Minute // the least Gap
	// forget drops the history of a job not heard of for this long.
	forget = 7 * 24 * time.Hour
)

// Job names one agent's job exactly: a recycled pid has another start.
type Job struct {
	Session string `json:"session"`
	Pid     int32  `json:"pid"`
	Start   uint64 `json:"start_ticks"`
}

func (j Job) key() string { return fmt.Sprintf("%s:%d:%d", j.Session, j.Pid, j.Start) }

// Limit is an automatic limit in force.
type Limit struct {
	ID  string
	Job Job
	// Pending: setting it was interrupted. Ended: the job is no more.
	Pending, Ended bool
}

// Look is what one round saw.
type Look struct {
	Now time.Time
	// OK: the machine was read. Without that nothing is decided.
	OK       bool
	Short    bool // of CPU
	Culprits []Job
	Limits   []Limit
}

type Undo struct {
	ID  string
	Job Job
	Why string
}

// Decision is what to do now; mostly nothing. Limit holds one job at most.
type Decision struct {
	Limit []Job
	Undo  []Undo
}

// History is what must outlive a restart about one job.
type History struct {
	Limits int       `json:"limits,omitempty"`
	Undone time.Time `json:"undone,omitzero"`
	Held   bool      `json:"held,omitempty"` // a limit of ours was on it
	// Leave: a person took our limit off or over, so it is theirs to decide.
	Leave bool      `json:"leave,omitempty"`
	Seen  time.Time `json:"seen"`
}

type State struct {
	Jobs map[string]*History `json:"jobs,omitempty"`
}

// Machine holds the timers, which a restart starts over, and the history,
// which State carries across.
type Machine struct {
	// Gap is the longest silence between two looks that still counts as
	// watching without a break; set it when looks are far apart.
	Gap time.Duration

	jobs  map[string]*History
	since map[string]time.Time // culprit without a break
	calm  time.Time            // CPU free without a break
	seen  time.Time
}

func New(s State) *Machine {
	if s.Jobs == nil {
		s.Jobs = map[string]*History{}
	}
	return &Machine{jobs: s.Jobs, since: map[string]time.Time{}}
}

func (m *Machine) State() State { return State{Jobs: m.jobs} }

func (m *Machine) job(j Job) *History {
	h := m.jobs[j.key()]
	if h == nil {
		h = &History{}
		m.jobs[j.key()] = h
	}
	return h
}

// Next takes one look and says what to do. The caller reports back with
// Limited, Undone, Refused or Leave.
func (m *Machine) Next(l Look) Decision {
	var d Decision
	broken := !l.OK || !m.seen.IsZero() && l.Now.Sub(m.seen) > max(m.Gap, gap)
	m.seen = l.Now
	if broken {
		clear(m.since)
		m.calm = time.Time{}
	}
	if !l.OK {
		return d
	}
	switch {
	case l.Short:
		m.calm = time.Time{}
	case m.calm.IsZero():
		m.calm = l.Now
	}
	held := map[string]bool{}
	for _, lim := range l.Limits {
		held[lim.Job.key()] = true
		h := m.job(lim.Job)
		h.Held, h.Seen, h.Limits = true, l.Now, max(h.Limits, 1)
		var why string
		switch {
		case lim.Pending:
			why = "setting it was interrupted"
		case lim.Ended:
			why = "the job ended"
		case !m.calm.IsZero() && l.Now.Sub(m.calm) >= hold && h.Limits < last:
			why = "the CPU has been free for 5 minutes"
		default:
			continue
		}
		d.Undo = append(d.Undo, Undo{ID: lim.ID, Job: lim.Job, Why: why})
	}
	// A limit of ours that is gone without us was a person's doing. One whose
	// job ended is gone too, and it does no harm to leave that one alone.
	for key, h := range m.jobs {
		if h.Held && !held[key] {
			h.Held, h.Leave = false, true
		}
	}
	current := map[string]bool{}
	for _, j := range l.Culprits {
		if !l.Short || held[j.key()] {
			continue
		}
		key := j.key()
		current[key] = true
		if m.since[key].IsZero() {
			m.since[key] = l.Now
		}
		h := m.jobs[key]
		if h != nil {
			h.Seen = l.Now
		}
		if len(d.Limit) > 0 || l.Now.Sub(m.since[key]) < hold ||
			h != nil && (h.Leave || !h.Undone.IsZero() && l.Now.Sub(h.Undone) < again) {
			continue
		}
		d.Limit = []Job{j}
	}
	for key := range m.since {
		if !current[key] {
			delete(m.since, key)
		}
	}
	for key, h := range m.jobs {
		if l.Now.Sub(h.Seen) > forget {
			delete(m.jobs, key)
		}
	}
	return d
}

// Limited records that j was limited.
func (m *Machine) Limited(j Job, now time.Time) {
	h := m.job(j)
	h.Limits++
	h.Held, h.Seen = true, now
	delete(m.since, j.key())
}

// Undone records that our limit on j was taken off.
func (m *Machine) Undone(j Job, now time.Time) {
	h := m.job(j)
	h.Held, h.Undone, h.Seen = false, now, now
}

// Refused starts j's five minutes over, so a limit that cannot be set is not
// tried every round.
func (m *Machine) Refused(j Job) { delete(m.since, j.key()) }

// Leave records that the limit on j is a person's now.
func (m *Machine) Leave(j Job, now time.Time) {
	h := m.job(j)
	h.Held, h.Leave, h.Seen = false, true, now
}
