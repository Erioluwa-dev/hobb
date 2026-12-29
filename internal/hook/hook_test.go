package hook

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

var (
	wtA = filepath.FromSlash("C:/src/app-wt/a")
	wtB = filepath.FromSlash("C:/src/app-wt/b")
	sid = "ab12cd34-0000-4000-8000-000000000001"
)

type proc struct {
	info   model.ProcInfo
	detail model.Detail
}

type fakeSnap struct {
	procs []proc
	self  int32
	ports map[int32][]uint32
}

func (f *fakeSnap) Processes() []model.ProcInfo {
	out := make([]model.ProcInfo, len(f.procs))
	for i, p := range f.procs {
		out[i] = p.info
	}
	return out
}

func (f *fakeSnap) Detail(pid int32) model.Detail {
	for _, p := range f.procs {
		if p.info.Pid == pid {
			return p.detail
		}
	}
	return model.Detail{}
}

func (f *fakeSnap) Ports() map[int32][]uint32 { return f.ports }
func (f *fakeSnap) Self() int32               { return f.self }

func (f *fakeSnap) add(pid, ppid int32, created int64, name, cwd, cmdline string) {
	f.procs = append(f.procs, proc{model.ProcInfo{Pid: pid, PPid: ppid, Name: name, Created: created}, model.Detail{Cwd: cwd, Cmdline: cmdline}})
}

type fakeGit struct{}

