package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

const testSID = "ab12cd34-0000-4000-8000-000000000001"

var testWtA = filepath.FromSlash("C:/src/app-wt/a")

type fakeSnap struct {
	procs   []model.ProcInfo
	details map[int32]model.Detail
	self    int32
	ports   map[int32][]uint32
}

func newFakeSnap() *fakeSnap {
	s := &fakeSnap{details: map[int32]model.Detail{}, ports: map[int32][]uint32{}, self: 99}
	s.add(1, 0, 1, "explorer.exe", "", "")
	s.add(10, 1, 10, "WindowsTerminal.exe", "", "")
	s.add(11, 10, 11, "pwsh.exe", testWtA, "pwsh")
	s.add(12, 11, 1200, "node.exe", testWtA, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`)
	s.add(13, 12, 1300, "bash.exe", testWtA, "bash")
	s.add(99, 12, 9000, "hobb.exe", testWtA, "hobb hook")
	return s
}

func (f *fakeSnap) add(pid, ppid int32, created int64, name, cwd, cmdline string) {
	f.procs = append(f.procs, model.ProcInfo{Pid: pid, PPid: ppid, Name: name, Created: created})
	f.details[pid] = model.Detail{Cwd: cwd, Cmdline: cmdline, PrivateBytes: 1 << 20}
}

// listen makes pid a server, the kind of leftover SessionEnd stops.
func (f *fakeSnap) listen(pids ...int32) {
	for _, pid := range pids {
		f.ports[pid] = []uint32{3000 + uint32(pid)}
	}
}

func (f *fakeSnap) Processes() []model.ProcInfo   { return f.procs }
func (f *fakeSnap) Detail(pid int32) model.Detail { return f.details[pid] }
func (f *fakeSnap) Ports() map[int32][]uint32     { return f.ports }
func (f *fakeSnap) Self() int32                   { return f.self }

type fakeGit struct{}

func (fakeGit) Owner(path string) (*model.Owner, error) {
	p := strings.ToLower(path)
	w := strings.ToLower(testWtA)
	if p == w || strings.HasPrefix(p, w+`\`) || strings.HasPrefix(p, w+`/`) {
		return &model.Owner{Worktree: testWtA, Branch: "feat/a", Project: filepath.FromSlash("C:/src/app")}, nil
	}
	return nil, nil
}

func (fakeGit) Merged(model.Owner) (bool, string, error) { return false, "", nil }

type fakeKiller struct {
	live   map[int32]int64
	killed []int32
}

func newFakeKiller(s *fakeSnap) *fakeKiller {
	k := &fakeKiller{live: map[int32]int64{}}
	for _, p := range s.procs {
		k.live[p.Pid] = p.Created
	}
	return k
}

func (k *fakeKiller) Kill(pid int32, created int64) error {
	c, ok := k.live[pid]
	if !ok {
		return kill.ErrGone
	}
	if c != created {
		return &kill.ReusedError{Created: c}
	}
	k.killed = append(k.killed, pid)
	delete(k.live, pid)
	return nil
}

func plannedRoots(plan kill.Plan) []int32 {
	var out []int32
	for _, it := range plan.Killable() {
		out = append(out, it.Group.Root)
	}
	return out
}

func TestEndPlanProvenStoppedDecoySurvives(t *testing.T) {
	snap := newFakeSnap()
	// 40 is proven (started under agent's bash 13) with a dev child 41 and a non-dev helper 42; 50 is an inferred decoy.
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven-server.js")
	snap.listen(40)
	snap.add(41, 40, 4100, "node.exe", testWtA, "node proven-worker.js")
	snap.add(42, 40, 4200, "conhost.exe", testWtA, "conhost")
	snap.add(50, 45, 5000, "node.exe", testWtA, "node decoy-server.js")
	snap.listen(50)
	s := session.Session{
		ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
		Groups: []session.Group{
			{Root: 40, Created: 4000, Proven: true},
			{Root: 50, Created: 5000, Proven: false},
		},
	}
	plan := endPlan(s, snap, noSlice, fakeGit{}, nil, time.UnixMilli(10000))
	if got := plannedRoots(plan); !slices.Equal(got, []int32{40}) {
		t.Fatalf("planned roots = %v, want [40]", got)
	}
	k := newFakeKiller(snap)
	kill.Execute(plan, k)
	if !slices.Equal(k.killed, []int32{41, 40}) {
		t.Fatalf("killed = %v, want [41 40]", k.killed)
	}
	if _, ok := k.live[50]; !ok {
		t.Fatal("decoy server 50 did not survive")
	}
}

func TestSessionKillContextResolvesCurrentWorktree(t *testing.T) {
	ctx, err := sessionKillContext(newFakeSnap(), nil, fakeGit{}, func() (string, error) {
		return testWtA, nil
	}, time.UnixMilli(10000))
	if err != nil {
		t.Fatal(err)
	}
	if ctx.CwdWorktree != testWtA {
		t.Fatalf("current worktree = %q, want %q", ctx.CwdWorktree, testWtA)
	}
}

func TestEndKillOldEventLeftAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	// An old launch event without "proven" folds as Proven == false and must be left alone.
	raw := `{"kind":"start","time":"2026-11-14T09:00:00Z","session":"` + testSID + `","agent":"claude","agentPid":12,"agentCreated":1200,"worktree":` + mustJSON(t, testWtA) + `}` + "\n" +
		`{"kind":"launch","time":"2026-11-14T09:00:01Z","session":"` + testSID + `","root":40,"rootCreated":4000}` + "\n"
	if err := os.WriteFile(sessPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	sessions, bad, err := session.Load(sessPath)
	if err != nil || len(bad) != 0 {
		t.Fatalf("load: %v %v", err, bad)
	}
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node old-server.js")
	snap.listen(40)
	plan := endPlan(sessions[0], snap, noSlice, fakeGit{}, nil, time.UnixMilli(10000))
	if got := plannedRoots(plan); len(got) != 0 {
		t.Fatalf("old event planned %v, want nothing", got)
	}

	k := newFakeKiller(snap)
	d := fakeEndDeps(snap, k, time.UnixMilli(10000))
	var out, errOut bytes.Buffer
	code := hookCmdWith(nil, strings.NewReader(`{"session_id":"`+testSID+`","hook_event_name":"SessionEnd","reason":"logout"}`), &out, &errOut, d)
	if code != 0 || errOut.Len() != 0 || len(k.killed) != 0 {
		t.Fatalf("code=%d stderr=%q killed=%v", code, errOut.String(), k.killed)
	}
}

func TestEndPlanKeepClaimWins(t *testing.T) {
	now := time.UnixMilli(10000)
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node kept-proven.js")
	snap.listen(40)
	snap.add(50, 13, 5000, "node.exe", testWtA, "node free-proven.js")
	snap.listen(50)
	s := session.Session{
		ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
		Groups: []session.Group{
			{Root: 40, Created: 4000, Proven: true},
			{Root: 50, Created: 5000, Proven: true},
		},
	}
	st, _ := inquiry.Fold([]inquiry.Event{{
		Kind: inquiry.Claim, Time: now, Root: 40, RootCreated: 4000,
		Verdict: model.Keep, By: "other-agent", Until: now.Add(time.Hour),
	}})
	plan := endPlan(s, snap, noSlice, fakeGit{}, inquiry.NewIndex(st, now), now)
	if got := plannedRoots(plan); !slices.Equal(got, []int32{50}) {
		t.Fatalf("planned roots = %v, want [50]", got)
	}
	k := newFakeKiller(snap)
	kill.Execute(plan, k)
	if !slices.Equal(k.killed, []int32{50}) {
		t.Fatalf("killed = %v, want [50]", k.killed)
	}
	if _, ok := k.live[40]; !ok {
		t.Fatal("kept group 40 was killed")
	}
}

func TestEndPlanRecycledPidLeftAlone(t *testing.T) {
	now := time.UnixMilli(10000)
	snap := newFakeSnap()
	// Pid 40 now belongs to a newer process (created at 9500 instead of recorded 4000).
	snap.add(40, 13, 9500, "node.exe", testWtA, "node stranger-on-recycled-pid.js")
	snap.listen(40)
	s := session.Session{
		ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
		Groups: []session.Group{{Root: 40, Created: 4000, Proven: true}},
	}
	plan := endPlan(s, snap, noSlice, fakeGit{}, nil, now)
	if got := plannedRoots(plan); len(got) != 0 {
		t.Fatalf("recycled root planned %v, want nothing", got)
	}

	// Also verify a recycled member pid at execution time is left alone by Carry/Execute.
	snap2 := newFakeSnap()
	snap2.add(40, 13, 4000, "node.exe", testWtA, "node proven-server.js")
	snap2.listen(40)
	snap2.add(41, 40, 4100, "node.exe", testWtA, "node proven-worker.js")
	plan2 := endPlan(s, snap2, noSlice, fakeGit{}, nil, now)
	k := newFakeKiller(snap2)
	k.live[41] = 9900 // recycled between snapshot and kill
	kill.Execute(plan2, k)
	if !slices.Equal(k.killed, []int32{40}) || k.live[41] != 9900 {
		t.Fatalf("recycled member touched: killed=%v live41=%d", k.killed, k.live[41])
	}
}

func TestEndPlanGroupWithUnprovenMemberLeftAlone(t *testing.T) {
	now := time.UnixMilli(10000)
	s := session.Session{
		ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
		Groups: []session.Group{
			{Root: 40, Created: 4000, Proven: true},
			{Root: 50, Created: 5000, Proven: true},
		},
	}

	t.Run("member with missing creation time skips whole group", func(t *testing.T) {
		snap := newFakeSnap()
		snap.add(40, 13, 4000, "node.exe", testWtA, "node server-with-unproven-child.js")
		snap.listen(40)
		snap.add(41, 40, 0, "node.exe", testWtA, "node child-unknown-start.js")
		snap.add(50, 13, 5000, "node.exe", testWtA, "node clean-proven-server.js")
		snap.listen(50)
		plan := endPlan(s, snap, noSlice, fakeGit{}, nil, now)
		if got := plannedRoots(plan); !slices.Equal(got, []int32{50}) {
			t.Fatalf("planned roots = %v, want [50] (group 40 skipped whole)", got)
		}
	})

	t.Run("unattributed child attached to group root skips whole group", func(t *testing.T) {
		snap := newFakeSnap()
		snap.add(40, 13, 4000, "node.exe", testWtA, "node server.js")
		snap.listen(40)
		// 41 is a child of 40 whose cwd could not be read (outside group or unattributed).
		snap.add(41, 40, 4100, "node.exe", "", "node unreadable-cwd-child.js")
		snap.add(50, 13, 5000, "node.exe", testWtA, "node clean-proven-server.js")
		snap.listen(50)
		plan := endPlan(s, snap, noSlice, fakeGit{}, nil, now)
		if got := plannedRoots(plan); !slices.Equal(got, []int32{50}) {
			t.Fatalf("planned roots = %v, want [50] (group 40 skipped whole)", got)
		}
	})

	t.Run("member that is protected ancestor skips whole group", func(t *testing.T) {
		snap := newFakeSnap()
		snap.add(40, 11, 4000, "node.exe", testWtA, "node server.js")
		snap.listen(40)
		// hobb itself (99) is under 40, making 40 a protected ancestor.
		for i := range snap.procs {
			if snap.procs[i].Pid == 99 {
				snap.procs[i].PPid = 40
			}
		}
		snap.add(50, 13, 5000, "node.exe", testWtA, "node clean-proven-server.js")
		snap.listen(50)
		plan := endPlan(s, snap, noSlice, fakeGit{}, nil, now)
		if got := plannedRoots(plan); !slices.Equal(got, []int32{50}) {
			t.Fatalf("planned roots = %v, want [50] (protected group 40 skipped)", got)
		}
	})
}

func TestEndKillHandoverStopsNothing(t *testing.T) {
	now := time.UnixMilli(10000)
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven-server.js")
	snap.listen(40)
	s := session.Session{
		ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
		Handover: true,
		Groups:   []session.Group{{Root: 40, Created: 4000, Proven: true}},
	}
	if got := plannedRoots(endPlan(s, snap, noSlice, fakeGit{}, nil, now)); len(got) != 0 {
		t.Fatalf("handover session planned %v, want nothing", got)
	}

	for _, reason := range []string{"clear", "resume"} {
		t.Run(reason, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOBB_HOME", home)
			sessPath := filepath.Join(home, "sessions.jsonl")
			if err := session.Append(sessPath, session.Event{
				Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
				Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
			}); err != nil {
				t.Fatal(err)
			}
			if err := session.Append(sessPath, session.Event{
				Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID,
				Root: 40, RootCreated: 4000, Proven: true,
			}); err != nil {
				t.Fatal(err)
			}
			k := newFakeKiller(snap)
			d := fakeEndDeps(snap, k, now)
			var out, errOut bytes.Buffer
			code := hookCmdWith(nil, strings.NewReader(`{"session_id":"`+testSID+`","hook_event_name":"SessionEnd","reason":"`+reason+`"}`), &out, &errOut, d)
			if code != 0 || errOut.Len() != 0 || len(k.killed) != 0 {
				t.Fatalf("code=%d stderr=%q killed=%v", code, errOut.String(), k.killed)
			}
		})
	}
}

func TestEndKillEndToEndThroughHook(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	now := time.UnixMilli(10000)
	if err := session.Append(sessPath, session.Event{
		Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
		Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
	}); err != nil {
		t.Fatal(err)
	}
	// 40 proven, 50 decoy (inferred), 60 proven but kept.
	for _, ev := range []session.Event{
		{Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID, Root: 40, RootCreated: 4000, Proven: true},
		{Kind: session.Launch, Time: time.UnixMilli(5500), Session: testSID, Root: 50, RootCreated: 5000, Proven: false},
		{Kind: session.Launch, Time: time.UnixMilli(6500), Session: testSID, Root: 60, RootCreated: 6000, Proven: true},
	} {
		if err := session.Append(sessPath, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := inquiry.Append(filepath.Join(home, "inquiries.jsonl"), inquiry.Event{
		Kind: inquiry.Claim, Time: now, Root: 60, RootCreated: 6000,
		Verdict: model.Keep, By: "peer", Until: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven.js")
	snap.listen(40)
	snap.add(41, 40, 4100, "node.exe", testWtA, "node proven-child.js")
	snap.add(50, 45, 5000, "node.exe", testWtA, "node decoy.js")
	snap.listen(50)
	snap.add(60, 13, 6000, "node.exe", testWtA, "node kept.js")
	snap.listen(60)

	k := newFakeKiller(snap)
	d := fakeEndDeps(snap, k, now)
	var out, errOut bytes.Buffer
	code := hookCmdWith(nil, strings.NewReader(`{"session_id":"`+testSID+`","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`), &out, &errOut, d)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if !slices.Equal(k.killed, []int32{41, 40}) {
		t.Fatalf("killed = %v, want [41 40]", k.killed)
	}
	entries, bad, err := kill.ReadLog(filepath.Join(home, "kills.jsonl"))
	if err != nil || len(bad) != 0 || len(entries) != 1 || entries[0].Root != 40 {
		t.Fatalf("log entries=%+v bad=%v err=%v", entries, bad, err)
	}
}

func TestEndKillDoesNotSweepChildrenOutsideThePlan(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	now := time.UnixMilli(10000)
	if err := session.Append(sessPath, session.Event{
		Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
		Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.Append(sessPath, session.Event{
		Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID,
		Root: 40, RootCreated: 4000, Proven: true,
	}); err != nil {
		t.Fatal(err)
	}
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven.js")
	snap.listen(40)
	k := newFakeKiller(snap)
	stranger := model.ProcInfo{Pid: 70, PPid: 40, Created: 10001, Name: "node.exe"}
	k.live[stranger.Pid] = stranger.Created
	d := fakeEndDeps(snap, k, now)
	listCalls := 0
	d.list = func() ([]model.ProcInfo, error) {
		listCalls++
		out := slices.Clone(snap.procs)
		out = append(out, stranger)
		return out, nil
	}
	if err := endKillWith(testSID, d); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(k.killed, stranger.Pid) {
		t.Fatalf("SessionEnd sweep killed stranger %d under reused parent pid", stranger.Pid)
	}
	if listCalls != 0 {
		t.Fatalf("SessionEnd read the process list %d times for a late sweep", listCalls)
	}
	if !slices.Contains(k.killed, int32(40)) {
		t.Fatalf("planned root 40 was not killed: %v", k.killed)
	}
	if got := k.live[stranger.Pid]; got != stranger.Created {
		t.Fatalf("stranger %d no longer live at creation time %d", stranger.Pid, got)
	}
}

func TestEndKillCorruptEvidenceSkipsCleanup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	now := time.UnixMilli(10000)
	if err := session.Append(sessPath, session.Event{
		Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
		Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.Append(sessPath, session.Event{
		Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID, Root: 40, RootCreated: 4000, Proven: true,
	}); err != nil {
		t.Fatal(err)
	}
	// A corrupt line in inquiries.jsonl could be a lost keep claim; unattended cleanup must hold off.
	if err := os.WriteFile(filepath.Join(home, "inquiries.jsonl"), []byte("not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven.js")
	snap.listen(40)
	k := newFakeKiller(snap)
	if err := endKillWith(testSID, fakeEndDeps(snap, k, now)); err != nil {
		t.Fatal(err)
	}
	if len(k.killed) != 0 {
		t.Fatalf("killed %v despite unreadable claims file", k.killed)
	}
}

func noSlice(int32) (bool, error) { return false, nil }

func fakeEndDeps(snap *fakeSnap, k *fakeKiller, now time.Time) endDeps {
	return endDeps{
		now:      func() time.Time { return now },
		snapshot: func() (engine.Snapshot, error) { return snap, nil },
		git:      fakeGit{},
		inSlice:  noSlice,
		killer:   k,
		conns:    func() ([]tcpConn, error) { return nil, nil },
		cpu:      func(int32) (time.Duration, error) { return 0, nil },
		wait:     func(time.Duration) {},
		list: func() ([]model.ProcInfo, error) {
			var out []model.ProcInfo
			for _, p := range snap.procs {
				if c, ok := k.live[p.Pid]; ok && c == p.Created {
					out = append(out, p)
				}
			}
			return out, nil
		},
	}
}

func mustJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHookNeverFails(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	var errOut bytes.Buffer
	if code := hookCmd(nil, strings.NewReader("garbage"), &bytes.Buffer{}, &errOut); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if lines := strings.Split(strings.TrimSpace(errOut.String()), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "hobb hook: ") {
		t.Fatalf("stderr %q", errOut.String())
	}
}

func TestHooksSnippet(t *testing.T) {
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(hooksSnippet(`C:\bin\hobb.exe`)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string   `json:"type"`
				Command string   `json:"command"`
				Args    []string `json:"args"`
				Timeout int      `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for ev, matcher := range map[string]string{"SessionStart": "", "UserPromptSubmit": "", "PreToolUse": "Bash", "PostToolUse": "Bash", "PostToolUseFailure": "Bash", "SessionEnd": ""} {
		m := got.Hooks[ev]
		if len(m) != 1 || m[0].Matcher != matcher || len(m[0].Hooks) != 1 {
			t.Fatalf("%s: %+v", ev, m)
		}
		h := m[0].Hooks[0]
		if h.Type != "command" || h.Command != `C:\bin\hobb.exe` || len(h.Args) != 1 || h.Args[0] != "hook" {
			t.Fatalf("%s: %+v", ev, h)
		}
	}
	if got.Hooks["SessionEnd"][0].Hooks[0].Timeout < 10 {
		t.Fatal("SessionEnd keeps the 1.5 s default budget, too short for a snapshot")
	}
}

// A render or build that listens on a port and is not in the job slice must
// not pass for a leftover server.
func TestEndPlanKeepsAListeningRenderOrBuild(t *testing.T) {
	for _, cmd := range []string{"node /a/node_modules/.bin/remotion render", "npm run build"} {
		snap := newFakeSnap()
		snap.add(40, 13, 4000, "node.exe", testWtA, "node proven-server.js")
		snap.listen(40)
		snap.add(41, 40, 4100, "node.exe", testWtA, cmd)
		snap.listen(41)
		s := session.Session{
			ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
			Groups: []session.Group{{Root: 40, Created: 4000, Proven: true}},
		}
		plan := endPlan(s, snap, noSlice, fakeGit{}, nil, time.UnixMilli(10000))
		if got := plannedRoots(plan); len(got) != 0 {
			t.Errorf("%s: planned roots = %v, want none", cmd, got)
		}
	}
}

func TestSessionsHiddenCountFollowsTable(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	path, err := session.Path()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []session.Event{{Kind: session.Start, Session: "old-session", Time: time.Unix(1, 0)}, {Kind: session.End, Session: "old-session", Time: time.Unix(2, 0)}} {
		if err := session.Append(path, e); err != nil {
			t.Fatal(err)
		}
	}
	var out, stderr bytes.Buffer
	if code := sessionsCmd(nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	table, hidden := strings.Index(out.String(), "SESSION"), strings.Index(out.String(), "ended sessions hidden")
	if table < 0 || hidden < table {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
