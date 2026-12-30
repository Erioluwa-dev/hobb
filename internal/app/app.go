// Package app holds the command logic shared by the CLI and the MCP server:
// everything between "take a snapshot" and "print the answer". Each caller
// keeps its own output format; the data and the rules come from here, so the
// two front ends cannot drift apart.
package app

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// LoadSessions never fails a command: without session facts the groups are
// still worth showing, just with less certainty.
func LoadSessions(warn func(string)) []session.Session {
	path, err := session.Path()
	if err != nil {
		warn(fmt.Sprintf("sessions unavailable: %v", err))
		return nil
	}
	sessions, bad, err := session.Load(path)
	for _, b := range bad {
		warn("unreadable session event, skipped: " + b)
	}
	if err != nil {
		warn(fmt.Sprintf("sessions unavailable: %v", err))
	}
	return sessions
}

// LoadInquiries never fails a command, for the same reason as LoadSessions.
func LoadInquiries(warn func(string)) inquiry.State {
	path, err := inquiry.Path()
	if err != nil {
		warn(fmt.Sprintf("inquiries unavailable: %v", err))
		return inquiry.State{}
	}
	st, warnings, err := inquiry.Load(path)
	for _, w := range warnings {
		warn("inquiries: " + w)
	}
	if err != nil {
		warn(fmt.Sprintf("inquiries unavailable: %v", err))
	}
	return st
}

// Build groups a snapshot with the session and inquiry facts on disk.
func Build(snap engine.Snapshot, git engine.Git, sessions []session.Session, now time.Time, warn func(string)) engine.Result {
	return build(snap, git, sessions, now, warn, nil)
}

// BuildForPort groups the listeners for port with the same attribution as Build.
func BuildForPort(snap engine.Snapshot, git engine.Git, sessions []session.Session, now time.Time, warn func(string), port uint32) engine.Result {
	return build(snap, git, sessions, now, warn, &port)
}

func build(snap engine.Snapshot, git engine.Git, sessions []session.Session, now time.Time, warn func(string), port *uint32) engine.Result {
	index := session.NewIndex(sessions)
	claims := inquiry.NewIndex(LoadInquiries(warn), now)
	var res engine.Result
	if port == nil {
		res = engine.BuildWith(snap, git, index, claims)
	} else {
		res = engine.BuildForPort(snap, git, index, claims, *port)
	}
	applyEnvSessions(res.Groups, sessions, Alive(snap), activity.SessionIDs)
	for _, w := range res.Warnings {
		warn(w)
	}
	return res
}

// WhoAmI names the caller for --from and --by defaults: the agent session
// hobb runs under when the hooks recorded it, else the agent, else the
// OS user. The session id, when known, keeps an agent from being asked its
// own question.
func WhoAmI(snap engine.Snapshot, sessions []session.Session) (name, sessionID string) {
	if p, agent, ok := engine.AgentAncestor(snap, snap.Self()); ok {
		if s, ok := session.ByAgent(sessions, p.Pid, p.Created); ok {
			return agent + " session " + model.ShortID(s.ID), s.ID
		}
		return fmt.Sprintf("%s (pid %d)", agent, p.Pid), ""
	}
	if u := os.Getenv("USERNAME"); u != "" {
		return u, ""
	}
	return "someone", ""
}

// ResolveGroup finds the group a `<pid|:port>` argument names.
func ResolveGroup(groups []model.Group, spec string) (model.Group, error) {
	if strings.HasPrefix(spec, ":") {
		n, err := strconv.ParseUint(spec[1:], 10, 16)
		if err != nil || n == 0 {
			return model.Group{}, fmt.Errorf("invalid port %q", spec)
		}
		if g, ok := engine.ByPort(groups, uint32(n)); ok {
			return g, nil
		}
		return model.Group{}, fmt.Errorf("no dev process group is listening on %d", n)
	}
	n, err := strconv.ParseInt(spec, 10, 32)
	if err != nil || n <= 0 {
		return model.Group{}, fmt.Errorf("invalid pid %q (use :<port> for a port)", spec)
	}
	if g, ok := engine.ByPid(groups, int32(n)); ok {
		return g, nil
	}
	return model.Group{}, fmt.Errorf("pid %d is not in any dev process group", n)
}

// PortHolder finds the group on port n. When no group holds it, msg says
// who does, or that nobody does: a database or other non-dev listener is not
// a group, but saying "nothing is listening" would be false.
func PortHolder(groups []model.Group, snap engine.Snapshot, n uint32) (g model.Group, found bool, msg string) {
	if g, ok := engine.ByPort(groups, n); ok {
		return g, true, ""
	}
	for pid, ps := range snap.Ports() {
		for _, p := range ps {
			if p == n {
				return model.Group{}, false, fmt.Sprintf("%d is held by pid %d (%s), which is not a dev process", n, pid, nameOf(snap, pid))
			}
		}
	}
	return model.Group{}, false, fmt.Sprintf("nothing is listening on %d", n)
}

func nameOf(snap engine.Snapshot, pid int32) string {
	for _, p := range snap.Processes() {
		if p.Pid == pid {
			return p.Name
		}
	}
	return "unknown"
}

