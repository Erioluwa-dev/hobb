// Package top draws hobb top, the live view of the machine and its agents.
package top

import "time"

// Look is one moment of the machine, ready to draw. The drawing side reads
// nothing else, so it can be tested without a machine.
type Look struct {
	Time     time.Time
	Watcher  Watcher
	CPUs     int
	CPUBusy  float64 // cores in use, 0 to CPUs
	MemUsed  uint64
	MemTotal uint64
	Disk     int // percent used of the fullest disk
	Agents   []Agent
	Holding  []Hold
	Waiting  []Hold
	// Free is what a new job could be given now.
	FreeMemory uint64
	FreeCPUs   int
	Events     []Event // newest first
	Alerts     []Alert
	// Problems are parts that could not be read, said on screen in place of
	// showing a zero.
	Problems []string
}

type Watcher struct {
	On   bool
	Seen time.Time // when it last looked; zero when unknown
}

type State string

const (
	Busy    State = "busy"
	Waiting State = "waiting" // its job waits in the queue
	Shell   State = "shell"
	Idle    State = "idle"
	Unknown State = "unknown"
	Ended   State = "ended" // the agent is gone but its jobs still run
)

type Agent struct {
	Key    string // names the row: the session id, else "pid:<n>"
	ID     string // full session id
	Tool   string // claude, codex, ...
	Name   string
	Folder string
	State  State
	Quiet  time.Duration // since it last did something; negative when unknown
	CPU    float64       // percent of one core, jobs included
	Memory uint64
	Ports  []uint32
	Jobs   []Job
	Unused bool
	Why    string
}

type Job struct {
	Pid    int32
	Name   string // short: "next build", never a whole shell line
	CPU    float64
	Memory uint64
	Ports  []uint32
	Age    time.Duration
}

type Hold struct {
	Agent  string // the agent's name when known, else its tool
	Job    string
	Memory uint64
	CPUs   int
	Since  time.Time
}

type Event struct {
	Time time.Time
	Kind string // archive, limit, undo, told
	Text string // one short line without session ids
}

type Alert struct {
	Critical bool
	Short    string // for a narrow pane: "3 services failed"
	Text     string
}
