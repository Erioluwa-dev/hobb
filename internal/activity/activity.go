// Package activity finds every live coding-agent session on the machine and
// everything it is running, including jobs that have left its process tree.
// It reads process facts and session metadata only, never conversation text.
package activity

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Erioluwa-dev/hobb/internal/agentkind"
	"github.com/Erioluwa-dev/hobb/internal/label"
)

// Proc is one process as read in a single pass over the process table.
type Proc struct {
	Pid, PPid int32
	Comm      string
	Exe       string
	Args      []string
	Cwd       string
	// StartTicks identifies the process together with Pid.
	StartTicks uint64
	Started    time.Time
	Ticks      uint64  // CPU time since its start
	CPU        float64 // percent of one core
	Private    uint64
	Ports      []uint32
	Env        EnvIDs
	// Threads are Codex conversations whose rollout file the process has open.
	Threads []Thread
}

// EnvIDs are the session markers agents put in the environment of what they
// start. No other variable is kept. Nested agents leave both pairs behind.
type EnvIDs struct {
	Claude, Codex string // session and thread id
	// Tool: started by a tool call, unlike an MCP server or other plumbing.
	ClaudePid int32 // CLAUDE_PID: the pid of the Claude session whose tool ran it
	CodexTool bool
}

func (e EnvIDs) any() bool { return e.Claude != "" || e.Codex != "" }

type Thread struct {
	ID         string
	LastActive time.Time
}

