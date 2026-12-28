package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

type fakeClaims map[[2]int64]model.Claim

func (f fakeClaims) ClaimOn(root int32, created int64) (model.Claim, bool) {
	c, ok := f[[2]int64{int64(root), created}]
	return c, ok
}

var until = time.Date(2026, 11, 14, 16, 0, 0, 0, time.Local)

var (
	keep    = model.Claim{Verdict: model.Keep, By: "alice", Until: until}
	release = model.Claim{Verdict: model.Release, By: "bob"}
)

// hostDetached is a server whose launcher is gone while a shell sits in its
// worktree: detached on a guess.
func hostDetached() *fakeSnap {
	s := &fakeSnap{self: 9999}
	s.add(30, 0, "pwsh.exe", wtA, "")
	s.add(40, 35, "node.exe", wtA, "node server.js", 3000)
	return s
}

func TestKeepAddsReasonAndKeepsState(t *testing.T) {
	g := only(t, BuildWith(hostDetached(), newGit(), nil, fakeClaims{{40, 40}: keep}))
	if g.State != model.Detached || g.Claim == nil || g.Claim.By != "alice" {
		t.Fatalf("got %s %+v", g.State, g.Claim)
	}
	if last := g.Reasons[len(g.Reasons)-1]; last != "kept by alice until 2026-11-14 16:00" {
		t.Fatalf("reason %q", last)
	}
}

func TestReleaseOverridesWorktreeGuess(t *testing.T) {
	g := only(t, BuildWith(hostDetached(), newGit(), nil, fakeClaims{{40, 40}: release}))
	if g.State != model.Orphaned || g.Reasons[0] != "released by bob" {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestReleaseOverridesLiveSession(t *testing.T) {
	sess := fakeSessions{{40, 40}: {ID: sid, Agent: "claude", AgentPid: 12, AgentCreated: 12}}
	g := only(t, BuildWith(sessionSnap(), newGit(), sess, fakeClaims{{40, 40}: release}))
	if g.State != model.Orphaned || g.Reasons[0] != "released by bob" || g.Session != sid {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestReleaseNeverOverridesLiveLauncher(t *testing.T) {
	s := hosted()
	s.add(20, 11, "node.exe", wtA, "node server.js", 3000)
	g := only(t, BuildWith(s, newGit(), nil, fakeClaims{{20, 20}: release}))
	if g.State != model.Active || !strings.Contains(g.Reasons[len(g.Reasons)-1], "launcher is still live") {
		t.Fatalf("got %s %v", g.State, g.Reasons)
	}
}

func TestClaimNeedsRootCreationTime(t *testing.T) {
	g := only(t, BuildWith(hostDetached(), newGit(), nil, fakeClaims{{40, 39}: release}))
	if g.State != model.Detached || g.Claim != nil {
		t.Fatalf("recycled pid took the release: %s %+v", g.State, g.Claim)
	}
}

func TestOpenInquiryOnlyLeavesStateAlone(t *testing.T) {
	g := only(t, BuildWith(hostDetached(), newGit(), nil, fakeClaims{{40, 40}: {Inquiry: "a1b2c3"}}))
	if g.State != model.Detached || g.Claim == nil || g.Claim.Inquiry != "a1b2c3" || len(g.Reasons) != 1 {
		t.Fatalf("got %s %+v %v", g.State, g.Claim, g.Reasons)
	}
}

func TestReleaseRecordsTheStateItOverrode(t *testing.T) {
	g := only(t, BuildWith(hostDetached(), newGit(), nil, fakeClaims{{40, 40}: release}))
	if g.Claim.Overrode != model.Detached {
		t.Fatalf("overrode %q", g.Claim.Overrode)
	}
}
