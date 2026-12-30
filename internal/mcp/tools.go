package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/render"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func object(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func integer(desc string, min, max int) map[string]any {
	return map[string]any{"type": "integer", "description": desc, "minimum": min, "maximum": max}
}

var targetProps = map[string]any{
	"pid":  integer("any pid in the group (give pid or port, not both)", 1, 1<<31-1),
	"port": integer("a TCP port the group listens on (give pid or port, not both)", 1, 65535),
}

func with(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// toolList is in a fixed order so clients can cache it.
func toolList() []tool {
	return []tool{
		{Name: "ps", Title: "List dev process groups",
			Description: "List the dev process groups on this machine (servers, watchers, build tools), one entry per group with its " +
				"owner worktree and branch, launching agent and session, state (active, detached, orphaned, stale), reasons, ports, " +
				"private RAM and member processes. Call this first when you need to know what is running, what holds RAM, or what " +
				"is left over before cleaning up. Read-only.",
			InputSchema: object(map[string]any{"all": boolean("also include active groups that hold no port (agent plumbing); default false")})},
		{Name: "port", Title: "Who holds a port",
			Description: "Show the dev process group listening on a TCP port, in full. Call this when a port is taken (EADDRINUSE) " +
				"and you need to know whose server it is before deciding anything. Fails when nothing, or only a non-dev process, " +
				"listens there. Read-only.",
			InputSchema: object(map[string]any{"port": integer("the TCP port", 1, 65535)}, "port")},
		{Name: "du", Title: "Disk per worktree",
			Description: "Measure disk use per git project and worktree (node_modules, build caches, .git, the rest), counting " +
				"hardlinks once; 'unique' bytes are what deleting a worktree would free. Call this when asked what worktrees cost " +
				"on disk. Read-only, but can take minutes on a large project.",
			InputSchema: object(map[string]any{"paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "directories to measure; each resolves to its project and all its worktrees. Default: the server's working directory"}})},
		{Name: "agents", Title: "What every agent is running",
			Description: "Every live coding-agent session on this machine with its jobs, CPU, memory and ports, dami hub runs, and which sessions are unused. Read-only. Linux only.",
			InputSchema: object(map[string]any{})},
		{Name: "advise", Title: "Is there room to work",
			Description: "Why is the machine slow, and is there room to start another agent (room.ok)? Names the job behind a shortage and what the owner could do. Changes nothing. Linux only.",
			InputSchema: object(map[string]any{})},
		{Name: "budget", Title: "How much you may use",
			Description: "How many cores and how much memory you may use right now, which jobs hold the rest, and who waits. Call before " +
				"heavy or long work, then start it with the shell command `hobb run --mem <size> --cpus <n> -- <command>`, which waits its " +
				"turn and keeps that much for it. If hobb cannot set the limits, `hobb run` warns and runs the command uncapped. For a job " +
				"that must not run uncapped, add `--require-limits`: it refuses before starting with exit 69, a setup failure and not a " +
				"busy machine. Do not silently retry a job that ran uncapped or failed to set limits; opt in with `--require-limits` when " +
				"retrying it. Looking reserves nothing. Linux only.",
			InputSchema: object(map[string]any{})},
		{Name: "health", Title: "Machine health",
			Description: "Disk, memory, pressure and failed services right now, each with a level: ok, warning or critical. Read-only. Linux only.",
			InputSchema: object(map[string]any{})},
		{Name: "sessions", Title: "Agent sessions",
			Description: "List the agent sessions hobb's hooks recorded, whether each is live, ended or its agent is gone, and " +
				"the live groups each one launched. Call this to find out which session started a process. Read-only.",
			InputSchema: object(map[string]any{})},
		{Name: "ask", Title: "Ask before killing",
			Description: "Open an inquiry on a group you want to stop but did not start: it records the question and returns who to " +
				"ask (session, worktree) and a ready-to-send message with the exact answer command. Optionally waits up to 50 " +
				"seconds for an answer. Call this before kill_plan on any group that is not yours. Status 'open' means nobody " +
				"answered yet, and that is NOT consent: leave the process alone or ask again later.",
			InputSchema: object(with(targetProps, map[string]any{
				"note":         str("what you intend to do with the process, shown to whoever answers"),
				"from":         str("who is asking; default: your agent session as hobb detects it"),
				"wait_seconds": integer("how long to wait for an answer, 0 to 50; default 0 (return at once)", 0, 50),
			}))},
		{Name: "answer", Title: "Answer an inquiry",
			Description: "Answer an inquiry another agent opened about a group you may be using: 'keep' blocks bulk kills of it " +
				"(4h unless 'for' says otherwise), 'release' says you are done with it so it may be killed. Call this when your " +
				"inbox or a message shows a question addressed to you. You cannot answer your own inquiry.",
			InputSchema: object(map[string]any{
				"id":      str("the inquiry id (or a unique prefix)"),
				"verdict": map[string]any{"type": "string", "enum": []string{"keep", "release"}, "description": "keep or release"},
				"by":      str("who is answering; default: your agent session"),
				"for":     str("how long a keep lasts, as a Go duration such as 30m or 2h; default 4h"),
				"note":    str("why"),
			}, "id", "verdict")},
		{Name: "inbox", Title: "Questions for you",
			Description: "List open inquiries addressed to you: by default to the server's working-directory worktree and your " +
				"detected session. Call this at the start of work or when told someone asked about your processes, then reply " +
				"with answer. Read-only.",
			InputSchema: object(map[string]any{
				"worktree": str("inquiries addressed to this worktree path (default: the server's working directory)"),
				"session":  str("inquiries addressed to this agent session id or prefix"),
				"all":      boolean("every open inquiry, whoever it is addressed to"),
			})},
		{Name: "claim", Title: "Keep a group",
			Description: "Say you are still using a group nobody asked about, so bulk kills skip it and a kill by pid or port " +
				"refuses it. Lasts 4h unless 'for' says otherwise and dies with the process. Call this when you start a server " +
				"you will keep using across turns.",
			InputSchema: object(with(targetProps, map[string]any{
				"by":   str("who claims it; default: your agent session"),
				"for":  str("how long the claim lasts, as a Go duration such as 30m or 2h; default 4h"),
				"note": str("why"),
			}))},
		{Name: "kill_plan", Title: "Plan a kill (step 1 of 2)",
			Description: "Plan killing whole process groups and get a token for kill_confirm. Nothing is killed by this call. " +
				"Give exactly one target: pid, port, orphaned, stale, or session. Every safety rule of `hobb kill --yes` " +
				"applies: groups in this server's own worktree, unattributed groups and groups containing hobb or its " +
				"ancestors are blocked; kept groups are blocked for bulk targets and refuse a kill by pid or port; a bulk " +
				"target (orphaned, stale) needs older_than of at least 10m unless every killable group was released by someone " +
				"else; a release given by your own session is ignored. Read the plan before confirming. No token is issued " +
				"when nothing is killable or the plan is refused. The token is valid for 2 minutes and one kill_confirm.",
			InputSchema: object(with(targetProps, map[string]any{
				"orphaned":   boolean("every orphaned group"),
				"stale":      boolean("every group in a merged worktree (only orphaned ones are killable)"),
				"session":    str("every group the agent session with this id (or unique prefix) launched"),
				"older_than": str("only groups older than this Go duration, such as 30m; also the bulk age gate"),
			}))},
		{Name: "kill_confirm", Title: "Carry out a kill (step 2 of 2)",
			Description: "Carry out a plan from kill_plan. It re-reads the processes and re-plans with the same target; it kills " +
				"only if exactly the same processes (pid and creation time) would be killed, otherwise it kills nothing and " +
				"returns the new plan so you can review it and call kill_plan again. Kills are logged like CLI kills. A token " +
				"works once and expires 2 minutes after kill_plan issued it.",
			InputSchema: object(map[string]any{"token": str("the token kill_plan returned")}, "token")},
	}
}

// decodeArgs is strict: an unknown or mistyped argument is reported rather
// than ignored, because a silently dropped target could widen a kill.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", errArgs, err)
	}
	return nil
}

func (s *Server) call(name string, args json.RawMessage) toolResult {
	handlers := map[string]func(json.RawMessage) toolResult{
		"ps": s.ps, "port": s.port, "du": s.du, "sessions": s.sessions, "agents": s.agents, "health": s.health, "advise": s.advise, "budget": s.budget, "ask": s.ask, "answer": s.answer,
		"inbox": s.inbox, "claim": s.claim, "kill_plan": s.killPlan, "kill_confirm": s.killConfirm,
	}
	h, found := handlers[name]
	if !found {
		return fail(fmt.Sprintf("unknown tool %q; call tools/list for the tools hobb offers", name))
	}
	return h(args)
}

// world is one snapshot grouped with everything on disk.
type world struct {
	snap     engine.Snapshot
	sessions []session.Session
	res      engine.Result
}

func (s *Server) world() (world, error) {
	return s.worldFiltered(nil)
}

func (s *Server) worldFiltered(port *uint32) (world, error) {
	sessions := app.LoadSessions(s.d.Warn)
	snap, err := s.d.Snapshot()
	if err != nil {
		return world{}, fmt.Errorf("cannot read the process table: %w", err)
	}
	if port != nil {
		return world{snap, sessions, app.BuildForPort(snap, s.d.Git, sessions, s.d.Now(), s.d.Warn, *port)}, nil
	}
	return world{snap, sessions, app.Build(snap, s.d.Git, sessions, s.d.Now(), s.d.Warn)}, nil
}

func (s *Server) ps(raw json.RawMessage) toolResult {
	var a struct {
		All bool `json:"all"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	w, err := s.world()
	if err != nil {
		return fail(err.Error())
	}
	var buf bytes.Buffer
	if err := render.JSON(&buf, engine.Visible(w.res.Groups, a.All)); err != nil {
		return fail(err.Error())
	}
	return ok(buf.String())
}

func (s *Server) port(raw json.RawMessage) toolResult {
	var a struct {
		Port int `json:"port"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	if a.Port < 1 || a.Port > 65535 {
		return fail(fmt.Sprintf("port must be 1 to 65535, not %d", a.Port))
	}
	portNumber := uint32(a.Port)
	w, err := s.worldFiltered(&portNumber)
	if err != nil {
		return fail(err.Error())
	}
	g, found, msg := app.PortHolder(w.res.Groups, w.snap, uint32(a.Port))
	if !found {
		return fail(msg)
	}
	return result(g, true)
}

func result(v any, escapeHTML bool) toolResult {
	text, err := encode(v, escapeHTML)
	if err != nil {
		return fail(err.Error())
	}
	return ok(text)
}

func (s *Server) du(raw json.RawMessage) toolResult {
	var a struct {
		Paths []string `json:"paths"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	rep, err := s.d.Du(a.Paths, s.d.Warn)
	if err != nil {
		return fail(err.Error())
	}
	var buf bytes.Buffer
	if err := disk.JSON(&buf, rep); err != nil {
		return fail(err.Error())
	}
	return ok(buf.String())
}

// agentIdle matches the CLI's default for `hobb agents --idle`.
const agentIdle = 3 * time.Hour

func (s *Server) readActivity(sample, idle time.Duration) (activity.Report, error) {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	return s.d.Activity.Take(sample, idle, s.d.Warn)
}

func (s *Server) agents(raw json.RawMessage) toolResult {
	var a struct{}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	r, err := s.readActivity(200*time.Millisecond, agentIdle)
	if err != nil {
		return fail(err.Error())
	}
	return result(r, false)
}

func (s *Server) advise(raw json.RawMessage) toolResult {
	var args struct{}
	if err := decodeArgs(raw, &args); err != nil {
		return fail(err.Error())
	}
	// Same windows as govern.Now, but through this server's sampler so
	// repeated agents and advise calls reuse the previous look.
	r, err := s.readActivity(govern.Look, 3*time.Hour)
	if err != nil {
		return fail(err.Error())
	}
	a, err := govern.From(r, s.d.Warn)
	if err != nil {
		return fail(err.Error())
	}
	return result(a, false)
}

func (s *Server) budget(raw json.RawMessage) toolResult {
	var a struct{}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	b, err := scope.New().Budget(scope.Look)
	if err != nil {
		return fail(err.Error())
	}
	return result(b, false)
}

func (s *Server) health(raw json.RawMessage) toolResult {
	var a struct{}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	return result(health.Read(&health.Tracker{}, s.d.Warn).Readings, false)
}

func (s *Server) sessions(raw json.RawMessage) toolResult {
	var a struct{}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	w, err := s.world()
	if err != nil {
		return fail(err.Error())
	}
	return result(app.SessionViews(w.sessions, w.res.Groups, w.snap), true)
}

// targetSpec turns pid/port arguments into the CLI's `<pid|:port>` form so
// app.ResolveGroup does the lookup for both front ends.
func targetSpec(pid, port int) (string, error) {
	switch {
	case pid != 0 && port != 0:
		return "", errors.New("give pid or port, not both")
	case pid > 0:
		return strconv.Itoa(pid), nil
	case port > 0:
		return ":" + strconv.Itoa(port), nil
	}
	return "", errors.New("give a positive pid or port")
}

func duration(name, v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a Go duration such as 30m or 2h", name, v)
	}
	if d < 0 {
		return 0, fmt.Errorf("%s must not be negative", name)
	}
	return d, nil
}

// MaxAskWait caps ask's wait: an agent's tool call should not hang, and a
// longer wait is better spent asking again.
const MaxAskWait = 50 * time.Second

// askReply is AskResult plus a status an agent cannot misread.
type askReply struct {
	Status string `json:"status"`
	Advice string `json:"advice"`
	app.AskResult
}

func (s *Server) ask(raw json.RawMessage) toolResult {
	var a struct {
		Pid         int    `json:"pid"`
		Port        int    `json:"port"`
		Note        string `json:"note"`
		From        string `json:"from"`
		WaitSeconds int    `json:"wait_seconds"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	spec, err := targetSpec(a.Pid, a.Port)
	if err != nil {
		return fail(err.Error())
	}
	if a.WaitSeconds < 0 {
		return fail("wait_seconds must not be negative")
	}
	wait := min(time.Duration(a.WaitSeconds)*time.Second, MaxAskWait)
	path, err := inquiry.Path()
	if err != nil {
		return fail(err.Error())
	}
	w, err := s.world()
	if err != nil {
		return fail(err.Error())
	}
	g, err := app.ResolveGroup(w.res.Groups, spec)
	if err != nil {
		return fail(err.Error())
	}
	me, mySession := app.WhoAmI(w.snap, w.sessions)
	if a.From != "" {
		me = a.From
		if found, err := session.Find(w.sessions, a.From); err == nil {
			mySession = found.ID
		}
	}
	now := s.d.Now()
	q, created, err := inquiry.Open(path, inquiry.Request{Group: g, From: me, FromSession: mySession, Note: a.Note}, now)
	if err != nil {
		return fail(err.Error())
	}
	out := askReply{Status: "open", AskResult: app.AskResult{Asked: inquiry.NewAsked(q, created, now)}}
	if wait > 0 {
		answered, err := inquiry.Wait(path, q.ID, wait, inquiry.Clock{Now: s.d.Now, Sleep: s.d.Sleep})
		switch {
		case errors.Is(err, inquiry.ErrTimeout):
			out.TimedOut = true
		case err != nil:
			return fail(err.Error())
		default:
			out.Answer = answered.Answer
			out.Status = "answered"
		}
	}
	switch {
	case out.Status == "answered" && out.Answer.Verdict == model.Release:
		out.Advice = "released: you may plan the kill (kill_plan)"
	case out.Status == "answered":
		out.Advice = "kept: leave the process alone"
	default:
		out.Advice = "still open, which is not consent: send the message to the recipient, then leave the process alone " +
			"until it is answered (call ask again with wait_seconds to check)"
	}
	return result(out, false)
}

func (s *Server) answer(raw json.RawMessage) toolResult {
	var a struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
		By      string `json:"by"`
		For     string `json:"for"`
		Note    string `json:"note"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	if a.ID == "" || (a.Verdict != string(model.Keep) && a.Verdict != string(model.Release)) {
		return fail("answer needs an id and a verdict of keep or release")
	}
	keepFor, err := duration("for", a.For)
	if err != nil {
		return fail(err.Error())
	}
	path, err := inquiry.Path()
	if err != nil {
		return fail(err.Error())
	}
	// The session is detected even when 'by' names someone, because it is
	// what stops an agent answering its own question.
	snap, err := s.d.Snapshot()
	if err != nil {
		return fail(err.Error())
	}
	who, mySession := app.WhoAmI(snap, app.LoadSessions(s.d.Warn))
	if a.By != "" {
		who = a.By
	}
	q, err := inquiry.Reply(path, a.ID, model.Verdict(a.Verdict), who, mySession, keepFor, a.Note, s.d.Now())
	if err != nil {
		return fail(err.Error())
	}
	return result(q, false)
}

func (s *Server) inbox(raw json.RawMessage) toolResult {
	var a struct {
		Worktree string `json:"worktree"`
		Session  string `json:"session"`
		All      bool   `json:"all"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	path, err := inquiry.Path()
	if err != nil {
		return fail(err.Error())
	}
	f, err := app.InboxFilter(s.d.Git, a.Worktree, a.Session, a.All, s.d.Getwd)
	if errors.Is(err, app.ErrNoWorktree) {
		return fail("the server's working directory is not in a git worktree; pass worktree, session or all")
	}
	if err != nil {
		return fail(err.Error())
	}
	st, warnings, err := inquiry.Load(path)
	for _, w := range warnings {
		s.d.Warn("inquiries: " + w)
	}
	if err != nil {
		return fail(err.Error())
	}
	snap, err := s.d.Snapshot()
	if err != nil {
		return fail(err.Error())
	}
	return result(app.Inbox(st, f, a.Session != "", snap, app.LoadSessions(s.d.Warn)), false)
}

type claimReply struct {
	Root    int32           `json:"root"`
	Command string          `json:"command"`
	Claim   inquiry.Verdict `json:"claim"`
}

func (s *Server) claim(raw json.RawMessage) toolResult {
	var a struct {
		Pid  int    `json:"pid"`
		Port int    `json:"port"`
		By   string `json:"by"`
		For  string `json:"for"`
		Note string `json:"note"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return fail(err.Error())
	}
	spec, err := targetSpec(a.Pid, a.Port)
	if err != nil {
		return fail(err.Error())
	}
	keepFor, err := duration("for", a.For)
	if err != nil {
		return fail(err.Error())
	}
	path, err := inquiry.Path()
	if err != nil {
		return fail(err.Error())
	}
	w, err := s.world()
	if err != nil {
		return fail(err.Error())
	}
	g, err := app.ResolveGroup(w.res.Groups, spec)
	if err != nil {
		return fail(err.Error())
	}
	who, mySession := app.WhoAmI(w.snap, w.sessions)
	if a.By != "" {
		who = a.By
	}
	got, err := inquiry.Put(path, g, model.Keep, who, mySession, keepFor, a.Note, s.d.Now())
	if err != nil {
		return fail(err.Error())
	}
	return result(claimReply{Root: g.Root, Command: strings.Join(strings.Fields(g.Command), " "), Claim: got}, false)
}
