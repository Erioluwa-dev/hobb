package kill

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

var now = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

var (
	wtA = filepath.FromSlash("C:/src/app-wt/a")
	wtB = filepath.FromSlash("C:/src/app-wt/b")
)

func proc(pid, ppid int32, mb uint64) model.Process {
	return model.Process{
		ProcInfo: model.ProcInfo{Pid: pid, PPid: ppid, Name: "node.exe", Created: int64(pid) * 1000},
		Detail:   model.Detail{PrivateBytes: mb << 20},
	}
}

// group builds a group rooted at members[0], started age ago.
func group(state model.State, worktree string, age time.Duration, members ...model.Process) model.Group {
	g := model.Group{
		Root:      members[0].Pid,
		Command:   "node server.js --port 3000",
		StartedAt: now.Add(-age),
		State:     state,
		Members:   members,
		Ports:     []uint32{},
		OwnerVia:  "cwd",
	}
	switch state {
	case model.Orphaned:
		g.Reasons = []string{"no live terminal, editor or agent above root: parent gone"}
	case model.Detached:
		g.Reasons = []string{"launcher parent gone; " + model.LiveInWorktree + "pwsh (pid 77)"}
	case model.Stale:
		g.Merged = true
	}
	if worktree != "" {
		g.Owner = &model.Owner{Worktree: worktree, Branch: "feat/" + filepath.Base(worktree), Project: filepath.FromSlash("C:/src/app")}
	}
	for _, m := range members {
		g.PrivateBytes += m.PrivateBytes
	}
	return g
}

func ctx() Context {
	return Context{Now: now, CwdWorktree: filepath.FromSlash("C:/src/app"), Protected: map[int32]bool{9999: true}}
}

type fakeKiller struct {
	live    map[int32]int64
	killed  []int32
	killErr map[int32]error
	onKill  func(pid int32)
}

func newKiller(groups ...model.Group) *fakeKiller {
	k := &fakeKiller{live: map[int32]int64{}, killErr: map[int32]error{}}
	for _, g := range groups {
		for _, m := range g.Members {
			k.live[m.Pid] = m.Created
		}
	}
	return k
}

func (k *fakeKiller) Kill(pid int32, created int64) error {
	c, ok := k.live[pid]
	if !ok {
		return ErrGone
	}
	if c != created {
		return &ReusedError{Created: c}
	}
	if err := k.killErr[pid]; err != nil {
		return err
	}
	k.killed = append(k.killed, pid)
	delete(k.live, pid)
	if k.onKill != nil {
		k.onKill(pid)
	}
	return nil
}

func pids(ps []model.Process) []int32 {
	out := make([]int32, len(ps))
	for i, p := range ps {
		out[i] = p.Pid
	}
	return out
}

func TestMatchByPidAndPort(t *testing.T) {
	a := group(model.Active, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1))
	a.Ports = []uint32{3000}
	b := group(model.Active, wtB, time.Hour, proc(30, 1, 1))
	groups := []model.Group{a, b}

	plan, err := MakePlan(groups, Options{Target: ByPid, Pid: 21}, ctx())
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Group.Root != 20 {
		t.Fatalf("pid of a member should target its whole group: %+v %v", plan, err)
	}
	plan, err = MakePlan(groups, Options{Target: ByPort, Port: 3000}, ctx())
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Group.Root != 20 {
		t.Fatalf("port: %+v %v", plan, err)
	}
	for _, opt := range []Options{{Target: ByPid, Pid: 77}, {Target: ByPort, Port: 1}, {Target: AllOrphaned}, {Target: AllStale}} {
		if _, err := MakePlan(groups, opt, ctx()); !errors.Is(err, ErrNoMatch) {
			t.Errorf("%+v: want ErrNoMatch, got %v", opt, err)
		}
	}
}

func TestBulkTargetsSelectByState(t *testing.T) {
	groups := []model.Group{
		group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)),
		group(model.Stale, wtB, time.Hour, proc(30, 1, 1)),
		group(model.Active, wtB, time.Hour, proc(40, 1, 1)),
	}
	for target, root := range map[Target]int32{AllOrphaned: 20, AllStale: 30} {
		plan, err := MakePlan(groups, Options{Target: target}, ctx())
		if err != nil || len(plan.Items) != 1 || plan.Items[0].Group.Root != root {
			t.Fatalf("target %d: %+v %v", target, plan.Items, err)
		}
	}
}

