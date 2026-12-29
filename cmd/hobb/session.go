package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/heavy"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/hook"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/oom"
	"github.com/Erioluwa-dev/hobb/internal/platform"
	"github.com/Erioluwa-dev/hobb/internal/render"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// killSession targets the session's recorded groups in any state. Proven
// groups waive the own-worktree block; inferred groups and bulk age rules do not.
func killSession(prefix string, opt kill.Options, stdin io.Reader, interactive bool, stdout, stderr io.Writer) int {
	sessions := loadSessions(stderr)
	s, err := session.Find(sessions, prefix)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return runSessionKill(sessions, s.ID, opt, stdin, interactive, stdout, stderr)
}

func runSessionKill(sessions []session.Session, id string, opt kill.Options, stdin io.Reader, interactive bool, stdout, stderr io.Writer) int {
	opt.Target, opt.Session = kill.BySession, id
	logPath, err := kill.LogPath()
	if err != nil && !opt.DryRun {
		fmt.Fprintf(stderr, "hobb: %v; refusing to kill without a log\n", err)
		return 1
	}
	snapshotAt := time.Now()
	res, snap, err := buildWith(sessions, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	ctx, err := sessionKillContext(snap, sessions, gitinfo.New(), os.Getwd, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "hobb: cannot tell which worktree hobb runs in, so cannot protect it: %v\n", err)
		return 1
	}
	return kill.Run(res.Groups, opt, ctx, kill.Env{
		Stdin:       stdin,
		Stdout:      stdout,
		Stderr:      stderr,
		Interactive: interactive,
		Killer:      platform.Terminator{},
		LogPath:     logPath,
		List:        platform.List,
		SnapshotAt:  snapshotAt,
	})
}

func sessionKillContext(snap engine.Snapshot, sessions []session.Session, git engine.Git, getwd func() (string, error), now time.Time) (kill.Context, error) {
	cwdWorktree, err := app.OwnWorktree(git, getwd)
	if err != nil {
		return kill.Context{}, err
	}
	return app.KillContext(snap, sessions, cwdWorktree, now), nil
}

// endPlan selects the groups safe to stop unattended when s ends: only groups
// s provably started, re-checked in a fresh snapshot against every member's
// pid and start time, keeping claims and protected ancestors intact. Of those
// it takes only leftover servers and watchers.
func endPlan(s session.Session, snap engine.Snapshot, inSlice func(int32) (bool, error), git engine.Git, claims engine.Claims, now time.Time) kill.Plan {
	if s.ID == "" || s.Handover || snap == nil || inSlice == nil || git == nil {
		return kill.Plan{}
	}
	proven := map[int32]int64{}
	for _, g := range s.Groups {
		if g.Proven && g.Root != 0 && g.Created > 0 {
			proven[g.Root] = g.Created
		}
	}
	if len(proven) == 0 {
		return kill.Plan{}
	}
	res := engine.BuildWith(snap, git, session.NewIndex([]session.Session{s}), claims)
	procs := snap.Processes()
	byPid := map[int32]model.ProcInfo{}
	for _, p := range procs {
		byPid[p.Pid] = p
	}
	var cand []model.Group
	for _, g := range res.Groups {
		rootCreated, ok := proven[g.Root]
		if !ok || g.Session != s.ID || !g.SessionProven {
			continue
		}
		if len(g.Members) == 0 || g.Members[0].Pid != g.Root || g.Members[0].Created != rootCreated {
			continue
		}
		// Any unattributed child group sitting directly under a member of g could
		// not have its ownership read; skip g rather than risk a partial or unsafe stop.
		if !membersProven(g, rootCreated, byPid) || hasUnprovenChildGroup(g, res.Groups) || !leftover(g, inSlice) {
			continue
		}
		cand = append(cand, g)
	}
	if len(cand) == 0 {
		return kill.Plan{}
	}
	ctx := kill.Context{
		Now:       now,
		Protected: kill.Protected(procs, snap.Self()),
		Session:   s.ID,
	}
	plan, err := kill.MakePlan(cand, kill.Options{Target: kill.BySession, Session: s.ID, Yes: true}, ctx)
	if err != nil || plan.Refused != "" {
		return kill.Plan{}
	}
	return plan
}