func (fakeGit) Owner(path string) (*model.Owner, error) {
	for _, wt := range []string{wtA, wtB} {
		p := strings.ToLower(path)
		if w := strings.ToLower(wt); p == w || strings.HasPrefix(p, w+`\`) {
			return &model.Owner{Worktree: wt, Branch: "feat/" + filepath.Base(wt), Project: filepath.FromSlash("C:/src/app")}, nil
		}
	}
	return nil, nil
}

func (fakeGit) Merged(model.Owner) (bool, string, error) { return false, "", nil }

// markMs is the PreToolUse time; processes created at or after it are new.
const markMs = 1000

// base is a terminal with a shell in worktree A, a claude agent on node
// under it, the agent's bash, and hobb itself under the agent.
func base() *fakeSnap {
	s := &fakeSnap{self: 99}
	s.add(1, 0, 1, "explorer.exe", "", "")
	s.add(10, 1, 10, "WindowsTerminal.exe", "", "")
	s.add(11, 10, 11, "pwsh.exe", wtA, "pwsh")
	s.add(12, 11, 12, "node.exe", wtA, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`)
	s.add(13, 12, 13, "bash.exe", wtA, "bash")
	s.add(99, 12, 2000, "hobb.exe", wtA, "hobb hook")
	return s
}

type harness struct {
	path      string
	snap      *fakeSnap
	now       time.Time
	killed    []string
	endErr    error
	warns     []string
	snapCalls int
	fresh     func(since int64, agentPid int32, agentCreated int64) (bool, error)
	envs      map[int32][]string
}

func newHarness(t *testing.T) *harness {
	return &harness{path: filepath.Join(t.TempDir(), "sessions.jsonl"), snap: base(), now: time.UnixMilli(markMs)}
}

func (h *harness) deps() Deps {
	return Deps{
		Now: func() time.Time { return h.now },
		Snapshot: func() (engine.Snapshot, error) {
			h.snapCalls++
			return h.snap, nil
		},
		Fresh: h.fresh,
		Git:   fakeGit{},
		Path:  h.path,
		EndKill: func(id string) error {
			h.killed = append(h.killed, id)
			return h.endErr
		},
		Warn: func(w string) { h.warns = append(h.warns, w) },
		EnvSessions: func(pid int32) []string {
			return h.envs[pid]
		},
	}
}

func (h *harness) send(t *testing.T, json string) error {
	t.Helper()
	return Handle(strings.NewReader(json), h.deps())
}

func (h *harness) sessions(t *testing.T) []session.Session {
	t.Helper()
	ss, bad, err := session.Load(h.path)
	if err != nil || len(bad) > 0 {
		t.Fatalf("load: %v %v", err, bad)
	}
	return ss
}

func startSession(t *testing.T, h *harness) {
	t.Helper()
	if err := h.send(t, `{"session_id":"`+sid+`","cwd":"`+strings.ReplaceAll(wtA, `\`, `\\`)+`","hook_event_name":"SessionStart","source":"startup"}`); err != nil {
		t.Fatal(err)
	}
}

func TestSessionStartRecordsAgentAncestor(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	ss := h.sessions(t)
	if len(ss) != 1 {
		t.Fatalf("%+v", ss)
	}
	s := ss[0]
	if s.ID != sid || s.Agent != "claude" || s.AgentPid != 12 || s.AgentCreated != 12 || s.Worktree != wtA || s.Cwd != wtA {
		t.Fatalf("%+v", s)
	}
}

func TestSessionStartWithoutAgentStillRecords(t *testing.T) {
	h := newHarness(t)
	h.snap = &fakeSnap{self: 99}
	h.snap.add(99, 5, 2000, "hobb.exe", "", "")
	err := h.send(t, `{"session_id":"s1","cwd":"C:\\nowhere","hook_event_name":"SessionStart"}`)
	if err == nil || !strings.Contains(err.Error(), "no agent process") {
		t.Fatalf("err %v", err)
	}
	if ss := h.sessions(t); len(ss) != 1 || ss[0].AgentPid != 0 {
		t.Fatalf("%+v", ss)
	}
}

func TestPostToolUseAttribution(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.snap.add(40, 13, 1500, "node.exe", wtA, "node agent-server.js")      // agent in chain
	h.snap.add(50, 45, 1600, "node.exe", wtA, "node detached-server.js")   // launcher gone, session worktree
	h.snap.add(60, 11, 1700, "node.exe", wtA, "node my-own-server.js")     // live terminal launcher
	h.snap.add(70, 65, 900, "node.exe", wtA, "node older-server.js")       // before the mark
	h.snap.add(80, 75, 1800, "node.exe", wtB, "node other-wt-server.js")   // other worktree
	h.snap.add(90, 13, 1900, "node.exe", wtB, "node agent-in-other-wt.js") // agent in chain, other worktree
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	var roots []int32
	for _, g := range h.sessions(t)[0].Groups {
		roots = append(roots, g.Root)
	}
	slices.Sort(roots)
	if !slices.Equal(roots, []int32{40, 50, 90}) {
		t.Fatalf("recorded %v, want [40 50 90]", roots)
	}
	// A second PostToolUse must not record the same groups again.
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	events, _, err := session.Read(h.path)
	if err != nil {
		t.Fatal(err)
	}
	launches := 0
	for _, e := range events {
		if e.Kind == session.Launch {
			launches++
		}
	}
	if launches != 3 {
		t.Fatalf("%d launch events, want 3", launches)
	}
}

// A process started by the agent's Bash call still records its launch when the
// process inherits the session id in its environment. That marker is extra
// evidence, not a reason to drop the recorded launch or to call it proven.
func TestPostToolUseRecordsRealLaunchWithSessionEnvMarker(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	h.envs = map[int32][]string{}
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.snap.add(40, 13, 1500, "node.exe", wtA, "node agent-server.js")
	h.snap.add(50, 45, 1600, "node.exe", wtA, "node detached-env-server.js")
	h.envs[40] = []string{sid}
	h.envs[50] = []string{sid}
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	got := map[int32]session.Group{}
	for _, g := range h.sessions(t)[0].Groups {
		got[g.Root] = g
	}
	if g, ok := got[40]; !ok || !g.Proven {
		t.Fatalf("real launch recorded as %+v (present=%t), want proven root 40", g, ok)
	}
	if g, ok := got[50]; !ok || g.Proven {
		t.Fatalf("detached launch with env marker recorded as %+v (present=%t), want inferred root 50", g, ok)
	}
}

func TestPostToolUseWithoutMarkOrStart(t *testing.T) {
	h := newHarness(t)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash"}`); err == nil {
		t.Fatal("no error without a SessionStart")
	}
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash"}`); err == nil || !strings.Contains(err.Error(), "PreToolUse") {
		t.Fatalf("err %v", err)
	}
}

func TestNonBashToolsIgnored(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	for _, ev := range []string{"PreToolUse", "PostToolUse"} {
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"`+ev+`","tool_name":"Edit"}`); err != nil {
			t.Fatal(err)
		}
	}
	if ss := h.sessions(t); len(ss[0].Marks) != 0 {
		t.Fatalf("marks %+v", ss[0].Marks)
	}
}

func TestSessionEndKillsThenRecordsEndEvenOnFailure(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	h.endErr = errors.New("every targeted group is blocked")
	h.now = time.UnixMilli(5000)
	err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`)
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("err %v", err)
	}
	if !slices.Equal(h.killed, []string{sid}) {
		t.Fatalf("killed %v", h.killed)
	}
	if s := h.sessions(t)[0]; !s.Ended.Equal(time.UnixMilli(5000)) {
		t.Fatalf("end not recorded: %+v", s)
	}
}

