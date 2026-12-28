package engine

import (
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

type fakeSessions map[[2]int64]model.SessionFact

func (f fakeSessions) LaunchedBy(root int32, created int64) (model.SessionFact, bool) {
	s, ok := f[[2]int64{int64(root), created}]
	return s, ok
}

const sid = "ab12cd34-0000-4000-8000-000000000001"

// sessionSnap has a claude agent (pid 12) and an orphaned server (pid 40,
// created at tick 40) in its worktree.
func sessionSnap() *fakeSnap {
	s := hosted()
	s.add(12, 11, "node.exe", wtA, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`)
	s.add(40, 35, "node.exe", wtA, "node server.js", 3000)
	return s
}

func TestSessionGroupDetachedWhileAgentLive(t *testing.T) {
	sess := fakeSessions{{40, 40}: {ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12, Proven: true}}
	g := only(t, Build(sessionSnap(), newGit(), sess))
	if g.State != model.Detached || g.Session != sid || g.Agent != "claude" {
		t.Fatalf("got %s session %q agent %q %v", g.State, g.Session, g.Agent, g.Reasons)
	}
	if g.Reasons[0] != "launched by claude session ab12cd34, still live" || g.Reasons[1] != "launcher parent gone" {
		t.Fatalf("reason %q", g.Reasons[0])
	}
	// The host-in-worktree guess must not run over the exact evidence.
	for _, r := range g.Reasons {
		if strings.Contains(r, model.LiveInWorktree) {
			t.Fatalf("detach() also applied: %v", g.Reasons)
		}
	}
}

// An inferred session decides the state just as a proven one does; only the
// words differ, and what may be stopped without asking.
func TestInferredSessionGroupsSayTheyWereInferred(t *testing.T) {
	const live, ended = "inferred from worktree for claude session ab12cd34, still live", "inferred from worktree for claude session ab12cd34, which ended"
	for name, c := range map[string]struct {
		fact   model.SessionFact
		state  model.State
		reason string
	}{
		"live":              {model.SessionFact{ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12}, model.Detached, live},
		"ended":             {model.SessionFact{ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12, Ended: true}, model.Orphaned, ended},
		"agent gone":        {model.SessionFact{ID: sid, Agent: "claude", AgentPid: 77, AgentCreated: 77}, model.Orphaned, ended},
		"agent pid reused":  {model.SessionFact{ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 3}, model.Orphaned, ended},
		"agent never known": {model.SessionFact{ID: sid, Agent: "claude"}, model.Orphaned, ended},
	} {
		t.Run(name, func(t *testing.T) {
			g := only(t, Build(sessionSnap(), newGit(), fakeSessions{{40, 40}: c.fact}))
			if g.State != c.state || g.Session != sid || g.Agent != "claude" || g.SessionProven {
				t.Fatalf("got %s session %q agent %q proven %v", g.State, g.Session, g.Agent, g.SessionProven)
			}
			if g.Reasons[0] != c.reason || c.state == model.Detached && g.Reasons[1] != "launcher parent gone" {
				t.Fatalf("reasons %q", g.Reasons)
			}
			for _, r := range g.Reasons {
				if strings.Contains(r, model.LiveInWorktree) {
					t.Fatalf("detach() also applied: %v", g.Reasons)
				}
			}
		})
	}
}

func TestSessionGroupOrphanedOnceEndedOrAgentGone(t *testing.T) {
	cases := map[string]model.SessionFact{
		"ended":             {ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12, Ended: true, Proven: true},
		"agent gone":        {ID: sid, Agent: "claude", AgentPid: 77, AgentCreated: 77, Proven: true},
		"agent pid reused":  {ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 3, Proven: true},
		"agent never known": {ID: sid, Agent: "claude", Proven: true},
	}
	for name, fact := range cases {
		t.Run(name, func(t *testing.T) {
			g := only(t, Build(sessionSnap(), newGit(), fakeSessions{{40, 40}: fact}))
			if g.State != model.Orphaned || g.Session != sid || g.Reasons[0] != "its claude session ab12cd34 ended" {
				t.Fatalf("got %s %q %v", g.State, g.Session, g.Reasons)
			}
		})
	}
}

func TestSessionMatchNeedsRootAndCreationTime(t *testing.T) {
	sess := fakeSessions{{40, 39}: {ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12}}
	g := only(t, Build(sessionSnap(), newGit(), sess))
	if g.Session != "" || g.State != model.Detached || !strings.Contains(g.Reasons[0], model.LiveInWorktree) {
		t.Fatalf("recycled root pid inherited a session: %s %q %v", g.State, g.Session, g.Reasons)
	}
}

func TestSessionGroupWithLiveLauncher(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	live := fakeSessions{{20, 20}: {ID: sid, Agent: "claude", AgentPid: 11, AgentCreated: 11}}
	if g := only(t, Build(s, newGit(), live)); g.State != model.Active || g.Agent != "claude" || g.Session != sid {
		t.Fatalf("live launcher, live session: got %s agent %q", g.State, g.Agent)
	}
	ended := fakeSessions{{20, 20}: {ID: sid, Agent: "claude", AgentPid: 11, AgentCreated: 11, Ended: true}}
	if g := only(t, Build(s, newGit(), ended)); g.State != model.Orphaned {
		t.Fatalf("ended session: got %s", g.State)
	}
}

func TestSessionKeepsChainAgent(t *testing.T) {
	s := hosted()
	s.add(12, 11, "codex.exe", "", "")
	s.add(20, 12, "node.exe", wtA, "node server.js")
	sess := fakeSessions{{20, 20}: {ID: sid, Agent: "claude", AgentPid: 99, AgentCreated: 99}}
	if g := only(t, Build(s, newGit(), sess)); g.Agent != "codex" {
		t.Fatalf("agent %q, want the chain's codex", g.Agent)
	}
}

func TestAgentAncestor(t *testing.T) {
	s := hosted()
	s.add(12, 11, "node.exe", wtA, `node C:\npm\node_modules\@anthropic-ai\claude-code\cli.js`)
	s.add(13, 12, "bash.exe", wtA, "")
	s.add(14, 13, "hobb.exe", wtA, "hobb hook")
	p, agent, ok := AgentAncestor(s, 14)
	if !ok || p.Pid != 12 || agent != "claude" || p.Created != 12 {
		t.Fatalf("got %+v %q %t", p, agent, ok)
	}
	if _, _, ok := AgentAncestor(s, 11); ok {
		t.Fatal("found an agent above a plain shell")
	}
}