// leftover reports whether g is a server or watcher nobody meant to keep. A
// member that is a heavy job or in the heavy-job slice, or one whose cgroup
// cannot be read, may be a render or build meant to outlive the session.
func leftover(g model.Group, inSlice func(int32) (bool, error)) bool {
	serves := len(g.Ports) > 0
	for _, m := range g.Members {
		if in, err := inSlice(m.Pid); err != nil || in || heavy.Job(m.Cmdline) {
			return false
		}
		serves = serves || heavy.Serves(m.Cmdline)
	}
	return serves
}

// membersProven reports whether every member of g has a verified pid and start
// time in the fresh snapshot and a live parent chain inside g up to g.Root.
func membersProven(g model.Group, rootCreated int64, byPid map[int32]model.ProcInfo) bool {
	inGroup := map[int32]model.Process{}
	for _, m := range g.Members {
		raw, ok := byPid[m.Pid]
		if !ok || m.Pid <= 0 || m.Created <= 0 || raw.Created != m.Created || m.Created < rootCreated {
			return false
		}
		inGroup[m.Pid] = m
	}
	for _, m := range g.Members {
		cur := m
		reached := cur.Pid == g.Root
		for range len(g.Members) {
			if reached {
				break
			}
			par, ok := inGroup[cur.PPid]
			if !ok || par.Created > cur.Created {
				return false
			}
			cur = par
			reached = cur.Pid == g.Root
		}
		if !reached {
			return false
		}
	}
	return true
}

func hasUnprovenChildGroup(g model.Group, all []model.Group) bool {
	inGroup := map[int32]int64{}
	for _, m := range g.Members {
		inGroup[m.Pid] = m.Created
	}
	for _, other := range all {
		if other.Root == g.Root || len(other.Members) == 0 {
			continue
		}
		r := other.Members[0]
		parCreated, ok := inGroup[r.PPid]
		if !ok {
			continue
		}
		if r.Created == 0 || r.Created >= parCreated {
			if !other.SessionProven || other.Session != g.Session || other.Owner == nil {
				return true
			}
		}
	}
	return false
}

type endDeps struct {
	now      func() time.Time
	snapshot func() (engine.Snapshot, error)
	git      engine.Git
	inSlice  func(int32) (bool, error)
	killer   kill.Killer
	list     func() ([]model.ProcInfo, error)
	// conns, cpu and wait are how a group is shown to be out of use.
	conns func() ([]tcpConn, error)
	cpu   func(int32) (time.Duration, error)
	wait  func(time.Duration)
}

func realEndDeps() endDeps {
	return endDeps{
		now: time.Now,
		snapshot: func() (engine.Snapshot, error) {
			return platform.Take()
		},
		git:     gitinfo.New(),
		inSlice: scope.InSlice,
		killer:  platform.Terminator{},
		list:    platform.List,
		conns:   tcpTable,
		cpu:     cpuUsed,
		wait:    time.Sleep,
	}
}

// endKill is SessionEnd's unattended cleanup: it stops only leftover servers in
// groups the session provably started and nothing is using, leaving other work, inferred groups and anything uncertain alone.
func endKill(id string) error {
	return endKillWith(id, realEndDeps())
}

