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

var keepUntil = now.Add(2 * time.Hour)

func kept(g model.Group) model.Group {
	g.Claim = &model.Claim{Verdict: model.Keep, By: "alice", Until: keepUntil, Note: "e2e run"}
	g.Reasons = append(g.Reasons, model.ClaimText(*g.Claim))
	return g
}

func released(g model.Group) model.Group {
	g.Claim = &model.Claim{Verdict: model.Release, By: "bob", At: now}
	g.Reasons = append([]string{"released by bob"}, g.Reasons...)
	return g
}

func TestKeepBlocksBulkAndSessionTargets(t *testing.T) {
	want := "kept by alice until " + keepUntil.Local().Format("2006-01-02 15:04")
	cases := map[string]struct {
		g   model.Group
		opt Options
	}{
		"orphaned": {kept(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))), Options{Target: AllOrphaned}},
		"stale":    {kept(merged(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)))), Options{Target: AllStale}},
		"session":  {kept(inSession(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)), sid)), Options{Target: BySession, Session: sid}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			k := newKiller(c.g)
			var out bytes.Buffer
			c.opt.Yes, c.opt.OlderThan = true, time.Hour/2
			code := Run([]model.Group{c.g}, c.opt, ctx(), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
			if code != 1 || len(k.killed) != 0 || !strings.Contains(out.String(), "BLOCKED ("+want) {
				t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
			}
		})
	}
}

func TestKeepByPidRefusesYesButAllowsConfirmation(t *testing.T) {
	g := kept(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)))
	for _, opt := range []Options{{Target: ByPid, Pid: 20, Yes: true}, {Target: ByPort, Port: 3000, Yes: true}} {
		g.Ports = []uint32{3000}
		k := newKiller(g)
		var out bytes.Buffer
		code := Run([]model.Group{g}, opt, ctx(), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
		s := out.String()
		if code != 1 || len(k.killed) != 0 || !strings.Contains(s, "refusing --yes: this group is kept by alice") || !strings.Contains(s, "CLAIMED:  kept by alice") || !strings.Contains(s, "(e2e run)") {
			t.Fatalf("target %d: exit %d killed %v\n%s", opt.Target, code, k.killed, s)
		}
	}
	k := newKiller(g)
	var out bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx(), Env{Stdin: strings.NewReader("y\n"), Interactive: true, Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 0 || !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("interactive: exit %d killed %v\n%s", code, k.killed, out.String())
	}
	out.Reset()
	if code := Run([]model.Group{g}, Options{Target: ByPid, Pid: 20, Yes: true, DryRun: true}, ctx(), Env{Stdout: &out, Stderr: &out, Killer: newKiller(g)}); code != 0 {
		t.Fatalf("dry run should show the plan: exit %d\n%s", code, out.String())
	}
}

func TestBulkYesWithoutOlderThanOnlyWhenAllReleased(t *testing.T) {
	young := func(pid int32) model.Group { return group(model.Orphaned, wtA, time.Minute, proc(pid, 1, 1)) }
	allReleased := []model.Group{released(young(20)), released(young(30))}
	k := newKiller(allReleased...)
	var out bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "k.jsonl")
	code := Run(allReleased, Options{Target: AllOrphaned, Yes: true}, ctx(), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
	if code != 0 || len(k.killed) != 2 {
		t.Fatalf("all released: exit %d killed %v\n%s", code, k.killed, out.String())
	}
	entries, _, err := ReadLog(logPath)
	if err != nil || len(entries) != 2 || entries[0].ReleasedBy != "bob" {
		t.Fatalf("log %+v %v", entries, err)
	}

	mixed := []model.Group{released(young(20)), young(30)}
	k = newKiller(mixed...)
	out.Reset()
	code = Run(mixed, Options{Target: AllOrphaned, Yes: true}, ctx(), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
	if code != 1 || len(k.killed) != 0 || !strings.Contains(out.String(), "without --older-than") {
		t.Fatalf("mixed: exit %d killed %v\n%s", code, k.killed, out.String())
	}

	// A kept group is blocked, so it does not stand in the way of the
	// released ones.
	withKept := []model.Group{released(young(20)), kept(young(30))}
	k = newKiller(withKept...)
	out.Reset()
	code = Run(withKept, Options{Target: AllOrphaned, Yes: true}, ctx(), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
	if code != 0 || !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("released plus kept: exit %d killed %v\n%s", code, k.killed, out.String())
	}
}

func TestReleasedStaleIsKilled(t *testing.T) {
	g := released(merged(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))))
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllStale}, ctx())
	if err != nil || plan.Items[0].Blocked != "" {
		t.Fatalf("%v %q", err, plan.Items[0].Blocked)
	}
	var out bytes.Buffer
	if err := WritePlan(&out, plan); err != nil || !strings.Contains(out.String(), "released: by bob") {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

func TestPlanNamesOpenInquiry(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	g.Claim = &model.Claim{Inquiry: "a1b2c3"}
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20, Yes: true}, ctx())
	if err != nil || plan.Refused != "" {
		t.Fatalf("an open question alone must not refuse: %v %q", err, plan.Refused)
	}
	var out bytes.Buffer
	if err := WritePlan(&out, plan); err != nil || !strings.Contains(out.String(), "inquiry:  a1b2c3 is open") {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// releasedDetached is what the engine makes of a detached group released by
// session s.
func releasedDetached(pid int32, age time.Duration, s string) model.Group {
	g := group(model.Detached, wtA, age, proc(pid, 1, 1))
	g.Claim = &model.Claim{Verdict: model.Release, By: "cleaner", At: now, Session: s, Overrode: model.Detached}
	g.State = model.Orphaned
	g.Reasons = append([]string{"released by cleaner"}, g.Reasons...)
	return g
}

func ctxAs(session string) Context {
	c := ctx()
	c.Session = session
	return c
}

func TestOwnReleaseIgnoredForDetachedOverride(t *testing.T) {
	g := releasedDetached(20, time.Hour, "s-cleaner")
	if _, err := MakePlan([]model.Group{g}, Options{Target: AllOrphaned}, ctxAs("s-cleaner")); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("own release still made the group orphaned: %v", err)
	}
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctxAs("s-cleaner"))
	if err != nil {
		t.Fatal(err)
	}
	it := plan.Items[0]
	if it.Group.State != model.Detached || it.Group.Claim != nil ||
		it.Group.Reasons[0] != "release by cleaner ignored: given by the session running this kill" ||
		slices.Contains(it.Group.Reasons, "released by cleaner") {
		t.Fatalf("got %s %+v %v", it.Group.State, it.Group.Claim, it.Group.Reasons)
	}
	// The caller's slice, which ps renders, keeps the release.
	if g.State != model.Orphaned || g.Claim == nil {
		t.Fatal("ignoring the release mutated the engine's groups")
	}
}

