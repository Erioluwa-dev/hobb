// Package autoarchive decides which idle sessions hobb may archive with
// nobody asked, and does it. Whatever it cannot establish counts against.
package autoarchive

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// MinIdle is the shortest idle time that is ever enough, whatever is asked.
const MinIdle = time.Hour

// Facts are what the rules need beyond the report, read for the same look.
type Facts struct {
	// Warnings from reading the machine: any means the scan was incomplete.
	Warnings []string
	// Created is each process's creation time (ms since epoch), read before
	// the report: what the terminator checks before it signals.
	Created map[int32]int64
	// Parents is each process's parent, from the same read as Created.
	Parents map[int32]int32
	// Listening is the TCP ports one process itself listens on.
	Listening func(pid int32) ([]uint32, error)
	// Ancestors are this process and everything above it; nil is unknown.
	Ancestors map[int32]bool
	Keep      []string
	KeepErr   error
	Claims    inquiry.State
	ClaimsErr error
	// Recorded are the sessions whose launches the hooks wrote down.
	Recorded    []session.Session
	RecordedErr error
	// Attached says whether a terminal is showing the session.
	Attached func(activity.Session) (bool, error)
	// Record reads one process's own session record anew; nil refuses.
	Record func(pid int32, startTicks uint64) (activity.ClaudeRecord, error)
}

var fullID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Archivable says whether s may be archived unasked, and why. It is stricter
// than s.Unused; r must come from a look with an idle limit of after or less.
func Archivable(r activity.Report, s activity.Session, f Facts, now time.Time, after time.Duration) (bool, string) {
	after = max(after, MinIdle)
	switch {
	case s.Agent != "claude":
		return false, "only Claude sessions are archived unasked"
	case s.Status != activity.Idle:
		if s.Why != "" && !s.Unused && s.Status != activity.Unknown {
			return false, s.Why
		}
		return false, "its status is not idle"
	case !fullID.MatchString(s.ID):
		return false, "it has no full session id to resume it by"
	case s.LastActive == nil:
		return false, "when it was last used is unknown"
	case len(f.Warnings) > 0:
		return false, "the scan was incomplete: " + f.Warnings[0]
	}
	quiet := now.Sub(*s.LastActive)
	switch {
	case quiet < after:
		return false, "idle for " + activity.Age(quiet)
	case !s.Unused:
		return false, s.Why
	case len(s.Jobs) > 0:
		return false, "it has jobs running"
	case s.DamiRun != "":
		return false, "it is a dami run that is still live"
	case f.Ancestors == nil:
		return false, "cannot tell whether it is the session running this"
	}
	for _, o := range r.Sessions {
		switch {
		case o.Pid == s.Pid && o.ID != s.ID:
			return false, "its process also runs another session"
		case o.Pid != s.Pid && o.LaunchedBy == s.ID:
			return false, "a session it launched is still alive"
		}
	}
	members := s.Members()
	for _, pid := range append([]int32{s.Pid}, members...) {
		if f.Ancestors[pid] {
			return false, "it is the session running this"
		}
	}
	for _, u := range r.Uses {
		if u.Pid != s.Pid && slices.Contains(members, u.Pid) && isAgent(u.Command) {
			return false, "an agent is running below it"
		}
	}
	for _, run := range r.Runs {
		if !run.Dead && (slices.Contains(members, run.Pid) || run.Cwd != "" && same(run.Cwd, s.Cwd)) {
			return false, "a dami run of its own or in its folder is still live"
		}
	}
	if why := kept(s, f); why != "" {
		return false, why
	}
	if why := claimed(s, f, now); why != "" {
		return false, why
	}
	if why := listeningBelow(s, f); why != "" {
		return false, why
	}
	if f.Attached == nil {
		return false, "cannot tell whether a terminal is attached to it"
	}
	switch on, err := f.Attached(s); {
	case err != nil:
		return false, "cannot tell whether a terminal is attached to it: " + err.Error()
	case on:
		return false, "a terminal is attached to it, so someone may be looking"
	}
	return true, "idle for " + activity.Age(quiet)
}

func isAgent(command string) bool {
	args := strings.Fields(command)
	if len(args) == 0 {
		return false
	}
	return activity.Kind(&activity.Proc{Comm: filepath.Base(args[0]), Exe: args[0], Args: args}) != ""
}

func kept(s activity.Session, f Facts) string {
	if f.KeepErr != nil {
		return "the keep list cannot be read: " + f.KeepErr.Error()
	}
	if s.Cwd == "" {
		return "its folder is unknown, so the keep list cannot be checked"
	}
	for _, k := range f.Keep {
		if filepath.IsAbs(k) && inside(s.Cwd, k) || len(k) >= 8 && strings.HasPrefix(s.ID, k) {
			return "it is on the keep list"
		}
	}
	return ""
}