func TestHardBlocks(t *testing.T) {
	cases := []struct {
		name string
		g    model.Group
		want string
	}{
		{"own worktree", group(model.Orphaned, filepath.FromSlash("C:/src/app"), time.Hour, proc(20, 1, 1)), "worktree hobb is running in"},
		{"unattributed", group(model.Orphaned, "", time.Hour, proc(20, 1, 1)), "unattributed"},
		{"contains hobb itself", group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(9999, 20, 1)), "pid 9999"},
		{"contains an ancestor", group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1)), "pid 21"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cx := ctx()
			cx.Protected[21] = true
			plan, err := MakePlan([]model.Group{c.g}, Options{Target: AllOrphaned, Yes: true, OlderThan: time.Hour / 2}, cx)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan.Items[0].Blocked, c.want) || len(plan.Killable()) != 0 {
				t.Fatalf("blocked %q, want %q", plan.Items[0].Blocked, c.want)
			}

			var out, errOut bytes.Buffer
			k := newKiller(c.g)
			code := Run([]model.Group{c.g}, Options{Target: AllOrphaned, Yes: true, OlderThan: time.Hour / 2}, cx,
				Env{Stdout: &out, Stderr: &errOut, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
			if code != 1 || len(k.killed) != 0 {
				t.Fatalf("exit %d killed %v, want 1 and nothing", code, k.killed)
			}
			if !strings.Contains(out.String(), "BLOCKED") || !strings.Contains(out.String(), "every targeted group is blocked") {
				t.Fatalf("plan output:\n%s", out.String())
			}
		})
	}
}

// Another spelling is the same worktree on Windows and another one elsewhere.
func TestOwnWorktreeInAnotherSpelling(t *testing.T) {
	g := group(model.Orphaned, filepath.FromSlash("c:/SRC/app"), time.Hour, proc(20, 1, 1))
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllOrphaned, Yes: true, OlderThan: time.Hour / 2}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	blocked := strings.Contains(plan.Items[0].Blocked, "worktree hobb is running in")
	if runtime.GOOS == "windows" {
		if !blocked || len(plan.Killable()) != 0 {
			t.Fatalf("not blocked: %q", plan.Items[0].Blocked)
		}
	} else if blocked || len(plan.Killable()) != 1 {
		t.Fatalf("a different folder is blocked: %q", plan.Items[0].Blocked)
	}
}

func TestBlockedGroupSparesOnlyItself(t *testing.T) {
	ok := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	bad := group(model.Orphaned, "", time.Hour, proc(30, 1, 1))
	k := newKiller(ok, bad)
	var out bytes.Buffer
	code := Run([]model.Group{ok, bad}, Options{Target: AllOrphaned, Yes: true, OlderThan: 10 * time.Minute}, ctx(),
		Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 0 || !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
	}
}

func TestProtectedWalksAncestorsAndStopsAtRecycledPid(t *testing.T) {
	procs := []model.ProcInfo{
		{Pid: 1, PPid: 0, Created: 1},
		{Pid: 5, PPid: 1, Created: 5},
		{Pid: 7, PPid: 5, Created: 7},
		{Pid: 50, PPid: 40, Created: 50},
		// 40 is a recycled pid: created after the process that names it as
		// parent, so it is not an ancestor.
		{Pid: 40, PPid: 7, Created: 60},
		{Pid: 99, PPid: 7, Created: 99},
	}
	got := Protected(procs, 99)
	for _, p := range []int32{99, 7, 5, 1} {
		if !got[p] {
			t.Errorf("pid %d should be protected", p)
		}
	}
	if len(got) != 4 {
		t.Errorf("protected %v", got)
	}
	if got := Protected(procs, 50); got[40] || len(got) != 1 {
		t.Errorf("recycled parent must not be protected: %v", got)
	}
}

