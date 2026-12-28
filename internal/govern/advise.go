// Package govern says which agent's job is behind a shortage and can make that
// job yield. It never stops anything, and everything it does can be undone.
package govern

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/label"
)

// Machine is the state advice is based on. Pressures are percent of time.
type Machine struct {
	CPUs        int     `json:"cpus"`
	CPUNow      float64 `json:"cpu_pressure_10s"`
	CPUMinute   float64 `json:"cpu_pressure_60s"`
	MemoryStall float64 `json:"memory_stall_60s"`
	MemoryTotal uint64  `json:"memory_total_bytes"`
	MemoryFree  uint64  `json:"memory_available_bytes"`
	// Promised is what hobb run keeps for jobs that have not taken it yet.
	Promised uint64 `json:"memory_promised_bytes,omitempty"`
	// Degraded says why the pressures are missing (WSL2, some containers); Load,
	// the one-minute load per CPU, then stands in for them.
	Degraded string  `json:"degraded,omitempty"`
	Load     float64 `json:"load_per_cpu,omitempty"`
}

type Advice struct {
	Machine Machine `json:"machine"`
	// Short names what the machine is short of: cpu, memory.
	Short []string `json:"short_of"`
	Items []Item   `json:"advice"`
	// Room answers an agent about to start heavy work.
	Room RoomDecision `json:"room"`
}

type Item struct {
	Resource string `json:"resource"`
	Text     string `json:"text"`
	// Command does it; empty when only the owner can decide what to do.
	Command string     `json:"command,omitempty"`
	Pid     int32      `json:"pid,omitempty"`
	Session string     `json:"session,omitempty"`
	Started *time.Time `json:"started,omitempty"`
}

type RoomDecision struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
	// Short is what there is too little of: cpu or memory.
	Short string `json:"short_of,omitempty"`
}

const (
	// Both windows must agree, so neither a blip nor an old spike counts.
	cpuShort = 40
	// A job is the culprit only when it alone uses a core and this share of
	// all the CPU agents' jobs use.
	culpritShare = 0.25
	memShort     = 0.12 // available share of memory
	memStall     = 5
	loadShort    = 1.5 // per CPU, only without pressure readings
	roomMemory   = 1536 << 20
	Weight       = 20
)

type owned struct {
	s activity.Session
	j activity.Job
}

