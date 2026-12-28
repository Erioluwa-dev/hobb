package activity

import (
	"cmp"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/label"
)

// Event is one change between two looks at the machine. Events are logged, so
// Command is a label without arguments.
type Event struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"` // session or job
	Change  string    `json:"change"`
	Session string    `json:"session"`
	Agent   string    `json:"agent"`
	Name    string    `json:"name,omitempty"`
	Pid     int32     `json:"pid"`
	Command string    `json:"command,omitempty"`
}

type jobKey struct {
	pid     int32
	started int64
}

func key(s Session) string { return cmp.Or(s.ID, "pid "+utoa(uint64(s.Pid))) }

// Changes lists what started, ended, changed status or became unused. Jobs
// shorter than the watch interval pass unseen.
func Changes(old, now Report) []Event {
	out := []Event{}
	was := map[string]Session{}
	for _, s := range old.Sessions {
		was[key(s)] = s
	}
	event := func(kind, change string, s Session, pid int32, command string) {
		out = append(out, Event{Time: now.Time, Type: kind, Change: change, Session: key(s), Agent: s.Agent, Name: cmp.Or(s.Name, s.Cwd), Pid: pid, Command: command})
	}
	for _, s := range now.Sessions {
		o, known := was[key(s)]
		delete(was, key(s))
		switch {
		case !known:
			event("session", "started", s, s.Pid, "")
		case o.Status != s.Status:
			event("session", string(s.Status), s, s.Pid, "")
		}
		if known && s.Unused && !o.Unused {
			event("session", "unused", s, s.Pid, "")
		}
		jobs := map[jobKey]Job{}
		for _, j := range o.Jobs {
			jobs[jobKey{j.Pid, j.Started.UnixMilli()}] = j
		}
		for _, j := range s.Jobs {
			k := jobKey{j.Pid, j.Started.UnixMilli()}
			if _, ok := jobs[k]; !ok && known {
				event("job", "started", s, j.Pid, label.From(j.Command))
			}
			delete(jobs, k)
		}
		for _, j := range o.Jobs {
			if _, ok := jobs[jobKey{j.Pid, j.Started.UnixMilli()}]; ok {
				event("job", "ended", s, j.Pid, label.From(j.Command))
			}
		}
	}
	for _, s := range old.Sessions {
		if _, gone := was[key(s)]; gone {
			event("session", "ended", s, s.Pid, "")
		}
	}
	return out
}
