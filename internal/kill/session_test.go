package kill

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

const sid = "ab12cd34-0000-4000-8000-000000000001"

func inSession(g model.Group, id string) model.Group {
	g.Session = id
	return g
}

func TestSessionTargetsItsGroupsInAnyState(t *testing.T) {
	groups := []model.Group{
		inSession(group(model.Active, wtA, time.Hour, proc(20, 1, 1)), sid),
		inSession(group(model.Detached, wtA, time.Minute, proc(30, 1, 1)), sid),
		inSession(group(model.Orphaned, wtB, time.Hour, proc(40, 1, 1)), "other"),
		group(model.Orphaned, wtA, time.Hour, proc(50, 1, 1)),
	}
	plan, err := MakePlan(groups, Options{Target: BySession, Session: sid}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	var roots []int32
	for _, it := range plan.Items {
		roots = append(roots, it.Group.Root)
	}
	if !slices.Equal(roots, []int32{20, 30}) {
		t.Fatalf("targeted %v", roots)
	}
	if _, err := MakePlan(groups, Options{Target: BySession, Session: "nobody"}, ctx()); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err %v", err)
	}
	// An empty session id must never match the groups no session recorded.
	if _, err := MakePlan(groups, Options{Target: BySession}, ctx()); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("empty id: %v", err)
	}
}

func TestSessionWaivesOwnWorktreeAndAgeRule(t *testing.T) {
	// Young, in the worktree hobb runs from, killed with --yes and no
	// --older-than: every one of these would stop a bulk kill.
	g := inSession(group(model.Orphaned, wtA, time.Minute, proc(20, 1, 1), proc(21, 20, 1)), sid)
	g.SessionProven = true
	k := newKiller(g)
	var out bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: BySession, Session: sid, Yes: true}, ctx(),
		Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 0 || !slices.Equal(k.killed, []int32{21, 20}) {
		t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
	}
}

func TestSessionWaivesOwnWorktreeOnlyForProvenGroups(t *testing.T) {
	proven := inSession(group(model.Orphaned, wtA, time.Minute, proc(20, 1, 1)), sid)
	proven.SessionProven = true
	inferred := inSession(group(model.Orphaned, wtA, time.Minute, proc(30, 1, 1)), sid)
	ctx := ctx()
	ctx.CwdWorktree = wtA
	plan, err := MakePlan([]model.Group{proven, inferred}, Options{Target: BySession, Session: sid}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 2 {
		t.Fatalf("planned %d groups, want both", len(plan.Items))
	}
	if plan.Items[0].Blocked != "" {
		t.Errorf("proven group blocked: %q", plan.Items[0].Blocked)
	}
	if !strings.Contains(plan.Items[1].Blocked, "worktree hobb is running in") {
		t.Errorf("inferred group block = %q", plan.Items[1].Blocked)
	}
	if got := plan.Killable(); len(got) != 1 || got[0].Group.Root != 20 {
		t.Errorf("killable roots = %v, want only proven root 20", got)
	}
}

func TestSessionKillPlanLabelsInferredGroups(t *testing.T) {
	proven := inSession(group(model.Detached, wtB, time.Minute, proc(20, 1, 1)), sid)
	proven.SessionProven = true
	inferred := inSession(group(model.Detached, wtB, time.Minute, proc(30, 1, 1)), sid)
	inferred.Reasons = []string{"inferred from worktree for claude session ab12cd34, still live"}
	ctx := ctx()
	ctx.CwdWorktree = wtA
	plan, err := MakePlan([]model.Group{proven, inferred}, Options{Target: BySession, Session: sid}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WritePlan(&out, plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "the agent session that launched it is still live") {
		t.Fatalf("proven group warning missing:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "this group was inferred from its worktree") {
		t.Fatalf("inferred group warning missing:\n%s", out.String())
	}
	if got := strings.Count(out.String(), "the agent session that launched it"); got != 1 {
		t.Fatalf("got %d launch warnings, want one for the proven group:\n%s", got, out.String())
	}
}

func TestSessionKeepsUnattributedAndAncestorBlocks(t *testing.T) {
	cases := map[string]struct {
		g    model.Group
		want string
	}{
		"unattributed":  {inSession(group(model.Orphaned, "", time.Hour, proc(20, 1, 1)), sid), "unattributed"},
		"contains hobb": {inSession(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(9999, 20, 1)), sid), "pid 9999"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			k := newKiller(c.g)
			var out bytes.Buffer
			code := Run([]model.Group{c.g}, Options{Target: BySession, Session: sid, Yes: true}, ctx(),
				Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
			if code != 1 || len(k.killed) != 0 || !strings.Contains(out.String(), c.want) {
				t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
			}
		})
	}
}

func TestSessionDryRunAndNonTerminal(t *testing.T) {
	g := inSession(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)), sid)
	k := newKiller(g)
	var out bytes.Buffer
	if code := Run([]model.Group{g}, Options{Target: BySession, Session: sid, DryRun: true}, ctx(),
		Env{Stdout: &out, Stderr: &out, Killer: k}); code != 0 || len(k.killed) != 0 {
		t.Fatalf("dry run: exit %d killed %v", code, k.killed)
	}
	out.Reset()
	if code := Run([]model.Group{g}, Options{Target: BySession, Session: sid}, ctx(),
		Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")}); code != 1 || len(k.killed) != 0 {
		t.Fatalf("non-terminal without --yes: exit %d killed %v", code, k.killed)
	}
}

func TestStaleBlockNamesLiveSession(t *testing.T) {
	g := merged(inSession(group(model.Detached, wtA, time.Hour, proc(20, 1, 1)), sid))
	g.Reasons = []string{"launched by claude session ab12cd34, still live"}
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllStale}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Items[0].Blocked, "session that launched it is still live") {
		t.Fatalf("blocked %q", plan.Items[0].Blocked)
	}
}
