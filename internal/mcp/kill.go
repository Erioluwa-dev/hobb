package mcp

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/render"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// TokenTTL is how long a kill_plan token stays good. Short, because the
// plan describes processes that can change under it; kill_confirm re-checks
// anyway, so this only bounds how stale an agent's reading of the plan is.
const TokenTTL = 2 * time.Minute

type procKey struct {
	Pid     int32
	Created int64
}

type ticket struct {
	opt     kill.Options
	procs   map[procKey]bool
	expires time.Time
}

// tickets live in memory only: a restarted server forgets every plan, which
// errs toward killing nothing.
type tickets struct {
	mu   sync.Mutex
	live map[string]ticket
	// spent remembers used and expired tokens until they would have expired,
	// so a second use gets a clear "already used" instead of "unknown".
	spent map[string]time.Time
}

func (t *tickets) issue(opt kill.Options, procs map[procKey]bool, now time.Time) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot make a token: %w", err)
	}
	tok := "kp_" + hex.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	t.live[tok] = ticket{opt: opt, procs: procs, expires: now.Add(TokenTTL)}
	return tok, nil
}

// take spends tok whatever happens next, so a token can never confirm twice
// even when two confirms race.
func (t *tickets) take(tok string, now time.Time) (ticket, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, found := t.live[tok]
	if !found {
		if _, used := t.spent[tok]; used {
			return ticket{}, errors.New("this token was already used; call kill_plan again for a new plan and token")
		}
		return ticket{}, errors.New("unknown token; call kill_plan first and pass the token it returns")
	}
	delete(t.live, tok)
	t.spent[tok] = tk.expires
	if !now.Before(tk.expires) {
		return ticket{}, fmt.Errorf("this token expired %s after kill_plan issued it; call kill_plan again and review the new plan", render.Age(TokenTTL))
	}
	t.prune(now)
	return tk, nil
}

func (t *tickets) prune(now time.Time) {
	for tok, exp := range t.spent {
		if now.After(exp.Add(TokenTTL)) {
			delete(t.spent, tok)
		}
	}
	for tok, tk := range t.live {
		if now.After(tk.expires.Add(TokenTTL)) {
			delete(t.live, tok)
		}
	}
}

type planned struct {
	plan       kill.Plan
	logPath    string
	snapshotAt time.Time
}

// makePlan is the CLI's kill planning with the MCP path's fixed choices:
// always `--yes`, never `--dry-run`, never interactive. So the bulk age
// rule and the keep refusal apply exactly as to an unattended CLI kill.
func (s *Server) makePlan(opt kill.Options) (planned, error) {
	opt.Yes, opt.DryRun = true, false
	logPath, err := kill.LogPath()
	if err != nil {
		return planned{}, fmt.Errorf("%v; refusing to kill without a log", err)
	}
	cwdWorktree := ""
	if opt.Target != kill.BySession {
		cwdWorktree, err = app.OwnWorktree(s.d.Git, s.d.Getwd)
		if err != nil {
			return planned{}, fmt.Errorf("cannot tell which worktree hobb runs in, so cannot protect it: %v", err)
		}
	}
	snapshotAt := s.d.Now()
	w, err := s.world()
	if err != nil {
		return planned{}, err
	}
	ctx := app.KillContext(w.snap, w.sessions, cwdWorktree, s.d.Now())
	plan, err := kill.MakePlan(w.res.Groups, opt, ctx)
	if err != nil {
		return planned{}, err
	}
	return planned{plan: plan, logPath: logPath, snapshotAt: snapshotAt}, nil
}

func killSet(p kill.Plan) map[procKey]bool {
	out := map[procKey]bool{}
	for _, it := range p.Killable() {
		for _, m := range it.Order {
			out[procKey{m.Pid, m.Created}] = true
		}
	}
	return out
}

type procView struct {
	Pid     int32  `json:"pid"`
	Name    string `json:"name"`
	Created int64  `json:"created"`
}

type itemView struct {
	Root       int32       `json:"root"`
	State      model.State `json:"state"`
	Killable   bool        `json:"killable"`
	Blocked    string      `json:"blocked,omitempty"`
	AgeSeconds *int64      `json:"ageSeconds,omitempty"`
	KillOrder  []procView  `json:"killOrder"`
	Group      model.Group `json:"group"`
}

