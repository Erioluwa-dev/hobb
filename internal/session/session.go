// Package session records agent sessions and the process groups they launch
// as append-only events in sessions.jsonl, and folds them back into sessions
// on read.
package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

const appendPatience = 3 * time.Second

type Kind string

const (
	Start  Kind = "start"
	Mark   Kind = "mark"
	Done   Kind = "done"
	Launch Kind = "launch"
	End    Kind = "end"
	// Adopt moves the recorded launches of an earlier session to this one
	// when both ran in the same agent process (/clear, /resume), and ends
	// the earlier one without a kill.
	Adopt Kind = "adopt"
)

// Event is one line of sessions.jsonl. Only the fields of its kind are set.
type Event struct {
	Kind    Kind      `json:"kind"`
	Time    time.Time `json:"time"`
	Session string    `json:"session"`

	// start
	Cwd          string `json:"cwd,omitempty"`
	Worktree     string `json:"worktree,omitempty"`
	Agent        string `json:"agent,omitempty"`
	AgentPid     int32  `json:"agentPid,omitempty"`
	AgentCreated int64  `json:"agentCreated,omitempty"`

	// mark, done: pairs a PreToolUse with its PostToolUse when the agent
	// supplies a tool use id.
	ToolUse string `json:"toolUse,omitempty"`

	// end: the agent process carries on under a new session id, so the
	// session's launches are handed over rather than killed.
	Handover bool `json:"handover,omitempty"`

	// adopt
	From string `json:"from,omitempty"`

	// launch
	Root        int32 `json:"root,omitempty"`
	RootCreated int64 `json:"rootCreated,omitempty"`
	Proven      bool  `json:"proven,omitempty"`
}

type Group struct {
	Root    int32     `json:"root"`
	Created int64     `json:"created"`
	At      time.Time `json:"at"`
	Proven  bool      `json:"proven,omitempty"`
}

type MarkAt struct {
	ToolUse string
	At      time.Time
	Done    time.Time
}

type Session struct {
	ID           string    `json:"id"`
	Agent        string    `json:"agent"`
	AgentPid     int32     `json:"agentPid"`
	AgentCreated int64     `json:"agentCreated"`
	Cwd          string    `json:"cwd"`
	Worktree     string    `json:"worktree"`
	Started      time.Time `json:"started,omitzero"`
	Ended        time.Time `json:"ended,omitzero"`
	Handover     bool      `json:"handover,omitempty"`
	Groups       []Group   `json:"groups"`
	Marks        []MarkAt  `json:"-"`
}

// Path is sessions.jsonl in the state home.
func Path() (string, error) {
	return home.File("sessions.jsonl")
}

// Append writes e as one line in one O_APPEND write, so hooks of concurrent
// sessions appending at once never interleave inside a line. It holds the
// sidecar lock while opening the file, so a compaction rename cannot strand the
// line in an old inode.
func Append(path string, e Event) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	lock, err := home.TryLock(path, appendPatience)
	if err != nil {
		return err
	}
	defer lock.Close()
	return home.Append(path, line)
}

// Read returns the events in file order. A missing file is no events. A line
// that does not parse (a torn write, a hand edit) is reported in bad and
// skipped, so one broken line never hides the rest.
func Read(path string) (events []Event, bad []string, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// Read-only: a close error cannot lose data.
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	n := 0
	for sc.Scan() {
		n++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			bad = append(bad, fmt.Sprintf("%s line %d: %v", path, n, err))
			continue
		}
		if e.Session == "" || e.Kind == "" {
			bad = append(bad, fmt.Sprintf("%s line %d: no session id or kind", path, n))
			continue
		}
		events = append(events, e)
	}
	return events, bad, sc.Err()
}