func resolve(p string) string {
	if to, err := filepath.EvalSymlinks(p); err == nil {
		return to
	}
	return filepath.Clean(p)
}

func same(a, b string) bool { return pathkey.Equal(resolve(a), resolve(b)) }

// inside: path is dir or below it. A kept folder keeps what is under it.
func inside(path, dir string) bool {
	if same(path, dir) {
		return true
	}
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err == nil && filepath.IsLocal(rel)
}

type group struct {
	root    int32
	created int64
}

// startedBy is everything known to be s's: its processes, what it was asked
// about, and the groups its hooks recorded, which may have left its tree.
func startedBy(s activity.Session, f Facts) []group {
	var started []group
	for _, pid := range s.Members() {
		started = append(started, group{pid, f.Created[pid]})
	}
	for _, q := range f.Claims.Inquiries {
		if q.Session == s.ID {
			started = append(started, group{q.Root, q.RootCreated})
		}
	}
	for _, rec := range f.Recorded {
		if rec.ID == s.ID {
			for _, g := range rec.Groups {
				started = append(started, group{g.Root, g.Created})
			}
		}
	}
	return started
}

// listeningBelow blocks on a port held by anything s started. The agent's own are
// its plumbing; a port no process is seen to hold could be anyone's.
func listeningBelow(s activity.Session, f Facts) string {
	const unknown = "cannot tell what is listening below it"
	if f.Listening == nil {
		return unknown
	}
	if f.Parents == nil {
		return "the process table was not read"
	}
	below := map[int32]bool{s.Pid: true}
	// A member is looked at even if it began after the process table was read.
	for _, pid := range s.Members() {
		below[pid] = true
	}
	for _, g := range startedBy(s, f) {
		if alive(f, g.root, g.created) {
			below[g.root] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for pid, parent := range f.Parents {
			if below[parent] && !below[pid] {
				below[pid], grew = true, true
			}
		}
	}
	for pid := range below {
		if pid == s.Pid {
			continue
		}
		switch ports, err := f.Listening(pid); {
		case err != nil:
			return unknown + ": " + err.Error()
		case len(ports) > 0:
			return "something it started is listening on a port"
		}
	}
	own, err := f.Listening(s.Pid)
	if err != nil {
		return unknown + ": " + err.Error()
	}
	for _, port := range s.Ports {
		if !slices.Contains(own, port) {
			return fmt.Sprintf("cannot tell who owns port %d", port)
		}
	}
	return ""
}

// claimed finds an open question to or by s, or a keep on anything s started.
func claimed(s activity.Session, f Facts, now time.Time) string {
	if f.ClaimsErr != nil {
		return "the claims cannot be read: " + f.ClaimsErr.Error()
	}
	if f.RecordedErr != nil {
		return "what it launched cannot be read: " + f.RecordedErr.Error()
	}
	if f.Created == nil {
		return "the process table was not read"
	}
	for _, q := range f.Claims.Inquiries {
		// An inquiry about a process that is gone is moot and never closes.
		if q.Open() && (q.Session == s.ID || q.FromSession == s.ID) && alive(f, q.Root, q.RootCreated) {
			return "it has an open inquiry"
		}
	}
	for _, g := range startedBy(s, f) {
		if v, ok := f.Claims.VerdictOn(g.root, g.created, now); ok && v.Verdict == model.Keep {
			return "there is a keep claim on something it started"
		}
	}
	return ""
}

// alive: an unreadable creation time could still be the process asked about.
func alive(f Facts, pid int32, created int64) bool {
	now, ok := f.Created[pid]
	return ok && (now == created || now == 0)
}

// LoadClaims reads the inquiry file and refuses one that may be hiding a keep.
func LoadClaims() (inquiry.State, error) {
	path, err := inquiry.Path()
	if err != nil {
		return inquiry.State{}, err
	}
	st, warnings, err := inquiry.Load(path)
	if err != nil {
		return inquiry.State{}, err
	}
	for _, w := range warnings {
		// A duplicate ask keeps the first intact, so it hides nothing.
		if !strings.HasSuffix(w, "asked twice; the first is kept") {
			return inquiry.State{}, errors.New(w)
		}
	}
	return st, nil
}

// LoadRecorded reads the recorded launches, refusing a partly readable file.
func LoadRecorded() ([]session.Session, error) {
	path, err := session.Path()
	if err != nil {
		return nil, err
	}
	sessions, bad, err := session.Load(path)
	if err == nil && len(bad) > 0 {
		err = fmt.Errorf("%s", bad[0])
	}
	return sessions, err
}