func TestBadInput(t *testing.T) {
	h := newHarness(t)
	if err := h.send(t, `not json`); err == nil {
		t.Fatal("garbage accepted")
	}
	if err := h.send(t, `{"hook_event_name":"SessionStart"}`); err == nil {
		t.Fatal("missing session id accepted")
	}
	if err := h.send(t, `{"session_id":"x","hook_event_name":"Stop"}`); err != nil {
		t.Fatalf("unhandled event should be ignored: %v", err)
	}
}

func TestLaunchedRule(t *testing.T) {
	s := session.Session{ID: sid, AgentPid: 12, AgentCreated: 12, Worktree: wtA}
	procs := base().Processes()
	owner := &model.Owner{Worktree: wtA}
	grp := func(root int32, created int64, state model.State, o *model.Owner) model.Group {
		return model.Group{Root: root, State: state, Owner: o, Members: []model.Process{{ProcInfo: model.ProcInfo{Pid: root, Created: created}}}}
	}
	cases := []struct {
		name  string
		g     model.Group
		alive bool
		want  bool
	}{
		{"orphaned in worktree", grp(50, 1500, model.Orphaned, owner), true, true},
		{"detached in worktree", grp(50, 1500, model.Detached, owner), true, true},
		{"active not under agent", grp(50, 1500, model.Active, owner), true, false},
		{"before mark", grp(50, 999, model.Orphaned, owner), true, false},
		{"unknown creation", grp(50, 0, model.Orphaned, owner), true, false},
		{"unattributed", grp(50, 1500, model.Orphaned, nil), true, false},
		{"already recorded", func() model.Group { g := grp(50, 1500, model.Orphaned, owner); g.Session = "other"; return g }(), true, false},
	}
	for _, c := range cases {
		if got := Launched(c.g, s, markMs, c.alive, procs); got != c.want {
			t.Errorf("%s: got %t", c.name, got)
		}
	}
	// Under the agent's bash, but the agent pid now belongs to someone else.
	withChild := append(slices.Clone(procs), model.ProcInfo{Pid: 40, PPid: 13, Created: 1500})
	g := grp(40, 1500, model.Active, &model.Owner{Worktree: wtB})
	if !Launched(g, s, markMs, true, withChild) {
		t.Error("agent in chain not recorded")
	}
	if Launched(g, s, markMs, false, withChild) {
		t.Error("recorded through a dead agent's recycled pid")
	}
}

var jsonWtA = strings.ReplaceAll(wtA, `\`, `\\`)

const sid2 = "99887766-0000-4000-8000-000000000002"

// recordLaunch writes a launch for id directly, as a PostToolUse would.
func recordLaunch(t *testing.T, h *harness, id string, root int32, created int64) {
	t.Helper()
	if err := session.Append(h.path, session.Event{Kind: session.Launch, Time: h.now, Session: id, Root: root, RootCreated: created}); err != nil {
		t.Fatal(err)
	}
}

func byID(t *testing.T, h *harness) map[string]session.Session {
	t.Helper()
	out := map[string]session.Session{}
	for _, s := range h.sessions(t) {
		out[s.ID] = s
	}
	return out
}

func TestHandoverEndDoesNotKill(t *testing.T) {
	for _, reason := range []string{"clear", "resume"} {
		h := newHarness(t)
		startSession(t, h)
		recordLaunch(t, h, sid, 40, 1500)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"`+reason+`"}`); err != nil {
			t.Fatal(err)
		}
		if len(h.killed) != 0 {
			t.Fatalf("%s: killed %v", reason, h.killed)
		}
		if s := byID(t, h)[sid]; s.Ended.IsZero() || !s.Handover || len(s.Groups) != 1 {
			t.Fatalf("%s: %+v", reason, s)
		}
	}
}