// SessionView is one row of `sessions`.
type SessionView struct {
	session.Session
	Status string        `json:"status"`
	Live   []model.Group `json:"liveGroups"`
}

func SessionViews(sessions []session.Session, groups []model.Group, snap engine.Snapshot) []SessionView {
	alive := Alive(snap)
	views := make([]SessionView, 0, len(sessions))
	for _, s := range sessions {
		v := SessionView{Session: s, Live: []model.Group{}}
		switch created, ok := alive[s.AgentPid]; {
		case !s.Ended.IsZero():
			v.Status = "ended"
		case s.AgentPid != 0 && ok && created == s.AgentCreated:
			v.Status = "live"
		default:
			v.Status = "agent gone"
		}
		for _, g := range groups {
			if g.Session == s.ID {
				v.Live = append(v.Live, g)
			}
		}
		views = append(views, v)
	}
	return views
}

// Alive maps each live pid to its creation time.
func Alive(snap engine.Snapshot) map[int32]int64 {
	alive := map[int32]int64{}
	for _, p := range snap.Processes() {
		alive[p.Pid] = p.Created
	}
	return alive
}

// ErrNoWorktree is an inbox with nobody to address it to.
var ErrNoWorktree = errors.New("not in a git worktree; pass --worktree, --session or --all")

// InboxFilter decides whose inbox to read: the named session and worktree,
// or the cwd's worktree when neither nor all is given.
func InboxFilter(git engine.Git, worktree, sessionID string, all bool, getwd func() (string, error)) (inquiry.Filter, error) {
	f := inquiry.Filter{All: all}
	if sessionID != "" {
		f.Sessions = append(f.Sessions, sessionID)
	}
	if worktree == "" && (sessionID != "" || all) {
		return f, nil
	}
	dir := worktree
	if dir == "" {
		cwd, err := getwd()
		if err != nil {
			return f, err
		}
		dir = cwd
	}
	o, err := git.Owner(dir)
	switch {
	case err != nil:
		return f, fmt.Errorf("worktree of %s: %w", dir, err)
	case o != nil:
		f.Worktrees = append(f.Worktrees, o.Worktree)
	case worktree != "":
		f.Worktrees = append(f.Worktrees, worktree)
	default:
		return f, ErrNoWorktree
	}
	return f, nil
}

// Inbox applies the caller's own session to f (its own questions hidden,
// questions to it shown) and returns the open inquiries on live processes.
func Inbox(st inquiry.State, f inquiry.Filter, sessionGiven bool, snap engine.Snapshot, sessions []session.Session) []inquiry.Inquiry {
	if _, mine := WhoAmI(snap, sessions); mine != "" {
		f.Exclude = mine
		if !sessionGiven {
			f.Sessions = append(f.Sessions, mine)
		}
	}
	alive := Alive(snap)
	return st.Inbox(f, func(pid int32, created int64) bool { c, ok := alive[pid]; return ok && c == created })
}

// AskResult is what `ask` reports, with the answer when it waited for one.
type AskResult struct {
	inquiry.Asked
	Answer   *inquiry.Verdict `json:"answer,omitempty"`
	TimedOut bool             `json:"timedOut,omitempty"`
}

// OwnWorktree is the worktree hobb runs in; "" outside any repo.
func OwnWorktree(git engine.Git, getwd func() (string, error)) (string, error) {
	cwd, err := getwd()
	if err != nil {
		return "", err
	}
	o, err := git.Owner(cwd)
	if err != nil || o == nil {
		return "", err
	}
	return o.Worktree, nil
}

// KillContext is what hobb knows about itself for the hard blocks and
// the self-release rule. cwdWorktree is "" for a session kill, which skips
// the own-worktree block.
func KillContext(snap engine.Snapshot, sessions []session.Session, cwdWorktree string, now time.Time) kill.Context {
	_, mySession := WhoAmI(snap, sessions)
	return kill.Context{
		Now:         now,
		CwdWorktree: cwdWorktree,
		Protected:   kill.Protected(snap.Processes(), snap.Self()),
		Session:     mySession,
	}
}

// ErrNoProjects is a du with nothing to measure.
var ErrNoProjects = errors.New("no git projects found")

// Du measures disk for the projects the paths resolve to.
func Du(paths []string, warn func(string)) (disk.Report, error) {
	start := time.Now()
	if len(paths) == 0 {
		paths = []string{"."}
	}
	projects := disk.Resolve(paths, warn)
	if len(projects) == 0 {
		return disk.Report{}, ErrNoProjects
	}
	opt := disk.Options{Warn: warn}
	if dir, err := disk.CacheDir(); err != nil {
		warn(fmt.Sprintf("identity cache disabled: %v", err))
	} else {
		opt.CacheDir = dir
	}
	var rep disk.Report
	for _, p := range projects {
		u, s := disk.Scan(p, opt)
		rep.Projects = append(rep.Projects, u)
		rep.Stats.Add(s)
	}
	rep.ElapsedMS = time.Since(start).Milliseconds()
	return rep, nil
}
