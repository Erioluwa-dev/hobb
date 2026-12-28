package kill

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/label"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/render"
)

// LogEnv overrides the log location so tests and trial runs never touch the
// real log.
const LogEnv = "HOBB_LOG"

// Entry is one line of kills.jsonl: one killed group.
type Entry struct {
	Time     time.Time   `json:"time"`
	Root     int32       `json:"root"`
	Killed   []int32     `json:"killed"`
	Skipped  []Skip      `json:"skipped"`
	Worktree string      `json:"worktree"`
	Branch   string      `json:"branch"`
	Command  string      `json:"command"`
	State    model.State `json:"state"`
	Reasons  []string    `json:"reasons"`
	// PrivateBytes counts only the processes actually killed.
	PrivateBytes uint64 `json:"privateBytes"`
	// ReleasedBy is the agent that said the group could go, if any.
	ReleasedBy string `json:"releasedBy,omitempty"`
}

func NewEntry(r Result, at time.Time) Entry {
	g := r.Item.Group
	e := Entry{
		Time:    at,
		Root:    g.Root,
		Killed:  []int32{},
		Skipped: r.Skipped,
		Command: label.From(g.Command), // a command line can hold a password
		State:   g.State,
		Reasons: g.Reasons,

		ReleasedBy: ReleasedBy(g),
	}
	if e.Skipped == nil {
		e.Skipped = []Skip{}
	}
	if e.Reasons == nil {
		e.Reasons = []string{}
	}
	if g.Owner != nil {
		e.Worktree, e.Branch = g.Owner.Worktree, g.Owner.Branch
	}
	for _, p := range r.Killed {
		e.Killed = append(e.Killed, p.Pid)
		e.PrivateBytes += p.PrivateBytes
	}
	return e
}

// LogPath is $HOBB_LOG, else kills.jsonl in the state home.
func LogPath() (string, error) {
	if p := os.Getenv(LogEnv); p != "" {
		return p, nil
	}
	p, err := home.File("kills.jsonl")
	if err != nil {
		return "", fmt.Errorf("%w, and %s is empty; cannot place the kill log", err, LogEnv)
	}
	return p, nil
}

func AppendLog(path string, e Entry) error {
	if path == "" {
		return errors.New("no log path")
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return home.Append(path, line)
}

// ReadLog returns the entries in file order (oldest first). A line that does
// not parse is reported in bad with its line number rather than aborting, so
// one corrupt line does not hide the rest of the history.
func ReadLog(path string) (entries []Entry, bad []string, err error) {
	f, err := os.Open(path)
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
		var e Entry
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			bad = append(bad, fmt.Sprintf("line %d: %v", n, err))
			continue
		}
		entries = append(entries, e)
	}
	return entries, bad, sc.Err()
}

func WriteLog(w io.Writer, entries []Entry) error {
	for _, e := range entries {
		owner := "unattributed"
		if e.Worktree != "" {
			owner = e.Worktree + " @ " + e.Branch
		}
		killed := make([]string, len(e.Killed))
		for i, p := range e.Killed {
			killed[i] = fmt.Sprint(p)
		}
		if _, err := fmt.Fprintf(w, "%s  %s  root %d  killed [%s]  %d MB  %s\n    %s\n",
			e.Time.Local().Format("2006-01-02 15:04:05"), e.State, e.Root, strings.Join(killed, " "),
			render.MB(e.PrivateBytes), owner, strings.Join(strings.Fields(e.Command), " ")); err != nil {
			return err
		}
		for _, r := range e.Reasons {
			fmt.Fprintf(w, "    reason: %s\n", r)
		}
		if e.ReleasedBy != "" {
			fmt.Fprintf(w, "    released by: %s\n", e.ReleasedBy)
		}
		for _, s := range e.Skipped {
			fmt.Fprintf(w, "    skipped %d: %s\n", s.Pid, s.Reason)
		}
	}
	return nil
}