// Advise is pure: it looks only at what it is given. limited holds the root
// pids of jobs that already yield.
func Advise(m Machine, r activity.Report, limited map[int32]bool) Advice {
	a := Advice{Machine: m, Short: []string{}, Items: []Item{}}
	var jobs []owned
	var used float64
	for _, s := range r.Sessions {
		for _, j := range s.Jobs {
			jobs = append(jobs, owned{s, j})
			used += j.CPU
		}
	}
	cpu, mem := m.short()
	if cpu {
		a.Short = append(a.Short, "cpu")
		slices.SortFunc(jobs, func(x, y owned) int { return cmp.Compare(y.j.CPU, x.j.CPU) })
		found, suspects := false, jobs
		if o := r.Other; o != nil && o.CPU >= 100 && (len(jobs) == 0 || o.CPU > jobs[0].j.CPU) {
			// Slowing an agent down would not help much, and is not fair.
			found, suspects = true, nil
			a.Items = append(a.Items, Item{Resource: "cpu", Pid: o.Pid,
				Text: fmt.Sprintf("process %d (%s) uses the most, %.1f of %d cores, and is not an agent's", o.Pid, o.Program, o.CPU/100, m.CPUs)})
		}
		culprit := func(o owned) bool { return o.j.CPU >= 100 && o.j.CPU >= culpritShare*used }
		if !slices.ContainsFunc(jobs, culprit) {
			// Several jobs of one session, most of a core each, weigh as much as a large one.
			bySession := map[string]float64{}
			for _, o := range jobs {
				bySession[o.s.ID] += o.j.CPU
			}
			culprit = func(o owned) bool { return o.j.CPU >= 75 && bySession[o.s.ID] >= 100 && bySession[o.s.ID] > used/2 }
		}
		for _, o := range suspects {
			if !culprit(o) {
				continue
			}
			found = true
			if limited[o.j.Pid] {
				a.Items = append(a.Items, Item{Resource: "cpu", Pid: o.j.Pid, Session: o.s.ID, Started: jobStart(o.j),
					Text: fmt.Sprintf("%s uses %.1f cores but already yields to other work", name(o), o.j.CPU/100)})
				continue
			}
			a.Items = append(a.Items, Item{Resource: "cpu", Pid: o.j.Pid, Session: o.s.ID, Started: jobStart(o.j),
				Text:    fmt.Sprintf("%s uses %.1f of %d cores while other work waits; let it yield: full speed when the machine is free, a small share when it is not", name(o), o.j.CPU/100, m.CPUs),
				Command: fmt.Sprintf("hobb limit %d --weight %d", o.j.Pid, Weight)})
		}
		if !found {
			a.Items = append(a.Items, Item{Resource: "cpu", Text: "no single agent job is behind it; start fewer things at once"})
		}
	}
	if mem {
		a.Short = append(a.Short, "memory")
		for _, s := range r.Sessions {
			if s.Unused {
				a.Items = append(a.Items, Item{Resource: "memory", Session: s.ID,
					Text:    fmt.Sprintf("session %q is unused and holds %d MB; it can be resumed later", cmp.Or(s.Name, s.Cwd), s.Private>>20),
					Command: "hobb archive session " + s.ID})
			}
		}
		slices.SortFunc(jobs, func(x, y owned) int { return cmp.Compare(y.j.Private, x.j.Private) })
		// Capping memory is not offered: without swap a capped job does not
		// slow down, it hangs or dies.
		if len(jobs) > 0 && jobs[0].j.Private > m.MemoryTotal/8 {
			o := jobs[0]
			a.Items = append(a.Items, Item{Resource: "memory", Pid: o.j.Pid, Session: o.s.ID, Started: jobStart(o.j),
				Text: fmt.Sprintf("%s holds the most, %d MB; ask its session to use less or finish first", name(o), o.j.Private>>20)})
		}
	}
	a.Room = Room(m)
	return a
}

// Room answers whether there is room to start more heavy work.
func Room(m Machine) RoomDecision {
	cpu, mem := m.short()
	switch {
	case mem:
		return RoomDecision{Reason: "memory is short", Short: "memory"}
	case m.MemoryFree < roomMemory:
		return RoomDecision{Reason: fmt.Sprintf("only %d MB of memory is free", m.MemoryFree>>20), Short: "memory"}
	case m.unpromised() < roomMemory:
		return RoomDecision{Reason: fmt.Sprintf("only %d MB of memory is free and not kept for a job", m.unpromised()>>20), Short: "memory"}
	case cpu:
		return RoomDecision{Reason: "work is already waiting for CPU", Short: "cpu"}
	default:
		return RoomDecision{OK: true, Reason: "nothing is short"}
	}
}

// unpromised is the free memory nobody has been given.
func (m Machine) unpromised() uint64 { return m.MemoryFree - min(m.Promised, m.MemoryFree) }

func (m Machine) short() (cpu, mem bool) {
	return m.CPUNow >= cpuShort && m.CPUMinute >= cpuShort || m.Degraded != "" && m.Load > loadShort,
		m.MemoryTotal > 0 && float64(m.MemoryFree) < memShort*float64(m.MemoryTotal) || m.MemoryStall >= memStall
}

// name holds no arguments: a command line can carry a secret, and advice is
// logged and mailed.
func name(o owned) string {
	return fmt.Sprintf("job %d (%s) of %s session %q", o.j.Pid, label.From(o.j.Command), o.s.Agent, cmp.Or(o.s.Name, o.s.Cwd))
}

func jobStart(j activity.Job) *time.Time {
	if j.Started.IsZero() {
		return nil
	}
	started := j.Started
	return &started
}
