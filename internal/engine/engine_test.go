package engine

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

type fakeProc struct {
	info   model.ProcInfo
	detail model.Detail
	ports  []uint32
}

type fakeSnap struct {
	procs []fakeProc
	self  int32
	// detailQs counts Detail reads per pid, to prove host cwds are read lazily.
	detailQs map[int32]int
}

func (f *fakeSnap) Processes() []model.ProcInfo {
	out := make([]model.ProcInfo, len(f.procs))
	for i, p := range f.procs {
		out[i] = p.info
	}
	return out
}

func (f *fakeSnap) Detail(pid int32) model.Detail {
	if f.detailQs == nil {
		f.detailQs = map[int32]int{}
	}
	f.detailQs[pid]++
	for _, p := range f.procs {
		if p.info.Pid == pid {
			return p.detail
		}
	}
	return model.Detail{}
}

func (f *fakeSnap) Ports() map[int32][]uint32 {
	out := map[int32][]uint32{}
	for _, p := range f.procs {
		if len(p.ports) > 0 {
			out[p.info.Pid] = p.ports
		}
	}
	return out
}

func (f *fakeSnap) Self() int32 { return f.self }

// add appends a process created at its pid's tick, so a parent added with a
// smaller pid is always older than its child unless created says otherwise.
func (f *fakeSnap) add(pid, ppid int32, name, cwd, cmdline string, ports ...uint32) *fakeProc {
	f.procs = append(f.procs, fakeProc{
		info:   model.ProcInfo{Pid: pid, PPid: ppid, Name: name, Created: int64(pid)},
		detail: model.Detail{Cwd: cwd, Cmdline: cmdline, PrivateBytes: uint64(pid) << 20},
		ports:  ports,
	})
	return &f.procs[len(f.procs)-1]
}

type fakeGit struct {
	owners  []model.Owner
	merged  map[string]bool
	mergeQs map[string]int
}

func (g *fakeGit) Owner(path string) (*model.Owner, error) {
	var best *model.Owner
	for i, o := range g.owners {
		p, w := strings.ToLower(path), strings.ToLower(o.Worktree)
		if (p == w || strings.HasPrefix(p, w+string(filepath.Separator))) && (best == nil || len(o.Worktree) > len(best.Worktree)) {
			best = &g.owners[i]
		}
	}
	return best, nil
}

func (g *fakeGit) Merged(o model.Owner) (bool, string, error) {
	if g.mergeQs == nil {
		g.mergeQs = map[string]int{}
	}
	g.mergeQs[o.Worktree]++
	return g.merged[o.Worktree], "origin/main", nil
}

var (
	proj  = filepath.FromSlash("C:/src/app")
	wtA   = filepath.FromSlash("C:/src/app-wt/a")
	wtB   = filepath.FromSlash("C:/src/app-wt/b")
	other = filepath.FromSlash("C:/src/other")
)

func newGit() *fakeGit {
	return &fakeGit{
		owners: []model.Owner{
			{Worktree: proj, Branch: "main", Project: proj, Main: true},
			{Worktree: wtA, Branch: "feat/a", Project: proj},
			{Worktree: wtB, Branch: "feat/b", Project: proj},
			{Worktree: other, Branch: "main", Project: other, Main: true},
		},
		merged: map[string]bool{},
	}
}

// hosted gives a process a live terminal parent so state tests isolate the
// rule under test.
func hosted() *fakeSnap {
	s := &fakeSnap{self: 9999}
	s.add(1, 0, "explorer.exe", "", "")
	s.add(10, 1, "WindowsTerminal.exe", "", "")
	s.add(11, 10, "pwsh.exe", "", "")
	return s
}

func only(t *testing.T, r Result) model.Group {
	t.Helper()
	if len(r.Groups) != 1 {
		t.Fatalf("want 1 group, got %d: %+v", len(r.Groups), r.Groups)
	}
	return r.Groups[0]
}

func worktree(g model.Group) string {
	if g.Owner == nil {
		return ""
	}
	return g.Owner.Worktree
}

