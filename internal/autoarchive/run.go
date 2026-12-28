package autoarchive

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

// MaxPerCall bounds what one mistake can stop before anyone sees it.
const MaxPerCall = 3

// Result is one archived session.
type Result struct {
	Session, Agent, Cwd string
	Stopped             []int32
	// Freed is the private memory the session held.
	Freed uint64
	// Resume is the command that brings the conversation back, "" if unknown.
	Resume string
	Reason string
	// LogErr: stopped, but not written to the kill log.
	LogErr error
}

// Stop stops s's agent and then those of members that outlive it, and writes
// the kill log. created holds each pid's creation time; a pid without one is
// left alone. On error the result still lists what was stopped.
func Stop(s activity.Session, members []int32, created map[int32]int64, reason string, k kill.Killer, now time.Time) (Result, error) {
	entry := kill.Entry{Time: now, Root: s.Pid, Command: s.Agent + " session " + s.ID, Worktree: s.Cwd,
		State: model.Active, Reasons: []string{reason}, PrivateBytes: s.Private, Skipped: []kill.Skip{}}
	res := Result{Session: s.ID, Agent: s.Agent, Cwd: s.Cwd, Reason: reason}
	// The agent goes first so it can save and close what it started; the rest
	// are only stopped if they outlive it.
	var failed error
	for _, pid := range append([]int32{s.Pid}, members...) {
		if created[pid] == 0 || len(entry.Killed) > 0 && pid == s.Pid {
			continue
		}
		switch err := k.Kill(pid, created[pid]); {
		case err == nil:
			entry.Killed = append(entry.Killed, pid)
		case errors.Is(err, kill.ErrGone):
		default:
			failed = errors.Join(failed, fmt.Errorf("pid %d: %w", pid, err))
			entry.Skipped = append(entry.Skipped, kill.Skip{Pid: pid, Reason: err.Error()})
		}
		if pid == s.Pid && failed != nil {
			return res, failed
		}
	}
	res.Stopped = entry.Killed
	if len(entry.Killed) > 0 {
		res.Freed = s.Private
		path, err := kill.LogPath()
		if err == nil {
			err = kill.AppendLog(path, entry)
		}
		res.LogErr = err
	}
	if failed != nil {
		return res, failed
	}
	resume := map[string]string{"claude": "claude --resume ", "codex": "codex resume "}[s.Agent]
	if resume != "" && s.ID != "" {
		res.Resume = "cd " + s.Cwd + " && " + resume + s.ID
	}
	return res, nil
}

// Look is one fresh reading of the machine.
type Look struct {
	Report activity.Report
	Facts  Facts
}

type Deps struct {
	// Look reads everything anew, with the report's idle limit set to idle.
	Look   func(idle time.Duration) (Look, error)
	Killer kill.Killer
	Now    func() time.Time
}

// Run archives up to MaxPerCall sessions idle for at least after, the longest
// unused first. Each is looked at again right before it is stopped, and left
// alone unless it is the same process, as unused and still allowed.
func Run(d Deps, after time.Duration) ([]Result, error) {
	after = max(after, MinIdle)
	// Refusing to stop what could not be logged, as SessionEnd does.
	if _, err := kill.LogPath(); err != nil {
		return nil, err
	}
	first, err := d.Look(after)
	if err != nil {
		return nil, err
	}
	var found []activity.Session
	for _, s := range first.Report.Sessions {
		if ok, _ := Archivable(first.Report, s, first.Facts, d.Now(), after); ok {
			found = append(found, s)
		}
	}
	slices.SortStableFunc(found, func(a, b activity.Session) int { return a.LastActive.Compare(*b.LastActive) })
	var out []Result
	var failed error
	for _, was := range found {
		if len(out) == MaxPerCall {
			break
		}
		second, err := d.Look(after)
		if err != nil {
			return out, errors.Join(failed, err)
		}
		i := slices.IndexFunc(second.Report.Sessions, func(s activity.Session) bool { return s.ID == was.ID })
		if i < 0 {
			continue
		}
		s := second.Report.Sessions[i]
		before, after2 := starts(first.Report), starts(second.Report)
		same := func(pid int32) bool { t, ok := before[pid]; return ok && t == after2[pid] }
		if s.Pid != was.Pid || !same(s.Pid) || s.LastActive == nil || !s.LastActive.Equal(*was.LastActive) || second.Facts.Created[s.Pid] == 0 {
			continue
		}
		ok, why := Archivable(second.Report, s, second.Facts, d.Now(), after)
		if !ok {
			continue
		}
		var members []int32
		for _, pid := range s.Members() {
			if same(pid) && slices.Contains(was.Members(), pid) {
				members = append(members, pid)
			}
		}
		reason, at := "archived by hobb: "+why, d.Now()
		// Nothing slow may come between this and the signal. What is left: a
		// prompt arriving after this read, or not yet written to the record,
		// in the microseconds until the signal lands.
		if !stillIdle(second.Facts, s, after2[s.Pid]) {
			continue
		}
		res, err := Stop(s, members, second.Facts.Created, reason, d.Killer, at)
		if len(res.Stopped) > 0 {
			out = append(out, res)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("session %s: %w", model.ShortID(s.ID), err))
		}
	}
	return out, failed
}

// stillIdle reads s's own record again: idle, and unchanged since s was looked at.
func stillIdle(f Facts, s activity.Session, start uint64) bool {
	if f.Record == nil {
		return false
	}
	r, err := f.Record(s.Pid, start)
	return err == nil && r.Status == string(activity.Idle) && r.SessionID == s.ID && r.Pid == s.Pid &&
		time.UnixMilli(max(r.UpdatedAt, r.PromptedAt)).Equal(*s.LastActive)
}

func starts(r activity.Report) map[int32]uint64 {
	out := map[int32]uint64{}
	for _, u := range r.Uses {
		out[u.Pid] = u.StartTicks
	}
	return out
}
