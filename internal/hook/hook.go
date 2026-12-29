// Package hook handles one Claude Code hook event: it records sessions and
// the process groups they launch, and ends a session's groups with it.
package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/oom"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// Input is the part of the hook's stdin JSON hobb uses.
type Input struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Event     string `json:"hook_event_name"`
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
	// Reason is why a session ended (SessionEnd).
	Reason string `json:"reason"`
	// Source is why a session started (SessionStart).
	Source string `json:"source"`
	// PermissionMode says how the session treats a command no rule covers.
	// Not every event carries it.
	PermissionMode string `json:"permission_mode"`
	// ToolInput is the call's arguments, kept raw so that they can be handed
	// back whole.
	ToolInput json.RawMessage `json:"tool_input"`
	// ToolResponse is what a call printed (PostToolUse); Error is what a
	// failed one did (PostToolUseFailure).
	ToolResponse json.RawMessage `json:"tool_response"`
	Error        string          `json:"error"`
}

// handoverReasons are SessionEnd reasons after which the same agent process
// carries on under a new session id, so its servers are still in use.
var handoverReasons = []string{"clear", "resume"}

// Deps is the outside world, so every event can be tested with fakes.
type Deps struct {
	Now      func() time.Time
	Snapshot func() (engine.Snapshot, error)
	// Fresh reports whether any process other than the hook and its ancestors
	// below the agent may have started since (Unix ms). Nil takes the full
	// snapshot.
	Fresh func(since int64, agentPid int32, agentCreated int64) (bool, error)
	Git   engine.Git
	// Path is sessions.jsonl.
	Path string
	// EndKill kills what is left of a session's groups, non-interactively.
	EndKill func(id string) error
	// Warn receives problems that do not stop the event.
	Warn func(string)
	// InquiryPath is inquiries.jsonl; "" skips telling the agent about
	// open inquiries.
	InquiryPath string
	// Out is the hook's stdout, which Claude Code adds to the agent's
	// context for SessionStart and UserPromptSubmit.
	Out io.Writer
	// Enter lets the hook put heavy commands under limits, by running Exe in
	// front of them.
	Enter bool
	Exe   string
	// Allowed reports whether the permission rules of a session in cwd let
	// that line run without a question. Nil means they do not.
	Allowed func(cwd string) bool
	// Held reports whether a deny or ask rule, or a settings file that cannot
	// be read, stands against that line. Nil reads the user's own settings.
	Held func(cwd, line string) bool
	// NoticePath is notices.jsonl; "" delivers no notes.
	NoticePath string
	// Kills reads the kernel's memory kills from since on; nil explains none.
	Kills func(since time.Time) ([]oom.Kill, error)
	// ScopeOf is the session whose hobb scope holds pid; nil knows none.
	ScopeOf func(pid int32) (string, bool)
	// EnvSessions is the session ids in pid's own environment, nil when none
	// can be read.
	EnvSessions func(pid int32) []string
}

// Handle reads one hook object from r and acts on it. An error is for the
// caller to print; the hook still exits 0 so the agent is never blocked.
func Handle(r io.Reader, d Deps) error {
	var in Input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return fmt.Errorf("reading hook input: %w", err)
	}
	if in.SessionID == "" {
		return fmt.Errorf("hook input for %q has no session_id", in.Event)
	}
	switch in.Event {
	case "SessionStart":
		// Recording comes first: a failure telling the agent about
		// inquiries must not lose the session.
		return errors.Join(start(in, d), tell(in, d), introduce(in, d))
	case "UserPromptSubmit":
		// Notes go last: an error before them loses none.
		return errors.Join(tell(in, d), deliver(in, d))
	case "PreToolUse":
		if in.ToolName != "Bash" {
			return nil
		}
		// The mark comes first: it must be kept whatever the rewrite does.
		err := session.Append(d.Path, session.Event{Kind: session.Mark, Time: d.Now(), Session: in.SessionID, ToolUse: in.ToolUseID})
		return errors.Join(err, wrap(in, d))
	case "PostToolUse", "PostToolUseFailure":
		if in.ToolName != "Bash" {
			return nil
		}
		// The bookkeeping comes first, so that this call's own launches
		// count; what the agent is told does not depend on it.
		return errors.Join(post(in, d), after(in, d))
	case "SessionEnd":
		return end(in, d)
	}
	return nil
}