func TestAttributionByCwd(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", filepath.Join(wtA, "web"), `node C:\tools\next\dist\bin\next dev`, 3000)
	g := only(t, Build(s, newGit(), nil))
	if worktree(g) != wtA || g.OwnerVia != "cwd" {
		t.Fatalf("got %q via %q", worktree(g), g.OwnerVia)
	}
}

func TestAttributionCmdlineFallbackWhenCwdOutsideRepo(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", `C:\Users\me`, `node "`+filepath.Join(wtB, "server.js")+`"`, 3000)
	g := only(t, Build(s, newGit(), nil))
	if worktree(g) != wtB || g.OwnerVia != "cmdline" {
		t.Fatalf("got %q via %q", worktree(g), g.OwnerVia)
	}
}

func TestAttributionCmdlineVersusCwd(t *testing.T) {
	cases := []struct {
		name, cmdPath, want, via string
	}{
		{"different worktree of same project wins", filepath.Join(wtB, "server.py"), wtB, "cmdline"},
		{"same worktree keeps cwd", filepath.Join(proj, "server.py"), proj, "cwd"},
		{"different project keeps cwd", filepath.Join(other, "server.py"), proj, "cwd"},
	}
	nested := filepath.FromSlash("C:/src/app/.claude/worktrees/n")
	t.Run("enclosing checkout does not win over nested worktree cwd", func(t *testing.T) {
		s := hosted()
		s.add(20, 11, "node.exe", filepath.Join(nested, "web"), `node "`+filepath.Join(proj, "node_modules", "vitest", "vitest.mjs")+`" run`, 8000)
		git := newGit()
		git.owners = append(git.owners, model.Owner{Worktree: nested, Branch: "feat/n", Project: proj})
		g := only(t, Build(s, git, nil))
		if worktree(g) != nested || g.OwnerVia != "cwd" {
			t.Fatalf("got %q via %q", worktree(g), g.OwnerVia)
		}
	})
	t.Run("nested worktree named from main checkout cwd wins", func(t *testing.T) {
		s := hosted()
		s.add(20, 11, "python.exe", proj, `python `+filepath.Join(nested, "server.py"), 8000)
		git := newGit()
		git.owners = append(git.owners, model.Owner{Worktree: nested, Branch: "feat/n", Project: proj})
		g := only(t, Build(s, git, nil))
		if worktree(g) != nested || g.OwnerVia != "cmdline" {
			t.Fatalf("got %q via %q", worktree(g), g.OwnerVia)
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := hosted()
			s.add(20, 11, "python.exe", proj, `python `+c.cmdPath, 8000)
			g := only(t, Build(s, newGit(), nil))
			if worktree(g) != c.want || g.OwnerVia != c.via {
				t.Fatalf("got %q via %q, want %q via %q", worktree(g), g.OwnerVia, c.want, c.via)
			}
		})
	}
}