// ClaudeRecord is Claude Code's own record of a running session.
type ClaudeRecord struct {
	Pid        int32  `json:"pid"`
	ProcStart  string `json:"procStart"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Cwd        string `json:"cwd"`
	Status     string `json:"status"`
	UpdatedAt  int64  `json:"updatedAt"`
	PromptedAt int64  `json:"promptedAt"`
	Tmux       string `json:"tmux"`
}

// Run is one headless agent run recorded by the dami hub.
type Run struct {
	Hub     string `json:"hub"`
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Model   string `json:"model,omitempty"`
	Cwd     string `json:"cwd"`
	Status  string `json:"status"`
	Pid     int32  `json:"pid"`
	Started int64  `json:"started"`
	// Dead: the hub says running, but no such process exists.
	Dead bool `json:"dead,omitempty"`
}

type Status string

const (
	Busy    Status = "busy"
	Idle    Status = "idle"
	Shell   Status = "shell"   // idle, but a background command still runs
	Waiting Status = "waiting" // stopped at a question for its owner
	Server  Status = "server"  // hosts other sessions, holds none itself
	Unknown Status = "unknown"
	Ended   Status = "ended" // the agent is gone, its jobs are not
)

// Job is work a session started: a tool call's process and all below it.
type Job struct {
	Pid       int32     `json:"pid"`
	Command   string    `json:"command"`
	Started   time.Time `json:"started"`
	CPU       float64   `json:"cpu_percent"`
	Private   uint64    `json:"private_bytes"`
	Processes int       `json:"processes"`
	Ports     []uint32  `json:"ports"`
	// Via is how the job was tied to the session: tree, env or cmdline.
	Via string `json:"via"`
	// Proven: every member was tied by tree or environment. A session id in a
	// command line only mentions the session, which is not enough to act on.
	Proven bool `json:"-"`

	members []Member
}

// Member names one process exactly: a recycled pid has another start.
type Member struct {
	Pid        int32
	StartTicks uint64
}

// Members are the job's processes, its root first.
func (j Job) Members() []Member { return j.members }

type Session struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Name       string     `json:"name,omitempty"`
	Pid        int32      `json:"pid"`
	Cwd        string     `json:"cwd"`
	Tmux       string     `json:"tmux,omitempty"`
	Status     Status     `json:"status"`
	Started    time.Time  `json:"started"`
	LastActive *time.Time `json:"last_active"`
	CPU        float64    `json:"cpu_percent"`
	Private    uint64     `json:"private_bytes"`
	Processes  int        `json:"processes"`
	Ports      []uint32   `json:"ports"`
	Jobs       []Job      `json:"jobs"`
	LaunchedBy string     `json:"launched_by,omitempty"`
	DamiRun    string     `json:"dami_run,omitempty"`
	// Unused: idle past the limit with nothing running. Why says what decided.
	Unused bool `json:"unused"`
	// Unsure: nothing shows it is in use, but nothing proves it is not.
	Unsure bool   `json:"unsure"`
	Why    string `json:"why"`

	members []int32
	// extra: a further thread of an app-server that already has a session.
	extra bool
	// doubt is why this session may own work that was credited elsewhere.
	doubt string
	env   EnvIDs
}

// Members are the session's processes, its own first.
func (s Session) Members() []int32 { return s.members }

// UsingResult holds which processes use each directory, and how many processes
// could not be checked across the scan.
type UsingResult struct {
	ByDir map[string][]string
	// HiddenOur counts processes of the current user whose cwd, exe, cmdline
	// or open files could not be read.
	HiddenOur int
	// HiddenOther counts processes of other users that could not be read.
	HiddenOther int
}

// Use is what one process has used, and whose it is. Each process is in a
// report once.
type Use struct {
	Member
	Started time.Time
	Ticks   uint64 // CPU time since its start, in hundredths of a second
	Private uint64
	Command string
	Cwd     string // of its session; empty when it belongs to none
	Job     int32  // the first process of its job, 0 for none
}

type Other struct {
	Pid     int32   `json:"pid"`
	Program string  `json:"program"`
	CPU     float64 `json:"cpu_percent"`
}

type Report struct {
	Time time.Time `json:"time"`
	Uses []Use     `json:"-"`
	// Other is the busiest process that is no agent's, nil when none is busy.
	Other    *Other    `json:"busiest_other,omitempty"`
	Sessions []Session `json:"sessions"`
	Runs     []Run     `json:"dami_runs"`
}

// Input is everything Build needs; it touches nothing else.
type Input struct {
	Now    time.Time
	Self   int32
	Procs  map[int32]*Proc
	Claude []ClaudeRecord
	Runs   []Run
	// IdleLimit is how long a session must be quiet to count as unused.
	IdleLimit time.Duration
	// Hidden counts our own processes whose markers could not be read. Any of
	// them may belong to any session, so none can be called unused.
	Hidden int
}

// codexQuiet is how long a Codex rollout may go unwritten mid-turn.
const codexQuiet = time.Minute

// settle is how long after its agent a child may start and still be taken for
// plumbing. Anything later is work, even if it dropped its environment.
const settle = time.Minute

// newborn is how long a Claude process may lack its session record and still be
// taken for a fork rather than a session.
const newborn = 5 * time.Second

var uuid = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type link struct {
	s   *Session
	via string
}

type builder struct {
	in     Input
	recs   map[int32]ClaudeRecord
	roots  map[int32]*Session
	byID   map[string]*Session
	owners map[int32]link
	order  []*Session
	jobOf  map[int32]int32
}

func Build(in Input) Report {
	b := &builder{in: in, recs: map[int32]ClaudeRecord{}, roots: map[int32]*Session{},
		byID: map[string]*Session{}, owners: map[int32]link{}, jobOf: map[int32]int32{}}
	for _, r := range in.Claude {
		if p := in.Procs[r.Pid]; p != nil && r.ProcStart == utoa(p.StartTicks) {
			b.recs[r.Pid] = r
		}
	}
	pids := make([]int32, 0, len(in.Procs))
	for pid := range in.Procs {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	for _, pid := range pids {
		b.addRoot(in.Procs[pid])
	}
	// Threads are held by helper processes, so ids need the tree first.
	for _, pid := range pids {
		p := in.Procs[pid]
		if len(p.Threads) == 0 {
			continue
		}
		if s := b.ancestor(pid); s != nil && s.Agent == "codex" {
			b.addThreads(s, p.Threads)
		}
	}
	for _, pid := range pids {
		if l := b.owner(pid, 0); l.s != nil && pid != in.Self {
			l.s.members = append(l.s.members, pid)
		}
	}
	rep := Report{Time: in.Now, Sessions: []Session{}, Runs: b.runs()}
	for _, s := range b.order {
		if len(s.members) > 0 || s.extra {
			b.finish(s)
		}
	}
	b.verdicts()
	for _, pid := range pids {
		p := in.Procs[pid]
		u := Use{Member: Member{pid, p.StartTicks}, Started: p.Started, Ticks: p.Ticks, Private: p.Private, Command: command(p), Job: b.jobOf[pid]}
		if s := b.owners[pid].s; s != nil {
			u.Cwd = s.Cwd
		} else if pid != in.Self && p.CPU > 0 && (rep.Other == nil || p.CPU > rep.Other.CPU) {
			rep.Other = &Other{pid, label.From(u.Command), p.CPU}
		}
		rep.Uses = append(rep.Uses, u)
	}
	for _, s := range b.order {
		if len(s.members) > 0 || s.extra {
			rep.Sessions = append(rep.Sessions, *s)
		}
	}
	slices.SortStableFunc(rep.Sessions, func(x, y Session) int {
		return cmp.Or(cmp.Compare(y.CPU, x.CPU), cmp.Compare(x.Pid, y.Pid))
	})
	return rep
}

func (b *builder) addRoot(p *Proc) {
	kind := Kind(p)
	if kind == "" {
		return
	}
	rec, known := b.recs[p.Pid]
	if parent := b.parent(p); !known && parent != nil && Kind(parent) == kind && !b.isServer(parent) && (!isExec(p) || isExec(parent)) {
		return // a wrapper or helper of the same agent, not a session of its own
	}
	if kind == "claude" && !known && !b.isServer(p) && b.in.Now.Sub(p.Started) < newborn {
		return // a fork of Claude about to become the command it runs
	}
	s := &Session{Agent: kind, Pid: p.Pid, Cwd: p.Cwd, Started: p.Started, Status: Unknown, env: p.Env}
	if known {
		s.ID, s.Name, s.Tmux, s.Status = rec.SessionID, rec.Name, rec.Tmux, Status(rec.Status)
		s.Cwd = cmp.Or(rec.Cwd, s.Cwd)
		if ms := max(rec.UpdatedAt, rec.PromptedAt); ms > 0 {
			t := time.UnixMilli(ms)
			s.LastActive = &t
		}
		b.byID[s.ID] = s
	}
	// Over the record: its quiet says nothing of the sessions it hosts.
	if b.isServer(p) {
		s.Status = Server
	}
	b.roots[p.Pid] = s
	b.order = append(b.order, s)
}

func (b *builder) isServer(p *Proc) bool {
	// Anywhere in the arguments: a script path or a flag may come first.
	return Kind(p) == "claude" && slices.Contains(p.Args[min(1, len(p.Args)):], "remote-control")
}

// isExec is a headless Codex run, a session of its own even right below one.
func isExec(p *Proc) bool { return Kind(p) == "codex" && slices.Contains(p.Args, "exec") }

func (b *builder) addThreads(s *Session, threads []Thread) {
	for _, t := range threads {
		if b.byID[t.ID] != nil {
			continue
		}
		to := s
		if s.ID != "" {
			to = &Session{Agent: s.Agent, Pid: s.Pid, Cwd: s.Cwd, Started: s.Started, env: s.env, extra: true}
			b.order = append(b.order, to)
		}
		b.byID[t.ID] = to
		to.ID, to.LastActive, to.Status = t.ID, &t.LastActive, Unknown
		// A quiet rollout is no proof of idleness: the turn may be waiting for
		// an approval or a slow command, so it never becomes Idle.
		if b.in.Now.Sub(t.LastActive) < codexQuiet {
			to.Status = Busy
		}
	}
}

// parent is p's live parent; one that started later is a recycled pid.
func (b *builder) parent(p *Proc) *Proc {
	q := b.in.Procs[p.PPid]
	if q == nil || q.Pid == p.Pid || q.StartTicks > p.StartTicks {
		return nil
	}
	return q
}

func (b *builder) ancestor(pid int32) *Session {
	for p, n := b.in.Procs[pid], 0; p != nil && n < 64; p, n = b.parent(p), n+1 {
		if s := b.roots[p.Pid]; s != nil {
			return s
		}
	}
	return nil
}

// owner ties a process to a session. The process tree is proof and wins; then
// the id its launcher put in the environment; then a full session id in the
// command line, which is how a job handed to systemd still names its session.
func (b *builder) owner(pid int32, depth int) link {
	if l, ok := b.owners[pid]; ok {
		return l
	}
	p := b.in.Procs[pid]
	if s := b.roots[pid]; s != nil {
		l := link{s, "tree"}
		b.owners[pid] = l
		return l
	}
	var l link
	if q := b.parent(p); q != nil && depth < 64 {
		l = b.owner(q.Pid, depth+1)
	}
	switch {
	case l.via == "tree":
		// One app-server runs several threads; the marker says which.
		if t := b.byID[p.Env.Codex]; t != nil && t.Pid == l.s.Pid && t.Agent == "codex" {
			l.s = t
		}
	case p.Env.any():
		// Beyond the tree a process's own marker beats what its parent (a tmux
		// server, say) inherited from whoever happened to start it.
		l = link{b.byEnv(p), "env"}
	}
	if l.s == nil {
		for _, arg := range p.Args {
			if !strings.Contains(arg, "-") {
				continue
			}
			for _, id := range uuid.FindAllString(arg, -1) {
				// A shell or tmux that started the agent names it too, but hosts it.
				if s := b.byID[id]; s != nil && s.Status != Ended && !b.above(pid, s.Pid) {
					l = link{s, "cmdline"}
					break
				}
			}
			if l.s != nil {
				break
			}
		}
	}
	b.owners[pid] = l
	return l
}

// byEnv picks the session a detached process belongs to. With both agents'
// markers the inner agent is the one the other launched; when that cannot be
// told, one gets the job and the other is put in doubt.
func (b *builder) byEnv(p *Proc) *Session {
	live := func(id string) *Session {
		if s := b.byID[id]; id != "" && s != nil && s.Status != Ended {
			return s
		}
		return nil
	}
	cl, cx := live(p.Env.Claude), live(p.Env.Codex)
	switch {
	case cl != nil && cx != nil:
		if cl.env.Codex == cx.ID {
			return cl
		}
		if cx.env.Claude == cl.ID {
			return cx
		}
		cx.doubt = "a job credited to session " + cl.ID + " may be its own"
		return cl
	case cl != nil:
		return cl
	case cx != nil:
		return cx
	}
	id, agent := p.Env.Claude, "claude"
	if id == "" {
		id, agent = p.Env.Codex, "codex"
	}
	s := b.byID[id]
	if s == nil {
		s = &Session{ID: id, Agent: agent, Status: Ended, Cwd: p.Cwd, Started: p.Started, Pid: p.Pid}
		b.byID[id] = s
		b.order = append(b.order, s)
	}
	return s
}

// above reports whether pid is an ancestor of the process below.
func (b *builder) above(pid, below int32) bool {
	for p, n := b.in.Procs[below], 0; p != nil && n < 64; p, n = b.parent(p), n+1 {
		if p.Pid == pid {
			return true
		}
	}
	return false
}

// isWork tells a tool call's process from the agent and its own plumbing. When
// in doubt it is work, because work is what keeps a session from being unused.
func (b *builder) isWork(s *Session, p *Proc) bool {
	if b.owners[p.Pid].via != "tree" {
		return true
	}
	if b.roots[p.Pid] != nil || Kind(p) == s.Agent {
		return false
	}
	// CLAUDE_PID alone marks a tool call: the session id changes with /clear, and
	// a helper can inherit the pid of an outer session, but not this one's.
	if p.Env.ClaudePid == s.Pid || p.Env.CodexTool && p.Env.Codex == s.ID {
		return true
	}
	// A thread may be known to the child before its rollout is visible. An
	// inherited outer thread marker does not identify this session's work.
	if s.Agent == "codex" && s.ID == "" && p.Env.CodexTool && p.Env.Codex != "" && p.Env.Codex != s.env.Codex {
		return true
	}
	// A helper is a direct child of the agent, or a process below one started
	// within settle of it. MCP servers may restart much later as direct children.
	child := p
	for n := 0; child != nil && child.PPid != s.Pid && n < 64; n++ {
		child = b.parent(child)
	}
	if child == nil || b.parent(child) == nil {
		return true
	}
	// Claude names a session to every helper it starts, so a child without any
	// is something else.
	if s.Agent == "claude" && child.Env.Claude == "" {
		return true
	}
	if s.Agent == "codex" && child.Started.Sub(b.in.Procs[s.Pid].Started) > settle {
		return true
	}
	return p.Pid != child.Pid && p.Started.Sub(child.Started) > settle
}

func (b *builder) finish(s *Session) {
	jobs := map[int32]*Job{}
	var top []int32
	jobOf := map[int32]int32{}
	slices.SortFunc(s.members, func(x, y int32) int {
		return cmp.Or(cmp.Compare(b.in.Procs[x].StartTicks, b.in.Procs[y].StartTicks), cmp.Compare(x, y))
	})
	s.Ports, s.Jobs = []uint32{}, []Job{}
	for _, pid := range s.members {
		p := b.in.Procs[pid]
		s.CPU += p.CPU
		s.Private += p.Private
		s.Processes++
		s.Ports = union(s.Ports, p.Ports)
		root := int32(0)
		if q := b.parent(p); q != nil {
			root = jobOf[q.Pid]
		}
		if root == 0 && b.isWork(s, p) {
			root = pid
			jobs[pid] = &Job{Pid: pid, Command: command(p), Started: p.Started, Via: b.owners[pid].via, Proven: true, Ports: []uint32{}}
			top = append(top, pid)
		}
		if root != 0 {
			jobOf[pid], b.jobOf[pid] = root, root
			j := jobs[root]
			j.Proven = j.Proven && b.owners[pid].via != "cmdline"
			j.CPU += p.CPU
			j.Private += p.Private
			j.Processes++
			j.members = append(j.members, Member{pid, p.StartTicks})
			j.Ports = union(j.Ports, p.Ports)
		}
	}
	for _, pid := range top {
		s.Jobs = append(s.Jobs, *jobs[pid])
	}
}

// verdicts come last, since launching a session that is still in use counts
// as being in use.
func (b *builder) verdicts() {
	for _, s := range b.order {
		if s.Status == Ended || s.Agent == "" {
			continue
		}
		if p := b.in.Procs[s.Pid]; p != nil && !s.extra {
			if q := b.parent(p); q != nil {
				if l := b.owner(q.Pid, 0); l.s != nil && l.s.Status != Server {
					s.LaunchedBy = l.s.ID
				}
			}
		}
		for _, id := range []string{s.env.Claude, s.env.Codex} {
			if s.LaunchedBy == "" && id != s.ID {
				s.LaunchedBy = id
			}
		}
	}
	for _, s := range b.order {
		s.Unused, s.Why = b.verdict(s)
		s.Unsure = !s.Unused && s.Why != "" && s.Status == Unknown && len(s.Jobs) == 0 && s.doubt == "" && b.in.Hidden == 0
	}
	for changed := true; changed; {
		changed = false
		for _, s := range b.order {
			by := b.byID[s.LaunchedBy]
			if s.LaunchedBy != "" && by != nil && by != s && (by.Unused || by.Unsure) && !s.Unused {
				by.Unused, by.Unsure, by.Why, changed = false, false, "session "+cmp.Or(s.ID, utoa(uint64(s.Pid)))+" it launched is still in use", true
			}
		}
	}
}

func (b *builder) verdict(s *Session) (bool, string) {
	quiet := time.Duration(0)
	if s.LastActive != nil {
		quiet = b.in.Now.Sub(*s.LastActive)
	}
	switch {
	case s.Status == Server:
		return false, "hosts other sessions"
	case s.Status == Ended:
		return false, "its agent has ended but its jobs are still running"
	case len(s.Jobs) > 0:
		return false, plural(len(s.Jobs), "job") + " running"
	case s.Status == Busy:
		return false, "working now"
	case s.Status == Waiting:
		return false, "waiting for your answer"
	case s.Status == Shell:
		return false, "a background command is running"
	case s.doubt != "":
		return false, s.doubt
	case b.in.Hidden > 0:
		return false, plural(b.in.Hidden, "process") + " could not be read, so nothing can be called unused"
	case s.Agent == "codex" && s.LastActive != nil:
		return false, "quiet for " + Age(quiet) + ", may be waiting for you"
	case s.Status != Idle || s.LastActive == nil:
		return false, "status unknown, check before archiving"
	case quiet < b.in.IdleLimit:
		return false, "idle for " + Age(quiet)
	}
	return true, "idle for " + Age(quiet) + ", nothing running"
}

// runs marks hub entries whose process is gone and ties live ones to sessions.
func (b *builder) runs() []Run {
	out := []Run{}
	for _, r := range b.in.Runs {
		if r.Status != "running" {
			continue
		}
		p := b.in.Procs[r.Pid]
		// A process much younger than the run is a recycled pid.
		r.Dead = p == nil || p.Started.Sub(time.UnixMilli(r.Started)) > settle
		if !r.Dead {
			for pid, s := range b.roots {
				for q, n := b.in.Procs[pid], 0; q != nil && n < 64; q, n = b.parent(q), n+1 {
					if q.Pid == r.Pid {
						s.DamiRun = r.Hub + "/" + r.ID
						break
					}
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// Kind names the agent a process is, or "". An agent on a JS runtime is known
// by the script it runs, never by a mention elsewhere in its arguments.
func Kind(p *Proc) string {
	if strings.Contains(p.Exe, "/claude/versions/") {
		return "claude"
	}
	if a := agentkind.Name(p.Comm); a != "" {
		return a
	}
	switch filepath.Base(p.Exe) {
	case "node", "bun", "deno":
	default:
		return ""
	}
	for _, a := range p.Args[min(1, len(p.Args)):] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		return agentkind.Script(a)
	}
	return ""
}

func command(p *Proc) string {
	var b strings.Builder
	first := true
	for _, arg := range p.Args {
		for i := 0; i < len(arg); {
			for i < len(arg) {
				r, w := utf8.DecodeRuneInString(arg[i:])
				if !unicode.IsSpace(r) {
					break
				}
				i += w
			}
			if i >= len(arg) {
				break
			}
			start := i
			for i < len(arg) {
				r, w := utf8.DecodeRuneInString(arg[i:])
				if unicode.IsSpace(r) {
					break
				}
				i += w
			}
			if !first {
				b.WriteByte(' ')
			}
			first = false
			b.WriteString(arg[start:i])
		}
	}
	if b.Len() == 0 {
		return p.Comm
	}
	return b.String()
}

func hasUUID(args []string) bool {
	for _, arg := range args {
		if strings.Contains(arg, "-") && uuid.MatchString(arg) {
			return true
		}
	}
	return false
}

func union(a, b []uint32) []uint32 {
	for _, x := range b {
		if !slices.Contains(a, x) {
			a = append(a, x)
		}
	}
	slices.Sort(a)
	return a
}