func start(in Input, d Deps) error {
	e := session.Event{Kind: session.Start, Time: d.Now(), Session: in.SessionID, Cwd: in.Cwd}
	var problems []error
	if o, err := d.Git.Owner(in.Cwd); err != nil {
		problems = append(problems, fmt.Errorf("worktree of %s: %w", in.Cwd, err))
	} else if o != nil {
		e.Worktree = o.Worktree
	}
	snap, snapErr := d.Snapshot()
	if snapErr != nil {
		problems = append(problems, fmt.Errorf("process snapshot: %w", snapErr))
	} else if p, agent, ok := engine.AgentAncestor(snap, snap.Self()); ok {
		e.Agent, e.AgentPid, e.AgentCreated = agent, p.Pid, p.Created
	} else {
		problems = append(problems, errors.New("no agent process above hobb; launches are matched by worktree only"))
	}
	// The start is recorded even without an agent: the worktree rule and the
	// end event still work.
	if err := session.Append(d.Path, e); err != nil {
		return errors.Join(append(problems, err)...)
	}
	if e.AgentPid != 0 {
		sessions, bad, err := session.Load(d.Path)
		warnAll(d, bad)
		if err != nil {
			problems = append(problems, fmt.Errorf("checking for a session to take over: %w", err))
		}
		for _, old := range session.Handoffs(sessions, e.Session, e.AgentPid, e.AgentCreated) {
			if err := session.Append(d.Path, session.Event{Kind: session.Adopt, Time: d.Now(), Session: e.Session, From: old.ID}); err != nil {
				problems = append(problems, err)
			}
		}
	}
	// Best effort: a compaction failure must not lose the session just recorded.
	_, _ = session.CompactIfDue(d.Path, d.Now())
	return errors.Join(problems...)
}