func TestOwnReleaseGivesNoAgeWaiver(t *testing.T) {
	young := group(model.Orphaned, wtA, time.Minute, proc(20, 1, 1))
	young.Claim = &model.Claim{Verdict: model.Release, By: "cleaner", Session: "s-cleaner"}
	k := newKiller(young)
	var out bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "k.jsonl")
	code := Run([]model.Group{young}, Options{Target: AllOrphaned, Yes: true}, ctxAs("s-cleaner"), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
	if code != 1 || len(k.killed) != 0 || !strings.Contains(out.String(), "without --older-than") || !strings.Contains(out.String(), "ignored: given by the session running this kill") {
		t.Fatalf("own release: exit %d killed %v\n%s", code, k.killed, out.String())
	}
}

func TestOtherSessionAndPersonReleasesCount(t *testing.T) {
	for name, runner := range map[string]string{"other session": "s-other", "person, no session": ""} {
		t.Run(name, func(t *testing.T) {
			g := releasedDetached(20, time.Minute, "s-cleaner")
			if runner == "" {
				g.Claim.Session = ""
			}
			k := newKiller(g)
			var out bytes.Buffer
			logPath := filepath.Join(t.TempDir(), "k.jsonl")
			code := Run([]model.Group{g}, Options{Target: AllOrphaned, Yes: true}, ctxAs(runner), Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: logPath})
			if code != 0 || !slices.Equal(k.killed, []int32{20}) {
				t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
			}
			entries, _, err := ReadLog(logPath)
			if err != nil || entries[0].ReleasedBy != "cleaner" {
				t.Fatalf("%+v %v", entries, err)
			}
		})
	}
}

func TestOwnKeepStillHonoured(t *testing.T) {
	g := kept(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1)))
	g.Claim.Session = "s-cleaner"
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllOrphaned}, ctxAs("s-cleaner"))
	if err != nil || !strings.Contains(plan.Items[0].Blocked, "kept by alice") {
		t.Fatalf("%v %q", err, plan.Items[0].Blocked)
	}
}

func TestRefusedPlanTotalSaysNothingWillDie(t *testing.T) {
	cases := map[string]struct {
		g   model.Group
		opt Options
	}{
		"bulk age rule": {group(model.Orphaned, wtA, time.Minute, proc(20, 1, 1)), Options{Target: AllOrphaned, Yes: true}},
		"kept by pid":   {kept(group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))), Options{Target: ByPid, Pid: 20, Yes: true}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			code := Run([]model.Group{c.g}, c.opt, ctx(), Env{Stdout: &out, Stderr: &out, Killer: newKiller(c.g), LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
			s := out.String()
			total := strings.Index(s, "total: 1 groups matched (0 blocked); nothing will be killed")
			refusal := strings.Index(s, "hobb: refusing")
			if code != 1 || strings.Contains(s, "groups to kill") || total < 0 || refusal < total {
				t.Fatalf("exit %d\n%s", code, s)
			}
		})
	}
}