func TestYesRefusedForBulkWithoutOlderThan(t *testing.T) {
	orphan := group(model.Orphaned, wtA, 2*time.Hour, proc(20, 1, 1))
	stale := group(model.Stale, wtB, 2*time.Hour, proc(30, 1, 1))
	groups := []model.Group{orphan, stale}
	cases := []struct {
		name    string
		opt     Options
		refused bool
	}{
		{"orphaned --yes", Options{Target: AllOrphaned, Yes: true}, true},
		{"stale --yes", Options{Target: AllStale, Yes: true}, true},
		{"orphaned --yes --older-than 9m", Options{Target: AllOrphaned, Yes: true, OlderThan: 9 * time.Minute}, true},
		{"orphaned --yes --older-than 10m", Options{Target: AllOrphaned, Yes: true, OlderThan: 10 * time.Minute}, false},
		{"stale --yes --older-than 1h", Options{Target: AllStale, Yes: true, OlderThan: time.Hour}, false},
		{"orphaned interactive", Options{Target: AllOrphaned}, false},
		{"orphaned --yes --dry-run", Options{Target: AllOrphaned, Yes: true, DryRun: true}, false},
		{"pid --yes", Options{Target: ByPid, Pid: 20, Yes: true}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := MakePlan(groups, c.opt, ctx())
			if err != nil {
				t.Fatal(err)
			}
			if (plan.Refused != "") != c.refused {
				t.Fatalf("refused %q, want refused=%v", plan.Refused, c.refused)
			}
		})
	}

	k := newKiller(orphan)
	var out, errOut bytes.Buffer
	code := Run(groups, Options{Target: AllOrphaned, Yes: true}, ctx(),
		Env{Stdout: &out, Stderr: &errOut, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 1 || len(k.killed) != 0 || !strings.Contains(errOut.String(), "--older-than") {
		t.Fatalf("exit %d killed %v stderr %q", code, k.killed, errOut.String())
	}
	if !strings.Contains(out.String(), "[1] orphaned") {
		t.Fatalf("plan should still be printed before the refusal:\n%s", out.String())
	}
}

func TestOlderThanFilters(t *testing.T) {
	old := group(model.Orphaned, wtA, 2*time.Hour, proc(20, 1, 1))
	young := group(model.Orphaned, wtB, 5*time.Minute, proc(30, 1, 1))
	unknown := group(model.Orphaned, wtB, 0, proc(40, 1, 1))
	unknown.StartedAt = time.Time{}
	plan, err := MakePlan([]model.Group{old, young, unknown}, Options{Target: AllOrphaned, OlderThan: time.Hour}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 1 || plan.Items[0].Group.Root != 20 {
		t.Fatalf("items %+v", plan.Items)
	}
	if _, err := MakePlan([]model.Group{young}, Options{Target: ByPid, Pid: 30, OlderThan: time.Hour}, ctx()); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("young pid target with --older-than: %v", err)
	}
	plan, err = MakePlan([]model.Group{unknown}, Options{Target: AllOrphaned}, ctx())
	if err != nil || plan.Items[0].AgeKnown {
		t.Fatalf("unknown age without --older-than should still be planned, age unknown: %+v %v", plan.Items, err)
	}
}

func TestKillOrderDeepestFirstRootLast(t *testing.T) {
	// 20 -> 21 -> 23 -> 24, 20 -> 22
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1), proc(22, 20, 1), proc(23, 21, 1), proc(24, 23, 1))
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pids(plan.Items[0].Order), []int32{24, 23, 22, 21, 20}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	k := newKiller(g)
	Execute(plan, k)
	if !slices.Equal(k.killed, []int32{24, 23, 22, 21, 20}) {
		t.Fatalf("killed in order %v", k.killed)
	}
}

func TestPidReuseAndGoneAreSkipped(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1), proc(22, 20, 1), proc(23, 20, 1), proc(24, 20, 1))
	g.Members[4].Created = 0
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	k := newKiller(g)
	k.live[21] = 999_999 // recycled since the snapshot
	delete(k.live, 22)   // exited since the snapshot
	k.killErr[23] = errors.New("access is denied")
	res := Execute(plan, k)
	if !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("killed %v, want only the root", k.killed)
	}
	why := map[int32]string{}
	for _, s := range res[0].Skipped {
		why[s.Pid] = s.Reason
	}
	for pid, want := range map[int32]string{21: "pid reused", 22: "already gone", 23: "access is denied", 24: "pid reuse cannot be ruled out"} {
		if !strings.Contains(why[pid], want) {
			t.Errorf("pid %d skip reason %q, want %q", pid, why[pid], want)
		}
	}
}