func endKillWith(id string, d endDeps) error {
	// current is what is on record now; ok is false when this session is to be
	// left alone, anything unreadable included.
	current := func() (session.Session, engine.Claims, bool) {
		sessions, ok := loadSessionsStrict()
		if !ok {
			return session.Session{}, nil, false
		}
		s, err := session.Find(sessions, id)
		if err != nil || s.ID != id || s.Handover || !slices.ContainsFunc(s.Groups, func(g session.Group) bool { return g.Proven }) {
			return session.Session{}, nil, false
		}
		claims, ok := loadClaimsStrict(d.now())
		return s, claims, ok
	}
	if _, _, ok := current(); !ok {
		return nil
	}
	logPath, err := kill.LogPath()
	if err != nil {
		return fmt.Errorf("ending session %s: %v; refusing to kill without a log", model.ShortID(id), err)
	}
	var snapshotAt time.Time
	look := func() (kill.Plan, error) {
		snapshotAt = d.now()
		snap, err := d.snapshot()
		if err != nil {
			return kill.Plan{}, fmt.Errorf("ending session %s: %v", model.ShortID(id), err)
		}
		// Read after the snapshot: a handover or a claim may have just landed.
		s, claims, ok := current()
		if !ok {
			return kill.Plan{}, nil
		}
		return endPlan(s, snap, d.inSlice, d.git, claims, d.now()), nil
	}
	plan, err := look()
	if err != nil || len(plan.Killable()) == 0 {
		return err
	}
	idle := outOfUse(plan.Killable(), d)
	if len(idle) == 0 {
		return nil
	}
	// SessionEnd stops only the members re-checked in its plan; a late sweep
	// cannot prove that a reused parent pid still belongs to this session.
	var probs []string
	var lookErr error
	for _, was := range plan.Killable() {
		pids, ok := idle[was.Group.Root]
		if !ok {
			continue
		}
		// Measuring took time, and so does each stop: look again before every
		// group, and stop it only if it still passes and still holds exactly the
		// members measured.
		plan, lookErr = look()
		again := plan.Killable()
		if lookErr != nil || len(again) == 0 {
			break
		}
		i := slices.IndexFunc(again, func(it kill.Item) bool { return it.Group.Root == was.Group.Root })
		if i < 0 {
			continue
		}
		it := again[i]
		var held []int32
		for _, m := range it.Group.Members {
			held = append(held, m.Pid)
		}
		slices.Sort(held)
		if !slices.Equal(held, pids) {
			continue
		}
		// A client may have connected since the group was measured: asked last,
		// right before this group is stopped.
		conns, err := d.conns()
		if err != nil || connectedTo(pids, it.Group.Ports, conns) {
			continue
		}
		out := kill.Carry(kill.Plan{Items: []kill.Item{it}}, d.killer, nil, snapshotAt, logPath, d.now)
		if out.SweepErr != nil {
			probs = append(probs, fmt.Sprintf("could not check for processes spawned during the kill: %v", out.SweepErr))
		}
		for _, le := range out.LogErrs {
			probs = append(probs, fmt.Sprintf("kill of group %d was NOT logged: %v", it.Group.Root, le.Err))
		}
	}
	if len(probs) > 0 {
		return errors.Join(fmt.Errorf("ending session %s: %s", model.ShortID(id), strings.Join(probs, "; ")), lookErr)
	}
	return lookErr
}

func loadSessionsStrict() ([]session.Session, bool) {
	path, err := session.Path()
	if err != nil {
		return nil, false
	}
	sessions, bad, err := session.Load(path)
	if err != nil || len(bad) > 0 {
		return nil, false
	}
	return sessions, true
}

func loadClaimsStrict(now time.Time) (engine.Claims, bool) {
	path, err := inquiry.Path()
	if err != nil {
		return nil, false
	}
	st, warnings, err := inquiry.Load(path)
	if err != nil {
		return nil, false
	}
	for _, w := range warnings {
		// Corrupt lines or answers to unknown inquiries could hide a keep claim;
		// a duplicate ask id warning keeps the inquiry intact and hides no keep.
		if !strings.HasSuffix(w, "asked twice; the first is kept") {
			return nil, false
		}
	}
	return inquiry.NewIndex(st, now), true
}

// hookCmd always exits 0: a failing hook would block or nag the agent, and
// hobb's bookkeeping is never worth that. Problems go out as one line.
func hookCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return hookCmdWith(args, stdin, stdout, stderr, realEndDeps())
}

func hookCmdWith(args []string, stdin io.Reader, stdout, stderr io.Writer, d endDeps) (code int) {
	var problems []string
	defer func() {
		if r := recover(); r != nil {
			problems = append(problems, fmt.Sprintf("internal error: %v", r))
		}
		if len(problems) > 0 {
			fmt.Fprintf(stderr, "hobb hook: %s\n", strings.Join(problems, "; "))
		}
		code = 0
	}()
	if len(args) != 0 {
		problems = append(problems, "hook takes no arguments")
		return 0
	}
	path, err := session.Path()
	if err != nil {
		problems = append(problems, err.Error())
		return 0
	}
	// Without the inquiry file the hook still records the session; it just
	// cannot tell the agent about questions.
	inqPath, err := inquiry.Path()
	if err != nil {
		problems = append(problems, err.Error())
	}
	noticePath, err := home.File("notices.jsonl")
	if err != nil {
		problems = append(problems, err.Error())
	}
	// Without its own path the hook has nothing to run in front of a command,
	// and heavy.Wrap then leaves every command as it is.
	exe, err := os.Executable()
	if err != nil {
		problems = append(problems, err.Error())
	}
	err = hook.Handle(stdin, hook.Deps{
		Now:         d.now,
		Snapshot:    d.snapshot,
		Fresh:       platform.Fresh,
		Git:         d.git,
		Path:        path,
		EndKill:     func(id string) error { return endKillWith(id, d) },
		Warn:        func(w string) { problems = append(problems, w) },
		InquiryPath: inqPath,
		Out:         stdout,
		Enter:       runtime.GOOS == "linux" && os.Getenv("HOBB_ENTER") != "off",
		Exe:         exe,
		Allowed:     func(cwd string) bool { return hook.UserSettings().Allows(exe, cwd) },
		NoticePath:  noticePath,
		Kills:       oom.System().Since,
		ScopeOf:     scope.Of,
		EnvSessions: activity.SessionIDs,
	})
	if err != nil {
		problems = append(problems, strings.Join(strings.Fields(strings.ReplaceAll(err.Error(), "\n", "; ")), " "))
	}
	return 0
}

func sessionsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON sessions with their live groups")
	all := fs.Bool("all", false, "include ended sessions with no live groups")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sessions takes no arguments\n%s", usage)
		return 2
	}
	sessions := loadSessions(stderr)
	res, snap, err := buildWith(sessions, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	views := app.SessionViews(sessions, res.Groups, snap)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(views); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		return 0
	}
	if len(views) == 0 {
		fmt.Fprintln(stdout, "no sessions recorded (wire them up with `hobb hooks print`)")
		return 0
	}
	hidden := 0
	if !*all {
		shown := views[:0]
		for _, v := range views {
			if v.Status == "ended" && len(v.Live) == 0 {
				hidden++
				continue
			}
			shown = append(shown, v)
		}
		views = shown
	}
	if err := writeSessions(stdout, views, time.Now()); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	if hidden > 0 {
		fmt.Fprintf(stdout, "%d ended sessions hidden (--all)\n", hidden)
	}
	return 0
}

func writeSessions(w io.Writer, views []app.SessionView, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tAGENT\tSTATUS\tAGE\tWORKTREE\tLIVE GROUPS")
	for _, v := range views {
		started := "-"
		if !v.Started.IsZero() {
			started = render.Age(now.Sub(v.Started)) + " ago"
		}
		wt := "-"
		if v.Worktree != "" {
			wt = filepath.Base(v.Worktree)
		}
		agent := "-"
		if v.Agent != "" {
			agent = fmt.Sprintf("%s (pid %d)", v.Agent, v.AgentPid)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n", model.ShortID(v.ID), agent, v.Status, started, wt, len(v.Live))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, v := range views {
		if len(v.Live) == 0 {
			continue
		}
		fmt.Fprintf(w, "\nsession %s:\n", v.ID)
		if err := render.Table(w, v.Live, now); err != nil {
			return err
		}
	}
	return nil
}

func hooksCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "print" {
		fmt.Fprintf(stderr, "usage: hobb hooks print\n")
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: cannot find my own path, so the snippet would not run: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(hooksSnippet(exe)); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	// Said and not printed as JSON: pasted whole, a second "permissions" key
	// would drop the user's own rules.
	r := hook.Rules(exe)
	fmt.Fprintf(stderr, "hobb: to cap heavy commands outside auto and bypass modes, also add to permissions.allow: %q and %q\n", r[0], r[1])
	return 0
}

type hookCommand struct {
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Timeout int      `json:"timeout,omitempty"`
}

type hookMatcher struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// hooksSnippet uses the exec form (command plus args) so no shell sits
// between the agent and hobb: the quoting is the same under Git Bash
// and PowerShell, and the agent is hobb's direct parent.
func hooksSnippet(exe string) map[string]map[string][]hookMatcher {
	cmd := func(timeout int) []hookCommand {
		return []hookCommand{{Type: "command", Command: exe, Args: []string{"hook"}, Timeout: timeout}}
	}
	return map[string]map[string][]hookMatcher{"hooks": {
		"SessionStart":     {{Hooks: cmd(0)}},
		"UserPromptSubmit": {{Hooks: cmd(0)}},
		"PreToolUse":       {{Matcher: "Bash", Hooks: cmd(0)}},
		"PostToolUse":      {{Matcher: "Bash", Hooks: cmd(0)}},
		// A call that fails ends with this event instead of PostToolUse.
		"PostToolUseFailure": {{Matcher: "Bash", Hooks: cmd(0)}},
		// SessionEnd hooks share a 1.5 s budget by default; a snapshot and a
		// kill take longer, and a longer timeout raises the budget.
		"SessionEnd": {{Hooks: cmd(30)}},
	}}
}