type planView struct {
	Token     string     `json:"token,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Refused   string     `json:"refused,omitempty"`
	Killable  int        `json:"killableGroups"`
	Processes int        `json:"processes"`
	Blocked   int        `json:"blockedGroups"`
	Items     []itemView `json:"items"`
	// Text is the plan exactly as `hobb kill` prints it, warnings
	// included, for an agent to quote to a person.
	Text string `json:"text"`
}

func viewPlan(p kill.Plan) (planView, error) {
	var buf bytes.Buffer
	if err := kill.WritePlan(&buf, p); err != nil {
		return planView{}, err
	}
	v := planView{Refused: p.Refused, Items: []itemView{}, Text: buf.String()}
	for _, it := range p.Items {
		iv := itemView{Root: it.Group.Root, State: it.Group.State, Killable: it.Blocked == "", Blocked: it.Blocked, Group: it.Group, KillOrder: []procView{}}
		if it.AgeKnown {
			secs := int64(it.Age / time.Second)
			iv.AgeSeconds = &secs
		}
		for _, m := range it.Order {
			iv.KillOrder = append(iv.KillOrder, procView{m.Pid, m.Name, m.Created})
		}
		if iv.Killable {
			v.Killable++
			v.Processes += len(it.Order)
		} else {
			v.Blocked++
		}
		v.Items = append(v.Items, iv)
	}
	return v, nil
}

func (s *Server) killPlan(raw json.RawMessage) toolResult {
	var a struct {
		Pid       int    `json:"pid"`
		Port      int    `json:"port"`
		Orphaned  bool   `json:"orphaned"`
		Stale     bool   `json:"stale"`
		Session   string `json:"session"`
		OlderThan string `json:"older_than"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	var opt kill.Options
	var err error
	if opt.OlderThan, err = duration("older_than", a.OlderThan); err != nil {
		return fail(err.Error())
	}
	targets := 0
	for _, set := range []bool{a.Pid != 0, a.Port != 0, a.Orphaned, a.Stale, a.Session != ""} {
		if set {
			targets++
		}
	}
	if targets != 1 {
		return fail("give exactly one target: pid, port, orphaned, stale or session")
	}
	switch {
	case a.Pid != 0:
		if a.Pid < 1 || a.Pid > 1<<31-1 {
			return fail(fmt.Sprintf("invalid pid %d", a.Pid))
		}
		opt.Target, opt.Pid = kill.ByPid, int32(a.Pid)
	case a.Port != 0:
		if a.Port < 1 || a.Port > 65535 {
			return fail(fmt.Sprintf("invalid port %d", a.Port))
		}
		opt.Target, opt.Port = kill.ByPort, uint32(a.Port)
	case a.Orphaned:
		opt.Target = kill.AllOrphaned
	case a.Stale:
		opt.Target = kill.AllStale
	default:
		found, err := session.Find(app.LoadSessions(s.d.Warn), a.Session)
		if err != nil {
			return fail(err.Error())
		}
		// The full id, so the confirm re-plans the same session even if a
		// new one later shares the prefix.
		opt.Target, opt.Session = kill.BySession, found.ID
	}

	p, err := s.makePlan(opt)
	if err != nil {
		return fail(err.Error())
	}
	v, err := viewPlan(p.plan)
	if err != nil {
		return fail(err.Error())
	}
	switch {
	case p.plan.Refused != "":
		return failData("refused, no token issued: "+p.plan.Refused, v)
	case v.Killable == 0:
		return failData("every targeted group is blocked; nothing can be killed and no token was issued", v)
	}
	now := s.d.Now()
	tok, err := s.tickets.issue(opt, killSet(p.plan), now)
	if err != nil {
		return fail(err.Error())
	}
	exp := now.Add(TokenTTL)
	v.Token, v.ExpiresAt = tok, &exp
	return result(v, false)
}

func failData(msg string, v any) toolResult {
	text, err := encode(v, false)
	if err != nil {
		return fail(msg + " (and the plan could not be encoded: " + err.Error() + ")")
	}
	return failWith(msg, text)
}

type killedView struct {
	Root    int32       `json:"root"`
	Killed  []procView  `json:"killed"`
	Skipped []kill.Skip `json:"skipped"`
	Logged  bool        `json:"logged"`
}

type confirmView struct {
	Groups      []killedView `json:"groups"`
	KilledProcs int          `json:"killedProcesses"`
	FreedMB     uint64       `json:"freedPrivateMB"`
	SweepError  string       `json:"sweepError,omitempty"`
	LogErrors   []string     `json:"logErrors,omitempty"`
}

func (s *Server) killConfirm(raw json.RawMessage) toolResult {
	var a struct {
		Token string `json:"token"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	if a.Token == "" {
		return fail("kill_confirm needs the token from kill_plan; call kill_plan first")
	}
	tk, err := s.tickets.take(a.Token, s.d.Now())
	if err != nil {
		return fail(err.Error())
	}
	p, err := s.makePlan(tk.opt)
	if err != nil {
		return fail("nothing killed: re-planning failed: " + err.Error())
	}
	v, err := viewPlan(p.plan)
	if err != nil {
		return fail(err.Error())
	}
	switch {
	case p.plan.Refused != "":
		return failData("nothing killed: the plan is now refused: "+p.plan.Refused, v)
	case !maps.Equal(killSet(p.plan), tk.procs):
		return failData("nothing killed: the processes to kill changed since kill_plan; review this new plan and call kill_plan again", v)
	}

	out := kill.Carry(p.plan, s.d.Killer, s.d.List, p.snapshotAt, p.logPath, s.d.Now)
	cv := confirmView{Groups: []killedView{}, KilledProcs: out.KilledProcs, FreedMB: render.MB(out.Freed)}
	unlogged := map[int]bool{}
	for _, le := range out.LogErrs {
		unlogged[le.Result] = true
		s.d.Warn(fmt.Sprintf("ERROR: kill of group %d was NOT logged: %v", out.Results[le.Result].Item.Group.Root, le.Err))
		cv.LogErrors = append(cv.LogErrors, fmt.Sprintf("kill of group %d was NOT logged: %v", out.Results[le.Result].Item.Group.Root, le.Err))
	}
	for i, r := range out.Results {
		kv := killedView{Root: r.Item.Group.Root, Killed: []procView{}, Skipped: r.Skipped, Logged: len(r.Killed) > 0 && !unlogged[i]}
		if kv.Skipped == nil {
			kv.Skipped = []kill.Skip{}
		}
		for _, m := range r.Killed {
			kv.Killed = append(kv.Killed, procView{m.Pid, m.Name, m.Created})
		}
		cv.Groups = append(cv.Groups, kv)
	}
	if out.SweepErr != nil {
		cv.SweepError = "could not check for processes spawned during the kill: " + out.SweepErr.Error()
	}
	switch {
	case out.KilledProcs == 0:
		return failData("nothing was killed: every process was already gone or could not be killed (see skipped)", cv)
	case len(cv.LogErrors) > 0 || cv.SweepError != "":
		return failData(fmt.Sprintf("killed %d processes, but with problems (see logErrors / sweepError)", out.KilledProcs), cv)
	}
	return result(cv, false)
}