func TestSweepKillsOnlyChildrenSpawnedDuringTheKill(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1))
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	since := time.UnixMilli(50_000)
	afterKill := time.Now().Add(time.Hour).UnixMilli()
	late := []model.ProcInfo{
		{Pid: 30, PPid: 20, Name: "worker.exe", Created: 60_000},
		{Pid: 31, PPid: 30, Name: "worker.exe", Created: 61_000},
		// Alive at snapshot time and left out of the group on purpose.
		{Pid: 32, PPid: 20, Name: "other.exe", Created: 40_000},
		{Pid: 33, PPid: 99, Name: "unrelated.exe", Created: 60_000},
		// Created after 21 died: its parent is whatever recycled pid 21.
		{Pid: 34, PPid: 21, Name: "stranger.exe", Created: afterKill},
		{Pid: 35, PPid: 20, Name: "unreadable.exe"},
	}
	k := newKiller(g)
	for _, p := range late {
		k.live[p.Pid] = p.Created
	}
	list := func() ([]model.ProcInfo, error) {
		var out []model.ProcInfo
		for _, p := range late {
			if _, ok := k.live[p.Pid]; ok {
				out = append(out, p)
			}
		}
		return out, nil
	}
	res := Execute(plan, k)
	if err := Sweep(res, k, list, since); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.killed, []int32{21, 20, 30, 31}) {
		t.Fatalf("killed %v, want the group then its two late descendants", k.killed)
	}
	if got := pids(res[0].Killed); !slices.Equal(got, []int32{21, 20, 30, 31}) {
		t.Fatalf("result records %v, so the log would miss late children", got)
	}

	listErr := errors.New("access is denied")
	err = Sweep(Execute(plan, newKiller(g)), k, func() ([]model.ProcInfo, error) { return nil, listErr }, since)
	if !errors.Is(err, listErr) {
		t.Fatalf("a failed re-read must be reported, got %v", err)
	}
}

func TestSweepSparesChildBornDuringParentKill(t *testing.T) {
	cases := []struct {
		name    string
		created int64
	}{
		{"same millisecond as cutoff is ambiguous", 25_000},
		{"born later during kill", 27_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
			plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
			if err != nil {
				t.Fatal(err)
			}
			k := newKiller(g)
			current := int64(25_000)
			now := func() time.Time { return time.UnixMilli(current) }
			var late []model.ProcInfo
			spawned := false
			k.onKill = func(pid int32) {
				if pid != 20 || spawned {
					return
				}
				spawned = true
				// The old parent is dead; its pid is recycled and spawns a child
				// before Kill returns.
				current = tc.created
				late = []model.ProcInfo{{Pid: 50, PPid: 20, Name: "worker.exe", Created: tc.created}}
				k.live[50] = tc.created
				current = 29_000
			}
			list := func() ([]model.ProcInfo, error) {
				var out []model.ProcInfo
				for _, p := range late {
					if _, ok := k.live[p.Pid]; ok {
						out = append(out, p)
					}
				}
				return out, nil
			}
			out := Carry(plan, k, list, time.UnixMilli(24_000), filepath.Join(t.TempDir(), "kill.jsonl"), now)
			if out.SweepErr != nil {
				t.Fatal(out.SweepErr)
			}
			if !slices.Equal(k.killed, []int32{20}) {
				t.Fatalf("killed %v, want only the snapshot parent; a child of a recycled pid must be spared", k.killed)
			}
			if _, ok := k.live[50]; !ok {
				t.Fatal("child of the recycled parent pid was killed")
			}
		})
	}
}

