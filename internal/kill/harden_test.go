package kill

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

func TestGroupWithUnknownOwnerWorktreeIsBlocked(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	g.Owner.Worktree = ""
	plan, err := MakePlan([]model.Group{g}, Options{Target: AllOrphaned, Yes: true, OlderThan: time.Hour / 2}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Items[0].Blocked, "unattributed") || len(plan.Killable()) != 0 {
		t.Fatalf("blocked %q, killable %d", plan.Items[0].Blocked, len(plan.Killable()))
	}
	k := newKiller(g)
	var out bytes.Buffer
	code := Run([]model.Group{g}, Options{Target: AllOrphaned, Yes: true, OlderThan: time.Hour / 2}, ctx(),
		Env{Stdout: &out, Stderr: &out, Killer: k, LogPath: filepath.Join(t.TempDir(), "k.jsonl")})
	if code != 1 || len(k.killed) != 0 || !strings.Contains(out.String(), "owner worktree") {
		t.Fatalf("exit %d killed %v\n%s", code, k.killed, out.String())
	}
}

func TestExecuteSkipsInvalidProcessIdentity(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1), proc(21, 20, 1), proc(22, 20, 1))
	g.Members[1].Created = -5
	g.Members[2].ProcInfo = model.ProcInfo{Pid: 0, PPid: 20, Name: "node.exe", Created: 5}
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	k := newKiller(g)
	k.live[0] = 5
	res := Execute(plan, k)
	if !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("killed %v, want only the root", k.killed)
	}
	why := map[int32]string{}
	for _, s := range res[0].Skipped {
		why[s.Pid] = s.Reason
	}
	for pid, want := range map[int32]string{21: "creation time was unreadable", 0: "invalid pid"} {
		if !strings.Contains(why[pid], want) {
			t.Errorf("pid %d skip reason %q, want %q", pid, why[pid], want)
		}
	}
}

func TestSweepReportsUnreadableLateChild(t *testing.T) {
	g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	late := []model.ProcInfo{{Pid: 30, PPid: 20, Name: "unknown.exe", Created: 0}}
	k := newKiller(g)
	k.live[30] = 123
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
	if err := Sweep(res, k, list, time.UnixMilli(50_000)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.killed, []int32{20}) {
		t.Fatalf("killed %v, want only the snapshot root", k.killed)
	}
	if len(res[0].Skipped) != 1 || res[0].Skipped[0].Pid != 30 || !strings.Contains(res[0].Skipped[0].Reason, "creation time was unreadable") {
		t.Fatalf("skipped %+v, want the unreadable child reported", res[0].Skipped)
	}
}

func TestSweepSparesChildThatCannotBeFromKilledParent(t *testing.T) {
	t.Run("child predates parent", func(t *testing.T) {
		g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
		plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
		if err != nil {
			t.Fatal(err)
		}
		late := []model.ProcInfo{{Pid: 30, PPid: 20, Name: "older.exe", Created: 10_000}}
		k := newKiller(g)
		k.live[30] = 10_000
		list := func() ([]model.ProcInfo, error) { return late, nil }
		res := Execute(plan, k)
		if err := Sweep(res, k, list, time.UnixMilli(0)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(k.killed, []int32{20}) {
			t.Fatalf("killed %v, a child older than its alleged parent must be spared", k.killed)
		}
	})

	t.Run("child born after parent died", func(t *testing.T) {
		g := group(model.Orphaned, wtA, time.Hour, proc(20, 1, 1))
		plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
		if err != nil {
			t.Fatal(err)
		}
		k := newKiller(g)
		res := Execute(plan, k)
		mark := time.Now().UnixMilli()
		for time.Now().UnixMilli() <= mark {
			time.Sleep(time.Millisecond)
		}
		born := time.Now().UnixMilli()
		late := []model.ProcInfo{{Pid: 30, PPid: 20, Name: "stranger.exe", Created: born}}
		k.live[30] = born
		list := func() ([]model.ProcInfo, error) { return late, nil }
		if err := Sweep(res, k, list, time.UnixMilli(0)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(k.killed, []int32{20}) {
			t.Fatalf("killed %v, a child born after the parent died is a recycled pid's child", k.killed)
		}
	})
}

func TestKillOrderIgnoresRecycledParentLink(t *testing.T) {
	p20 := proc(20, 1, 1)
	p21 := proc(21, 20, 1)
	p22 := proc(22, 21, 1)
	p22.Created = 19_000 // older than pid 21, so 21 cannot be its parent
	g := group(model.Orphaned, wtA, time.Hour, p20, p21, p22)
	plan, err := MakePlan([]model.Group{g}, Options{Target: ByPid, Pid: 20}, ctx())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pids(plan.Items[0].Order), []int32{21, 22, 20}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