func TestRealEndReasonsKill(t *testing.T) {
	for _, reason := range []string{"logout", "prompt_input_exit", "other", ""} {
		h := newHarness(t)
		startSession(t, h)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"`+reason+`"}`); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(h.killed, []string{sid}) {
			t.Fatalf("reason %q: killed %v", reason, h.killed)
		}
	}
}

func TestNextSessionInSameAgentAdoptsLaunches(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	recordLaunch(t, h, sid, 40, 1500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"clear"}`); err != nil {
		t.Fatal(err)
	}
	if err := h.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart","source":"clear"}`); err != nil {
		t.Fatal(err)
	}
	ss := byID(t, h)
	if g := ss[sid2].Groups; len(g) != 1 || g[0].Root != 40 || g[0].Created != 1500 {
		t.Fatalf("new session groups %+v", g)
	}
	if len(ss[sid].Groups) != 0 || ss[sid].Ended.IsZero() {
		t.Fatalf("old session %+v", ss[sid])
	}
	if f, ok := session.NewIndex(h.sessions(t)).LaunchedBy(40, 1500); !ok || f.ID != sid2 || f.Ended {
		t.Fatalf("index %+v %t", f, ok)
	}
	// The real end of the new session is what kills them.
	if err := h.send(t, `{"session_id":"`+sid2+`","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.killed, []string{sid2}) {
		t.Fatalf("killed %v", h.killed)
	}
}

func TestStartWithoutPriorEndStillAdoptsAndEndsOld(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	recordLaunch(t, h, sid, 40, 1500)
	if err := h.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart","source":"clear"}`); err != nil {
		t.Fatal(err)
	}
	ss := byID(t, h)
	if len(ss[sid2].Groups) != 1 || ss[sid].Ended.IsZero() || len(h.killed) != 0 {
		t.Fatalf("old %+v new %+v killed %v", ss[sid], ss[sid2], h.killed)
	}
}

func TestDifferentAgentProcessDoesNotAdopt(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	recordLaunch(t, h, sid, 40, 1500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"clear"}`); err != nil {
		t.Fatal(err)
	}
	// Same pid, different creation time: a recycled pid, not the same agent.
	h.snap = &fakeSnap{self: 99}
	h.snap.add(1, 0, 1, "explorer.exe", "", "")
	h.snap.add(12, 1, 3000, "claude.exe", wtA, "claude")
	h.snap.add(99, 12, 3100, "hobb.exe", wtA, "hobb hook")
	if err := h.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart","source":"startup"}`); err != nil {
		t.Fatal(err)
	}
	if ss := byID(t, h); len(ss[sid2].Groups) != 0 || len(ss[sid].Groups) != 1 {
		t.Fatalf("adopted across agent processes: old %+v new %+v", ss[sid], ss[sid2])
	}
}

func TestRealEndIsNotAdopted(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	recordLaunch(t, h, sid, 40, 1500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"SessionEnd","reason":"other"}`); err != nil {
		t.Fatal(err)
	}
	if err := h.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart"}`); err != nil {
		t.Fatal(err)
	}
	if ss := byID(t, h); len(ss[sid2].Groups) != 0 {
		t.Fatalf("adopted a really ended session's leftovers: %+v", ss[sid2])
	}
}

func TestSameWorktreeDecoyRecordedAsInferred(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.snap.add(40, 13, 1500, "node.exe", wtA, "node agent-server.js") // agent in chain
	h.snap.add(50, 45, 1600, "node.exe", wtA, "node decoy-in-wt.js")  // same worktree only, launcher gone
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	proven := map[int32]bool{}
	for _, g := range h.sessions(t)[0].Groups {
		proven[g.Root] = g.Proven
	}
	if len(proven) != 2 || !proven[40] || proven[50] {
		t.Fatalf("proven map = %v, want 40:true 50:false", proven)
	}
	// A later sequential call after t1 closed is sole again and proves its launch.
	h.now = time.UnixMilli(3000)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
		t.Fatal(err)
	}
	h.snap.add(41, 13, 3500, "node.exe", wtA, "node second-agent-server.js")
	h.now = time.UnixMilli(4000)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
		t.Fatal(err)
	}
	for _, g := range h.sessions(t)[0].Groups {
		proven[g.Root] = g.Proven
	}
	if !proven[41] {
		t.Fatalf("sequential call should be proven: %v", proven)
	}
}