func TestDryRunKillsNothing(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1))
	k := newKiller(g)
	logPath := filepath.Join(t.TempDir(), "k.jsonl")
	var out bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: AllOrphaned, DryRun: true}, ctx(),
		Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out, Interactive: true, Killer: k, LogPath: logPath})
	if code != 0 || len(k.killed) != 0 {
		t.Fatalf("exit %d killed %v", code, k.killed)
	}
	if strings.Contains(out.String(), "[y/N]") || !strings.Contains(out.String(), "dry run") {
		t.Fatalf("dry run must not prompt:\n%s", out.String())
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run wrote a log: %v", err)
	}
}

func TestNonTerminalRefusal(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	k := newKiller(g)
	var out, errOut bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx(),
		Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &errOut, Interactive: false, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 1 || len(k.killed) != 0 || !strings.Contains(errOut.String(), "not a terminal") {
		t.Fatalf("exit %d killed %v stderr %q", code, k.killed, errOut.String())
	}
}

func TestPrompt(t *testing.T) {
	for _, c := range []struct {
		answer string
		kills  bool
	}{{"y\n", true}, {"YES\r\n", true}, {"n\n", false}, {"\n", false}, {"", false}, {"yep\n", false}} {
		g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1))
		k := newKiller(g)
		var out bytes.Buffer
		code := Run([]model.Group{g}, Options{Target: AllOrphaned}, ctx(),
			Env{Stdin: strings.NewReader(c.answer), Stdout: &out, Stderr: &out, Interactive: true, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
		if !strings.Contains(out.String(), "Kill 1 groups (2 processes)? [y/N]") {
			t.Fatalf("prompt missing:\n%s", out.String())
		}
		if (len(k.killed) == 2) != c.kills || (code == 0) != c.kills {
			t.Fatalf("answer %q: exit %d killed %v", c.answer, code, k.killed)
		}
	}
}

func TestPlanShowsEverything(t *testing.T) {
	g := group(model.Orphaned, wtA, 3*time.Minute, proc(20, 1, 100), proc(21, 20, 50))
	g.Agent = "claude"
	g.Ports = []uint32{3000}
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllOrphaned, DryRun: true}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WritePlan(&out, plan); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[1] orphaned  AGE 3m", "WARNING: younger than 10m", "reason:   no live terminal",
		"owner:    " + wtA + " @ feat/a (via cwd)", "agent:    claude", "private:  150 MB", "ports:    3000",
		"command:  node server.js --port 3000", "pids:     21 node.exe, 20 node.exe (kill order, root 20 last)",
		"total: 1 groups to kill (2 processes, 150 MB private); 0 blocked",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("plan missing %q:\n%s", want, out.String())
		}
	}
}

func TestLogLine(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 100), proc(21, 20, 50), proc(22, 20, 7))
	k := newKiller(g)
	delete(k.live, 22)
	logPath := filepath.Join(t.TempDir(), "nested", "k.jsonl")
	var out bytes.Buffer
	for range 2 {
		k.live[20], k.live[21] = 20_000, 21_000
		code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20, Yes: true}, ctx(),
			Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one appended line per run, got %d:\n%s", len(lines), raw)
	}
	var e map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"time", "root", "killed", "skipped", "worktree", "branch", "command", "state", "reasons", "privateBytes"} {
		if _, ok := e[key]; !ok {
			t.Errorf("log line missing %q: %s", key, lines[0])
		}
	}
	entries, bad, err := ReadLog(logPath)
	if err != nil || len(bad) != 0 || len(entries) != 2 {
		t.Fatalf("read back: %v %v %d", err, bad, len(entries))
	}
	got := entries[0]
	if got.Root != 20 || !slices.Equal(got.Killed, []int32{21, 20}) || got.Worktree != wtA || got.Branch != "feat/a" ||
		got.State != model.Orphaned || len(got.Reasons) != 1 || got.Command != "node" ||
		got.PrivateBytes != 150<<20 || got.Time.IsZero() {
		t.Fatalf("entry %+v", got)
	}
	if len(got.Skipped) != 1 || got.Skipped[0].Pid != 22 || got.Skipped[0].Reason != "already gone" {
		t.Fatalf("skipped %+v", got.Skipped)
	}
	var shown bytes.Buffer
	if err := WriteLog(&shown, entries); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown.String(), "root 20  killed [21 20]") || !strings.Contains(shown.String(), "skipped 22: already gone") {
		t.Fatalf("log view:\n%s", shown.String())
	}
}