func post(in Input, d Deps) error {
	sessions, bad, err := session.Load(d.Path)
	if err != nil {
		return err
	}
	warnAll(d, bad)
	s, err := session.Find(sessions, in.SessionID)
	if err != nil || s.ID != in.SessionID {
		return fmt.Errorf("no SessionStart recorded for session %s; launch not recorded", in.SessionID)
	}
	markIdx, ok := s.MarkIndex(in.ToolUseID)
	if !ok {
		return fmt.Errorf("no PreToolUse recorded for session %s; launch not recorded", in.SessionID)
	}
	mark := s.Marks[markIdx]
	matched := (in.ToolUseID == "" && mark.ToolUse == "") || (in.ToolUseID != "" && mark.ToolUse == in.ToolUseID)
	firstCompletion := matched && mark.Done.IsZero()
	now := d.Now()
	var problems []error
	// Only close the mark on its first completion so a repeated PostToolUse stays idempotent.
	if firstCompletion {
		if err := session.Append(d.Path, session.Event{Kind: session.Done, Time: now, Session: s.ID, ToolUse: in.ToolUseID}); err != nil {
			problems = append(problems, err)
		}
	}
	since := mark.At.UnixMilli()
	// Most Bash calls start nothing that outlives them, so ask the cheap
	// process check first and take the full snapshot only when it sees one.
	if d.Fresh != nil {
		fresh, err := d.Fresh(since, s.AgentPid, s.AgentCreated)
		if err == nil && !fresh {
			return errors.Join(problems...)
		}
	}
	snap, err := d.Snapshot()
	if err != nil {
		return errors.Join(append(problems, fmt.Errorf("process snapshot: %w", err))...)
	}
	procs := snap.Processes()
	// Building groups costs a git call per dev process; most Bash calls
	// start nothing that outlives them, so skip it when nothing is new.
	fresh := false
	for _, p := range procs {
		if p.Created >= since {
			fresh = true
			break
		}
	}
	if !fresh {
		return errors.Join(problems...)
	}
	res := engine.Build(snap, d.Git, session.NewIndex(sessions))
	warnAll(d, res.Warnings)
	alive := map[int32]int64{}
	for _, p := range procs {
		alive[p.Pid] = p.Created
	}
	isAlive := func(pid int32, created int64) bool { c, ok := alive[pid]; return ok && c == created }
	agentAlive := s.AgentPid != 0 && isAlive(s.AgentPid, s.AgentCreated)
	for _, g := range res.Groups {
		if !Launched(g, s, since, agentAlive, procs) {
			continue
		}
		created := g.Members[0].Created
		proven := firstCompletion && in.ToolUseID != "" && created <= now.UnixMilli() && agentAlive && kill.Protected(procs, g.Root)[s.AgentPid] &&
			session.SoleCall(sessions, s.ID, markIdx, now, created, isAlive)
		err := session.Append(d.Path, session.Event{
			Kind: session.Launch, Time: now, Session: s.ID, Root: g.Root, RootCreated: created, Proven: proven,
		})
		if err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// Launched is the attribution rule: a group created since the PreToolUse
// mark belongs to the session when the session's agent is in its chain, or
// when nothing launched it is still live and it works in the session's
// worktree. That fallback is inferred and is not safe for unattended cleanup.
func Launched(g model.Group, s session.Session, since int64, agentAlive bool, procs []model.ProcInfo) bool {
	if g.Session != "" || len(g.Members) == 0 || g.Members[0].Pid != g.Root {
		return false
	}
	created := g.Members[0].Created
	if created == 0 || created < since {
		return false
	}
	if agentAlive && kill.Protected(procs, g.Root)[s.AgentPid] {
		return true
	}
	launcherGone := g.State == model.Orphaned || g.State == model.Detached
	return launcherGone && g.Owner != nil && s.Worktree != "" && pathkey.Equal(g.Owner.Worktree, s.Worktree)
}

func end(in Input, d Deps) error {
	var problems []error
	handover := slices.Contains(handoverReasons, in.Reason)
	if !handover {
		if err := d.EndKill(in.SessionID); err != nil {
			problems = append(problems, err)
		}
	}
	// Recorded whatever the kill did: the session is over either way, and
	// its groups must now read as orphaned.
	if err := session.Append(d.Path, session.Event{Kind: session.End, Time: d.Now(), Session: in.SessionID, Handover: handover}); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// tell prints the open inquiries addressed to the session or its worktree.
// It reads the inquiries before anything costly, because it runs on every
// prompt and almost always has nothing to say.
func tell(in Input, d Deps) error {
	if d.InquiryPath == "" || d.Out == nil {
		return nil
	}
	st, bad, err := inquiry.Load(d.InquiryPath)
	warnAll(d, bad)
	if err != nil {
		return fmt.Errorf("reading inquiries: %w", err)
	}
	if !slices.ContainsFunc(st.Inquiries, inquiry.Inquiry.Open) {
		return nil
	}
	f := inquiry.Filter{Sessions: []string{in.SessionID}, Exclude: in.SessionID}
	var problems []error
	if o, err := d.Git.Owner(in.Cwd); err != nil {
		problems = append(problems, fmt.Errorf("worktree of %s: %w", in.Cwd, err))
	} else if o != nil {
		f.Worktrees = []string{o.Worktree}
	}
	snap, err := d.Snapshot()
	if err != nil {
		return errors.Join(append(problems, fmt.Errorf("process snapshot: %w", err))...)
	}
	alive := map[int32]int64{}
	for _, p := range snap.Processes() {
		alive[p.Pid] = p.Created
	}
	qs := st.Inbox(f, func(pid int32, created int64) bool { c, ok := alive[pid]; return ok && c == created })
	if text := inquiry.HookText(qs, d.Now()); text != "" {
		if _, err := io.WriteString(d.Out, text); err != nil {
			problems = append(problems, fmt.Errorf("printing inquiries: %w", err))
		}
	}
	return errors.Join(problems...)
}

func warnAll(d Deps, ws []string) {
	if d.Warn == nil {
		return
	}
	for _, w := range ws {
		d.Warn(w)
	}
}