func TestOverlappingCallsProveNothing(t *testing.T) {
	t.Run("same session", func(t *testing.T) {
		h := newHarness(t)
		startSession(t, h)
		h.now = time.UnixMilli(1000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		h.now = time.UnixMilli(1200)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
			t.Fatal(err)
		}
		// Created at 1500, while both t1 and t2 are in flight, under the agent's chain.
		h.snap.add(40, 13, 1500, "node.exe", wtA, "node agent-server.js")
		h.now = time.UnixMilli(2000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		h.now = time.UnixMilli(2200)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
			t.Fatal(err)
		}
		gs := h.sessions(t)[0].Groups
		if len(gs) != 1 || gs[0].Root != 40 || gs[0].Proven {
			t.Fatalf("same-session overlap proved group: %+v", gs)
		}
	})

	t.Run("different sessions", func(t *testing.T) {
		h := newHarness(t)
		startSession(t, h)
		// Second live agent in the same worktree.
		h.snap.add(21, 10, 21, "pwsh.exe", wtA, "pwsh")
		h.snap.add(22, 21, 22, "node.exe", wtA, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`)
		h.snap.add(23, 22, 23, "bash.exe", wtA, "bash")
		h.snap.self = 199
		h.snap.add(199, 22, 900, "hobb.exe", wtA, "hobb hook")
		h.now = time.UnixMilli(900)
		if err := h.send(t, `{"session_id":"`+sid2+`","cwd":"`+jsonWtA+`","hook_event_name":"SessionStart","source":"startup"}`); err != nil {
			t.Fatal(err)
		}

		// Both sessions start a Bash call before pid 40 is created at 1500.
		h.snap.self = 99
		h.now = time.UnixMilli(1000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		h.snap.self = 199
		h.now = time.UnixMilli(1200)
		if err := h.send(t, `{"session_id":"`+sid2+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
			t.Fatal(err)
		}

		// Group 40 under session 1's agent, group 50 detached in shared worktree.
		h.snap.add(40, 13, 1500, "node.exe", wtA, "node s1-server.js")
		h.snap.add(50, 45, 1600, "node.exe", wtA, "node detached-server.js")

		// Session 2 finishes first, then session 1 finishes (even after t2 closed, t2's window [1200, 1800] covered 1500).
		h.now = time.UnixMilli(1800)
		if err := h.send(t, `{"session_id":"`+sid2+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
			t.Fatal(err)
		}
		h.snap.self = 99
		h.now = time.UnixMilli(2000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}

		for _, s := range h.sessions(t) {
			for _, g := range s.Groups {
				if g.Proven {
					t.Fatalf("session %s proved group %+v across overlapping calls", s.ID, g)
				}
			}
		}
		roots := map[string][]int32{}
		for _, s := range h.sessions(t) {
			for _, g := range s.Groups {
				roots[s.ID] = append(roots[s.ID], g.Root)
			}
			slices.Sort(roots[s.ID])
		}
		if !slices.Equal(roots[sid], []int32{40}) || !slices.Equal(roots[sid2], []int32{50}) {
			t.Fatalf("recorded roots = %v, want %s:[40] and %s:[50]", roots, sid, sid2)
		}
	})

	t.Run("unmatched tool_use_id fallback", func(t *testing.T) {
		h := newHarness(t)
		startSession(t, h)
		h.now = time.UnixMilli(1000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		h.snap.add(40, 13, 1500, "node.exe", wtA, "node agent-server.js")
		h.now = time.UnixMilli(2000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t2"}`); err != nil {
			t.Fatal(err)
		}
		gs := h.sessions(t)[0].Groups
		if len(gs) != 1 || gs[0].Proven {
			t.Fatalf("unmatched tool_use_id proved group: %+v", gs)
		}
	})
}

func TestClosedCallAndMissingToolUseIDStayInferred(t *testing.T) {
	t.Run("repeat after completion", func(t *testing.T) {
		h := newHarness(t)
		startSession(t, h)
		h.now = time.UnixMilli(1000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		h.now = time.UnixMilli(2000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		// This process started after the first completion, but before a repeated hook.
		h.snap.add(40, 13, 2100, "node.exe", wtA, "node late-server.js")
		h.now = time.UnixMilli(3000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
			t.Fatal(err)
		}
		groups := h.sessions(t)[0].Groups
		if len(groups) != 1 || groups[0].Root != 40 || groups[0].Proven {
			t.Fatalf("repeat completion groups = %+v, want inferred root 40", groups)
		}
	})

	t.Run("empty tool use id", func(t *testing.T) {
		h := newHarness(t)
		startSession(t, h)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash"}`); err != nil {
			t.Fatal(err)
		}
		h.snap.add(40, 13, 1500, "node.exe", wtA, "node no-id-server.js")
		h.now = time.UnixMilli(2000)
		if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash"}`); err != nil {
			t.Fatal(err)
		}
		groups := h.sessions(t)[0].Groups
		if len(groups) != 1 || groups[0].Root != 40 || groups[0].Proven {
			t.Fatalf("empty id groups = %+v, want inferred root 40", groups)
		}
	})
}

func TestQuietPostToolUseTakesNoSnapshot(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.fresh = func(since int64, agentPid int32, agentCreated int64) (bool, error) {
		return false, nil
	}
	h.snapCalls = 0
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	if h.snapCalls != 0 {
		t.Fatalf("took %d snapshots for a quiet command", h.snapCalls)
	}
	s := h.sessions(t)[0]
	if len(s.Marks) != 1 || s.Marks[0].Done.IsZero() {
		t.Fatalf("mark not closed: %+v", s.Marks)
	}
}

func TestFreshProcessTakesSnapshotAndRecordsLaunch(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.fresh = func(since int64, agentPid int32, agentCreated int64) (bool, error) {
		return true, nil
	}
	h.snap.add(40, 13, 1500, "node.exe", wtA, "node real-server.js")
	h.snapCalls = 0
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	if h.snapCalls != 1 {
		t.Fatalf("took %d snapshots, want 1", h.snapCalls)
	}
	if gs := h.sessions(t)[0].Groups; len(gs) != 1 || gs[0].Root != 40 {
		t.Fatalf("groups = %+v, want root 40", gs)
	}
}

func TestFreshErrorFallsBackToSnapshot(t *testing.T) {
	h := newHarness(t)
	startSession(t, h)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	h.fresh = func(since int64, agentPid int32, agentCreated int64) (bool, error) {
		return false, errors.New("cannot read")
	}
	h.snap.add(41, 13, 1500, "node.exe", wtA, "node real-server.js")
	h.snapCalls = 0
	h.now = time.UnixMilli(2500)
	if err := h.send(t, `{"session_id":"`+sid+`","hook_event_name":"PostToolUse","tool_name":"Bash","tool_use_id":"t1"}`); err != nil {
		t.Fatal(err)
	}
	if h.snapCalls != 1 {
		t.Fatalf("took %d snapshots, want 1", h.snapCalls)
	}
	if gs := h.sessions(t)[0].Groups; len(gs) != 1 || gs[0].Root != 41 {
		t.Fatalf("groups = %+v, want root 41", gs)
	}
}

func TestSessionStartCompactsLargeFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not trim the log")
	}
	h := newHarness(t)
	h.now = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	start, err := json.Marshal(session.Event{Kind: session.Start, Time: h.now.Add(-40 * 24 * time.Hour), Session: "old"})
	if err != nil {
		t.Fatal(err)
	}
	mark, err := json.Marshal(session.Event{Kind: session.Mark, Time: h.now.Add(-40 * 24 * time.Hour), Session: "old", ToolUse: "call"})
	if err != nil {
		t.Fatal(err)
	}
	done, err := json.Marshal(session.Event{Kind: session.Done, Time: h.now.Add(-40 * 24 * time.Hour), Session: "old", ToolUse: "call"})
	if err != nil {
		t.Fatal(err)
	}
	end, err := json.Marshal(session.Event{Kind: session.End, Time: h.now.Add(-40 * 24 * time.Hour), Session: "old"})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(start) + "\n" + strings.Repeat(string(mark)+"\n"+string(done)+"\n", 6000) + string(end) + "\n"
	if err := os.WriteFile(h.path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path+".lock", nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(h.path+".lock", old, old); err != nil {
		t.Fatal(err)
	}
	startSession(t, h)
	events, _, err := session.Read(h.path)
	if err != nil {
		t.Fatal(err)
	}
	var oldKinds []session.Kind
	for _, e := range events {
		if e.Session == "old" {
			oldKinds = append(oldKinds, e.Kind)
		}
	}
	if len(oldKinds) != 2 || oldKinds[0] != session.Start || oldKinds[1] != session.End {
		t.Fatalf("old session events = %v, want start and end", oldKinds)
	}
	st, err := os.Stat(h.path)
	if err != nil || st.Size() > 4096 {
		t.Fatalf("file was not compacted: size %v err %v", st.Size(), err)
	}
	if _, err := os.Stat(h.path + ".compacted"); err != nil {
		t.Fatalf("compaction stamp missing: %v", err)
	}
}