// Fold turns events into sessions, oldest start first. A session whose start
// was never recorded (its hook failed) still collects its other events.
func Fold(events []Event) []Session {
	byID := map[string]*Session{}
	var order []string
	get := func(id string) *Session {
		if s, ok := byID[id]; ok {
			return s
		}
		s := &Session{ID: id, Groups: []Group{}}
		byID[id] = s
		order = append(order, id)
		return s
	}
	for _, e := range events {
		s := get(e.Session)
		switch e.Kind {
		case Start:
			// A resumed session starts again with the same id, possibly in a
			// new agent process; the newest start describes it.
			if (s.AgentPid != 0 || s.AgentCreated != 0) && (s.AgentPid != e.AgentPid || s.AgentCreated != e.AgentCreated) {
				for i := range s.Marks {
					if s.Marks[i].Done.IsZero() {
						s.Marks[i].Done = e.Time
					}
				}
			}
			s.Cwd, s.Worktree, s.Agent = e.Cwd, e.Worktree, e.Agent
			s.AgentPid, s.AgentCreated = e.AgentPid, e.AgentCreated
			if s.Started.IsZero() {
				s.Started = e.Time
			}
			s.Ended, s.Handover = time.Time{}, false
		case Mark:
			s.Marks = append(s.Marks, MarkAt{ToolUse: e.ToolUse, At: e.Time})
		case Done:
			closeMark(s, e.ToolUse, e.Time)
		case Launch:
			if !slices.ContainsFunc(s.Groups, func(g Group) bool { return g.Root == e.Root && g.Created == e.RootCreated }) {
				s.Groups = append(s.Groups, Group{Root: e.Root, Created: e.RootCreated, At: e.Time, Proven: e.Proven})
			}
		case End:
			s.Ended, s.Handover = e.Time, e.Handover
			for i := range s.Marks {
				if s.Marks[i].Done.IsZero() {
					s.Marks[i].Done = e.Time
				}
			}
		case Adopt:
			from := get(e.From)
			if from == s {
				continue
			}
			for _, g := range from.Groups {
				if !slices.ContainsFunc(s.Groups, func(x Group) bool { return x.Root == g.Root && x.Created == g.Created }) {
					s.Groups = append(s.Groups, g)
				}
			}
			from.Groups = []Group{}
			if from.Ended.IsZero() {
				from.Ended, from.Handover = e.Time, true
				for i := range from.Marks {
					if from.Marks[i].Done.IsZero() {
						from.Marks[i].Done = e.Time
					}
				}
			}
		}
	}
	out := make([]Session, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	slices.SortStableFunc(out, func(a, b Session) int { return a.Started.Compare(b.Started) })
	return out
}

// Load reads and folds path.
func Load(path string) ([]Session, []string, error) {
	events, bad, err := Read(path)
	if err != nil {
		return nil, bad, err
	}
	return Fold(events), bad, nil
}

// Find resolves a unique id prefix.
func Find(sessions []Session, prefix string) (Session, error) {
	if prefix == "" {
		return Session{}, errors.New("empty session id")
	}
	var hits []Session
	for _, s := range sessions {
		if s.ID == prefix {
			return s, nil
		}
		if strings.HasPrefix(s.ID, prefix) {
			hits = append(hits, s)
		}
	}
	switch len(hits) {
	case 0:
		return Session{}, fmt.Errorf("no session matches %q", prefix)
	case 1:
		return hits[0], nil
	}
	ids := make([]string, len(hits))
	for i, s := range hits {
		ids[i] = s.ID
	}
	return Session{}, fmt.Errorf("session id %q is ambiguous: %s", prefix, strings.Join(ids, ", "))
}

// Handoffs returns the sessions whose launches a new session id in the
// agent process (pid, created) should adopt: same process, launches still
// recorded, and not really ended (a real end already had its kill).
func Handoffs(sessions []Session, id string, pid int32, created int64) []Session {
	var out []Session
	for _, s := range sessions {
		if s.ID == id || pid == 0 || s.AgentPid != pid || s.AgentCreated != created || len(s.Groups) == 0 {
			continue
		}
		if !s.Ended.IsZero() && !s.Handover {
			continue
		}
		out = append(out, s)
	}
	return out
}

func closeMark(s *Session, toolUse string, at time.Time) {
	if toolUse != "" {
		for i := len(s.Marks) - 1; i >= 0; i-- {
			if s.Marks[i].ToolUse == toolUse {
				if s.Marks[i].Done.IsZero() {
					s.Marks[i].Done = at
				}
				return
			}
		}
		return
	}
	for i := len(s.Marks) - 1; i >= 0; i-- {
		if s.Marks[i].ToolUse == "" && s.Marks[i].Done.IsZero() {
			s.Marks[i].Done = at
			return
		}
	}
}

// MarkIndex returns the index of the PreToolUse mark a PostToolUse measures
// from: the mark with the same tool use id, else the latest mark.
func (s Session) MarkIndex(toolUse string) (int, bool) {
	if toolUse != "" {
		for i := len(s.Marks) - 1; i >= 0; i-- {
			if s.Marks[i].ToolUse == toolUse {
				return i, true
			}
		}
	}
	if len(s.Marks) == 0 {
		return -1, false
	}
	return len(s.Marks) - 1, true
}

// MarkFor is the PreToolUse time a PostToolUse measures from: the mark with
// the same tool use id, else the latest mark.
func (s Session) MarkFor(toolUse string) (time.Time, bool) {
	i, ok := s.MarkIndex(toolUse)
	if !ok {
		return time.Time{}, false
	}
	return s.Marks[i].At, true
}

// SoleCall reports whether the marked call (sessionID, markIdx, ending at end)
// is the only marked call across sessions whose window contains created (ms).
// Overlapping calls make attribution ambiguous even within one agent tree.
// A liveCheck reports whether an agent process (pid, created) is still live; a
// mark left unclosed by a crashed agent no longer overlaps once that agent is gone.
func SoleCall(sessions []Session, sessionID string, markIdx int, end time.Time, created int64, liveCheck func(pid int32, created int64) bool) bool {
	if created <= 0 || markIdx < 0 {
		return false
	}
	endMs := end.UnixMilli()
	hits := 0
	targetFound := false
	for _, s := range sessions {
		for i, m := range s.Marks {
			if created < m.At.UnixMilli() {
				continue
			}
			if s.ID == sessionID && i == markIdx {
				if m.ToolUse == "" || !m.Done.IsZero() || created > endMs {
					return false
				}
				targetFound = true
				hits++
				continue
			}
			if m.Done.IsZero() {
				if s.ID != sessionID && s.AgentPid != 0 && liveCheck != nil && !liveCheck(s.AgentPid, s.AgentCreated) {
					continue
				}
				hits++
			} else if created <= m.Done.UnixMilli() {
				hits++
			}
		}
	}
	return targetFound && hits == 1
}

// Fact treats a handed-over session as still running while its agent
// lives: the launches stay in use until the next session adopts them.
func (s Session) Fact() model.SessionFact {
	return model.SessionFact{ID: s.ID, Agent: s.Agent, AgentPid: s.AgentPid, AgentCreated: s.AgentCreated, Ended: !s.Ended.IsZero() && !s.Handover}
}

type key struct {
	root    int32
	created int64
}

// Index answers engine.Sessions from folded sessions.
type Index map[key]model.SessionFact

func NewIndex(sessions []Session) Index {
	idx := Index{}
	for _, s := range sessions {
		for _, g := range s.Groups {
			f := s.Fact()
			f.Proven = g.Proven
			idx[key{g.Root, g.Created}] = f
		}
	}
	return idx
}

func (idx Index) LaunchedBy(root int32, created int64) (model.SessionFact, bool) {
	f, ok := idx[key{root, created}]
	return f, ok
}

// ByAgent returns the newest session not really ended in the agent process
// (pid, created), so a command run from an agent's shell can tell which
// session it speaks for.
func ByAgent(sessions []Session, pid int32, created int64) (Session, bool) {
	for _, s := range slices.Backward(sessions) {
		if pid != 0 && s.AgentPid == pid && s.AgentCreated == created && (s.Ended.IsZero() || s.Handover) {
			return s, true
		}
	}
	return Session{}, false
}