func TestOrphanViaDeadParent(t *testing.T) {
	s := &fakeSnap{self: 9999}
	s.add(20, 15, "node.exe", wtA, "node server.js", 3000)
	g := only(t, Build(s, newGit(), nil))
	if g.State != model.Orphaned || len(g.Reasons) != 1 || !strings.Contains(g.Reasons[0], "parent gone") {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestOrphanViaRecycledPid(t *testing.T) {
	s := hosted()
	child := s.add(20, 30, "node.exe", wtA, "node server.js", 3000)
	child.info.Created = 5
	s.add(30, 11, "pwsh.exe", "", "")
	g := only(t, Build(s, newGit(), nil))
	if g.State != model.Orphaned || !strings.Contains(g.Reasons[0], "pid reused") {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestActiveViaLiveHost(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	g := only(t, Build(s, newGit(), nil))
	if g.State != model.Active || len(g.Reasons) != 0 || g.Agent != "" {
		t.Fatalf("got %s %v agent %q", g.State, g.Reasons, g.Agent)
	}
}

func TestAgentAboveFirstShell(t *testing.T) {
	s := hosted()
	s.add(12, 11, "claude.exe", "", "")
	s.add(13, 12, "bash.exe", "", "")
	s.add(20, 13, "node.exe", wtA, "node server.js", 3000)
	g := only(t, Build(s, newGit(), nil))
	if g.Agent != "claude" || g.State != model.Active {
		t.Fatalf("got agent %q state %s chain %v", g.Agent, g.State, g.Chain)
	}
}

func TestWrapperChainIsOneGroup(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, `node C:\npm\npm-cli.js run dev`)
	s.add(21, 20, "cmd.exe", wtA, `C:\Windows\system32\cmd.exe /d /s /c next dev`)
	s.add(22, 21, "node.exe", wtA, `node C:\next\bin\next dev`, 3000)
	s.add(23, 22, "node.exe", wtA, `node C:\next\server.js`, 3000, 3001)
	g := only(t, Build(s, newGit(), nil))
	if g.Root != 20 || g.Command != `node C:\npm\npm-cli.js run dev` {
		t.Fatalf("root %d command %q", g.Root, g.Command)
	}
	if want := uint64(20+21+22+23) << 20; g.PrivateBytes != want {
		t.Fatalf("private %d, want %d", g.PrivateBytes, want)
	}
	if !slices.Equal(g.Ports, []uint32{3000, 3001}) {
		t.Fatalf("ports %v", g.Ports)
	}
	var pids []int32
	for _, m := range g.Members {
		pids = append(pids, m.Pid)
	}
	if !slices.Equal(pids, []int32{20, 21, 22, 23}) {
		t.Fatalf("members %v", pids)
	}
}

func TestInteractiveCmdIsHostNotMember(t *testing.T) {
	s := &fakeSnap{self: 9999}
	s.add(11, 5, "cmd.exe", wtA, `"C:\Windows\system32\cmd.exe"`)
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	g := only(t, Build(s, newGit(), nil))
	if g.Root != 20 || len(g.Members) != 1 {
		t.Fatalf("interactive cmd joined the group: root %d members %d", g.Root, len(g.Members))
	}
	// The cmd's own parent is gone, but a live interactive shell above the
	// root is what keeps the group active.
	if g.State != model.Active {
		t.Fatalf("got %s %v, want active under a live cmd shell", g.State, g.Reasons)
	}
}

func TestCmdSlashCIsWrapperEitherCase(t *testing.T) {
	for _, flag := range []string{"/c", "/C"} {
		s := hosted()
		s.add(20, 11, "cmd.exe", wtA, `C:\Windows\system32\cmd.exe /d /s `+flag+` "next dev"`)
		s.add(21, 20, "node.exe", wtA, "node next dev", 3000)
		if g := only(t, Build(s, newGit(), nil)); g.Root != 20 {
			t.Fatalf("%s: root %d, want the cmd wrapper 20", flag, g.Root)
		}
	}
}

func TestAgentCLIOnNodeIsHost(t *testing.T) {
	cases := []struct{ cmdline, agent string }{
		{`node C:\Users\me\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`, "claude"},
		{`node --no-warnings "C:\tools\claude-code\cli.js" --resume`, "claude"},
		{`bun C:\Users\me\.bun\install\global\node_modules\opencode-ai\bin\opencode`, "opencode"},
		{`node C:\npm\node_modules\@openai\codex\bin\codex.js`, "codex"},
	}
	for _, c := range cases {
		s := &fakeSnap{self: 9999}
		s.add(12, 5, "node.exe", wtA, c.cmdline)
		s.add(20, 12, "node.exe", wtA, "node server.js", 3000)
		r := Build(s, newGit(), nil)
		g := only(t, r)
		if g.Root != 20 || len(g.Members) != 1 {
			t.Fatalf("%s: agent joined group: root %d members %d", c.cmdline, g.Root, len(g.Members))
		}
		if g.State != model.Active || g.Agent != c.agent {
			t.Fatalf("%s: got %s agent %q, want active agent %q", c.cmdline, g.State, g.Agent, c.agent)
		}
	}
}

func TestAgentNameInArgumentIsNotAgent(t *testing.T) {
	s := &fakeSnap{self: 9999}
	s.add(20, 5, "node.exe", wtA, "node server.js --label codex", 3000)
	g := only(t, Build(s, newGit(), nil))
	if g.Root != 20 || g.Agent != "" || g.State != model.Orphaned {
		t.Fatalf("got root %d agent %q state %s", g.Root, g.Agent, g.State)
	}
}

func TestStartedAtIsRootCreation(t *testing.T) {
	s := hosted()
	root := s.add(20, 11, "node.exe", wtA, "node a.js", 3000)
	root.info.Created = 1_700_000_000_500
	s.add(21, 20, "node.exe", wtA, "node b.js").info.Created = 1_700_000_001_000
	g := only(t, Build(s, newGit(), nil))
	if want := time.UnixMilli(1_700_000_000_000); !g.StartedAt.Equal(want) {
		t.Fatalf("startedAt %v, want %v", g.StartedAt, want)
	}
}

func TestDifferentOwnerSplitsGroup(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node a.js", 3000)
	s.add(21, 20, "node.exe", wtB, "node b.js", 3001)
	if r := Build(s, newGit(), nil); len(r.Groups) != 2 {
		t.Fatalf("want 2 groups, got %d", len(r.Groups))
	}
}

func TestStale(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	git := newGit()
	git.merged[wtA] = true
	g := only(t, Build(s, git, nil))
	if g.State != model.Stale || len(g.Reasons) != 1 || !strings.Contains(g.Reasons[0], "merged into origin/main") {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestMainCheckoutNeverStale(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", proj, "node server.js", 3000)
	git := newGit()
	git.merged[proj] = true
	if g := only(t, Build(s, git, nil)); g.State != model.Active || git.mergeQs[proj] != 0 {
		t.Fatalf("got %s, merge queries %d", g.State, git.mergeQs[proj])
	}
}

func TestOrphanedWinsOverStale(t *testing.T) {
	s := &fakeSnap{self: 9999}
	s.add(20, 15, "node.exe", wtA, "node server.js", 3000)
	git := newGit()
	git.merged[wtA] = true
	g := only(t, Build(s, git, nil))
	if g.State != model.Orphaned || len(g.Reasons) != 2 {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestDefaultFilterHidesActivePortless(t *testing.T) {
	s := hosted()
	s.add(12, 11, "code.exe", "", "")
	s.add(20, 12, "node.exe", wtA, "node tsserver.js")
	s.add(30, 11, "node.exe", wtB, "node server.js", 3000)
	s.add(40, 35, "node.exe", wtA, "node leftover.js")
	r := Build(s, newGit(), nil)
	if len(r.Groups) != 3 {
		t.Fatalf("want 3 groups, got %d", len(r.Groups))
	}
	var roots []int32
	for _, g := range Visible(r.Groups, false) {
		roots = append(roots, g.Root)
	}
	slices.Sort(roots)
	if !slices.Equal(roots, []int32{30, 40}) {
		t.Fatalf("visible roots %v, want [30 40]", roots)
	}
	if len(Visible(r.Groups, true)) != 3 {
		t.Fatal("--all should show every group")
	}
}

func TestByPortAndSelfExcluded(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	s.self = 20
	if r := Build(s, newGit(), nil); len(r.Groups) != 0 {
		t.Fatalf("self should be excluded, got %d groups", len(r.Groups))
	}
	s.self = 9999
	r := Build(s, newGit(), nil)
	if g, ok := ByPort(r.Groups, 3000); !ok || g.Root != 20 {
		t.Fatalf("ByPort 3000: %v %v", g.Root, ok)
	}
	if _, ok := ByPort(r.Groups, 1); ok {
		t.Fatal("ByPort 1 should miss")
	}
}

func TestDetached(t *testing.T) {
	cases := []struct {
		name, hostName, hostCwd string
		merged                  bool
		want                    model.State
	}{
		{"shell in worktree", "pwsh.exe", wtA, false, model.Detached},
		{"shell in subdir of worktree", "bash.exe", filepath.Join(wtA, "web"), false, model.Detached},
		{"agent in worktree", "claude.exe", wtA, false, model.Detached},
		{"deck in worktree", "deck.exe", wtA, false, model.Detached},
		{"shell in another worktree", "pwsh.exe", wtB, false, model.Orphaned},
		{"non-host in worktree", "notepad.exe", wtA, false, model.Orphaned},
		{"detached wins over stale", "pwsh.exe", wtA, true, model.Detached},
		{"orphaned wins over stale", "pwsh.exe", wtB, true, model.Orphaned},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &fakeSnap{self: 9999}
			s.add(30, 0, c.hostName, c.hostCwd, "")
			s.add(40, 35, "node.exe", wtA, "node server.js", 3000)
			git := newGit()
			git.merged[wtA] = c.merged
			g := only(t, Build(s, git, nil))
			if g.State != c.want || g.Merged != c.merged {
				t.Fatalf("got %s merged=%t %v, want %s merged=%t", g.State, g.Merged, g.Reasons, c.want, c.merged)
			}
			if c.want == model.Detached {
				name := baseName(c.hostName)
				if !strings.Contains(g.Reasons[0], model.LiveInWorktree+name+" (pid 30)") || !strings.Contains(g.Reasons[0], "parent gone") {
					t.Fatalf("reason %q should name %s (pid 30) and the gone launcher", g.Reasons[0], name)
				}
			}
		})
	}
}

func TestDetachedIgnoresHostInNestedWorktree(t *testing.T) {
	nested := filepath.Join(proj, ".claude", "worktrees", "n")
	s := &fakeSnap{self: 9999}
	s.add(30, 0, "pwsh.exe", nested, "")
	s.add(40, 35, "node.exe", proj, "node server.js", 3000)
	git := newGit()
	git.owners = append(git.owners, model.Owner{Worktree: nested, Branch: "feat/n", Project: proj})
	if g := only(t, Build(s, git, nil)); g.State != model.Orphaned {
		t.Fatalf("got %s %v, want orphaned: the shell works in the nested worktree", g.State, g.Reasons)
	}
}

func TestHostCwdsReadOnlyWhenOrphaned(t *testing.T) {
	s := hosted()
	s.add(30, 0, "pwsh.exe", wtA, "")
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	Build(s, newGit(), nil)
	if n := s.detailQs[30]; n != 0 {
		t.Fatalf("host cwd read %d times with nothing orphaned", n)
	}
	s.add(40, 35, "node.exe", wtB, "node leftover.js", 3001)
	Build(s, newGit(), nil)
	if n := s.detailQs[30]; n == 0 {
		t.Fatal("host cwd not read although a group was orphaned")
	}
}

func TestMergedWhateverState(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	s.add(40, 35, "node.exe", wtB, "node leftover.js", 3001)
	git := newGit()
	git.merged[wtA], git.merged[wtB] = true, true
	for _, g := range Build(s, git, nil).Groups {
		if !g.Merged {
			t.Fatalf("group %d (%s) not marked merged", g.Root, g.State)
		}
	}
}

func TestDetachedIsVisibleByDefault(t *testing.T) {
	g := model.Group{State: model.Detached}
	if len(Visible([]model.Group{g}, false)) != 1 {
		t.Fatal("detached portless group hidden by default")
	}
}

func TestBuildForPortMatchesFullGroups(t *testing.T) {
	s := &fakeSnap{}
	s.add(10, 1, "bash", proj, "bash")
	s.add(20, 10, "node", wtB, "node server", 3000)
	s.add(21, 20, "node", wtB, "node worker", 3001)
	s.add(30, 10, "node", wtA, "node server", 3000)
	s.add(40, 10, "node", proj, "node other", 4000)
	full := BuildWith(s, newGit(), nil, nil)
	for _, port := range []uint32{3000, 3001, 4000, 9999} {
		var want []model.Group
		for _, g := range full.Groups {
			if slices.Contains(g.Ports, port) {
				want = append(want, g)
			}
		}
		got := BuildForPort(s, newGit(), nil, nil, port)
		if !reflect.DeepEqual(got.Groups, append([]model.Group{}, want...)) {
			t.Fatalf("port %d: got %+v, want %+v", port, got.Groups, want)
		}
	}
}