func TestLogFailureIsLoudButKillStands(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	k := newKiller(g)
	// A directory where the log file should be makes the append fail.
	logPath := t.TempDir()
	var out, errOut bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20, Yes: true}, ctx(),
		Env{Stdout: &out, Stderr: &errOut, Killer: k, LogPath: logPath})
	if code != 1 || !slices.Equal(k.killed, []int32{20}) || !strings.Contains(errOut.String(), "NOT logged") {
		t.Fatalf("exit %d killed %v stderr %q", code, k.killed, errOut.String())
	}
}

func TestNoGroupLoggedWhenNothingKilled(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	k := newKiller()
	logPath := filepath.Join(t.TempDir(), "k.jsonl")
	var out bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20, Yes: true}, ctx(),
		Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
	if code != 1 || !strings.Contains(out.String(), "skipped 20: already gone") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("log written for a group with no kills: %v", err)
	}
}

func TestLogPathOverride(t *testing.T) {
	t.Setenv(LogEnv, `C:\x\k.jsonl`)
	if p, err := LogPath(); err != nil || p != `C:\x\k.jsonl` {
		t.Fatalf("%q %v", p, err)
	}
	t.Setenv(LogEnv, "")
	t.Setenv("HOBB_HOME", "")
	t.Setenv("LOCALAPPDATA", `C:\Users\me\AppData\Local`)
	if p, err := LogPath(); err != nil || p != filepath.Join(`C:\Users\me\AppData\Local`, "hobb", "kills.jsonl") {
		t.Fatalf("%q %v", p, err)
	}
}

func TestOrphanedSparesDetached(t *testing.T) {
	groups := []model.Group{
		group(model.Detached, wtA, time.Hour, proc(20, 1, 1)),
		group(model.Orphaned, wtB, time.Hour, proc(30, 1, 1)),
	}
	plan, err := MakePlan(groups, Options{Target: AllOrphaned}, ctx())
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Group.Root != 30 {
		t.Fatalf("--orphaned should match only the orphaned group: %+v %v", plan.Items, err)
	}
}

func TestStaleTargetsMergedButKillsOnlyOrphaned(t *testing.T) {
	groups := []model.Group{
		merged(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))),
		merged(group(model.Detached, wtA, time.Hour, proc(30, 1, 1))),
		group(model.Stale, wtB, time.Hour, proc(40, 1, 1)),
		group(model.Orphaned, wtB, time.Hour, proc(50, 1, 1)),
	}
	plan, err := MakePlan(groups, Options{Target: AllStale}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	want := map[int32]string{20: "", 30: "pwsh (pid 77)", 40: "launcher is still live"}
	if len(plan.Items) != len(want) {
		t.Fatalf("matched %d groups, want %d (unmerged orphan excluded)", len(plan.Items), len(want))
	}
	for _, it := range plan.Items {
		w, ok := want[it.Group.Root]
		if !ok || (w == "") != (it.Blocked == "") || !strings.Contains(it.Blocked, w) {
			t.Errorf("root %d blocked %q, want containing %q", it.Group.Root, it.Blocked, w)
		}
	}
}

func TestDetachedByPidIsNotBlockedButWarned(t *testing.T) {
	g := merged(group(model.Detached, wtA, time.Hour, proc(20, 1, 1)))
	for _, opt := range []Options{{Target: ByPid, Pid: 20}, {Target: ByPort, Port: 3000}} {
		g.Ports = []uint32{3000}
		plan, err := MakePlan([]model.Group{g}, opt, ctx())
		if err != nil || plan.Items[0].Blocked != "" {
			t.Fatalf("%+v: %+v %v", opt, plan.Items, err)
		}
		var out bytes.Buffer
		if err := WritePlan(&out, plan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "WARNING: detached") {
			t.Fatalf("plan lacks the detached warning:\n%s", out.String())
		}
	}
}

func merged(g model.Group) model.Group {
	g.Merged = true
	return g
}
