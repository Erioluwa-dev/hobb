package govern

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

// sharedLimiter works on fakes for a job that shares its service, so goes by
// nice values. born changes when a pid is taken by another process.
func sharedLimiter(t *testing.T) (nice map[int32]int, born map[int32]uint64, l limiter) {
	t.Helper()
	f, l := serviceLimiter(t)
	procs(t, f.root, testGroup, "41\n42\n43\n")
	nice, born = map[int32]int{41: 0, 42: 3}, map[int32]uint64{41: 1, 42: 2}
	l.nice.procBorn = func(pid int32) (uint64, bool) { return born[pid], true }
	l.nice.taskBorn = func(pid, _ int32) (uint64, bool) { return born[pid], true }
	l.nice.getNice = func(tid int32) (int, error) { return nice[tid], nil }
	l.nice.setNice = func(tid int32, n int) error { nice[tid] = n; return nil }
	l.nice.below = func([]activity.Member) ([]activity.Member, error) { return nil, nil }
	l.alive = func(m activity.Member) bool { return born[m.Pid] == m.StartTicks }
	return nice, born, l
}

func TestAutomaticLimitIsMarkedAndUndone(t *testing.T) {
	f, l := serviceLimiter(t)
	r, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err != nil || !r.Auto || r.State != RecordApplied || f.weight != "20" || f.quota != "125ms" {
		t.Fatalf("%+v weight=%s quota=%s err=%v", r, f.weight, f.quota, err)
	}
	if all := records(t); len(all) != 1 || !all[0].Auto {
		t.Fatalf("%+v", all)
	}
	// It never takes over from itself.
	if _, err := l.applyAuto("s1", secretCommand, 41, testJob); err == nil || !strings.Contains(err.Error(), "limited already") {
		t.Errorf("limited twice: %v", err)
	}
	if left, err := l.undoAuto(r.ID); err != nil || len(left) != 0 || f.weight != "100" || len(records(t)) != 0 {
		t.Errorf("undo: weight=%s left=%v err=%v records=%v", f.weight, left, err, records(t))
	}
}

func TestAutomaticCrashAfterPendingCanBeUndone(t *testing.T) {
	f, l := serviceLimiter(t)
	systemctl := l.service.systemctl
	l.service.systemctl = func(args ...string) (string, error) {
		out, err := systemctl(args...)
		if args[0] == "set-property" {
			panic("crash")
		}
		return out, err
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = l.applyAuto("s1", secretCommand, 41, testJob)
	}()
	if all := records(t); len(all) != 1 || all[0].State != RecordPending || !all[0].Auto {
		t.Fatalf("%+v", all)
	}
	l.service.systemctl = systemctl
	if left, err := l.undoAuto("build@one.service"); err != nil || len(left) != 0 || f.weight != "100" || len(records(t)) != 0 {
		t.Fatalf("weight=%s left=%v err=%v records=%v", f.weight, left, err, records(t))
	}
}

func TestPersonTakesOverAServiceLimit(t *testing.T) {
	f, l := serviceLimiter(t)
	if _, err := l.applyAuto("s1", secretCommand, 41, testJob); err != nil {
		t.Fatal(err)
	}
	writes := len(f.writes)
	p, _, err := l.plan("s1", secretCommand, 41, testJob, 50, 10)
	if err != nil || len(f.writes) != writes || !records(t)[0].Auto ||
		!strings.Contains(p.Way(), `"CPUWeight=100 CPUQuota=12.5%" to "CPUWeight=50 CPUQuota=10%"`) {
		t.Fatalf("plan %+v writes=%v err=%v", p, f.writes, err)
	}
	r, err := l.apply("s1", secretCommand, 41, testJob, 50, 10)
	if err != nil || r.Auto || f.weight != "50" || f.quota != "100ms" {
		t.Fatalf("%+v weight=%s quota=%s err=%v", r, f.weight, f.quota, err)
	}
	all := records(t)
	if len(all) != 1 || all[0].Auto || all[0].Weight != 50 || all[0].Quota != 10 || all[0].Targets[0].Before != "CPUWeight=100 CPUQuota=12.5%" {
		t.Fatalf("%+v", all)
	}
	if _, err := l.undoAuto(r.ID); !errors.Is(err, ErrNotAutomatic) || f.weight != "50" {
		t.Errorf("a person's limit was undone by itself: weight=%s err=%v", f.weight, err)
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 || f.weight != "100" || f.quota != "125ms" {
		t.Errorf("undo: weight=%s quota=%s left=%v err=%v", f.weight, f.quota, left, err)
	}
}

func TestPersonTakesOverNiceValues(t *testing.T) {
	nice, _, l := sharedLimiter(t)
	if _, err := l.applyAuto("s1", secretCommand, 41, testJob); err != nil || nice[41] != 15 {
		t.Fatalf("nice=%v err=%v", nice, err)
	}
	// What cannot be done leaves the automatic limit on.
	if _, err := l.apply("s1", secretCommand, 41, testJob, 20, 50); err == nil || !strings.Contains(err.Error(), "quota") || nice[41] != 15 || !records(t)[0].Auto {
		t.Fatalf("nice=%v err=%v records=%+v", nice, err, records(t))
	}
	if p, _, err := l.plan("s1", secretCommand, 41, testJob, 20, 0); err != nil || p.Auto || p.raised() != 2 {
		t.Fatalf("plan %+v %v", p, err)
	}
	r, err := l.apply("s1", secretCommand, 41, testJob, 20, 0)
	if all := records(t); err != nil || len(all) != 1 || all[0].Auto || nice[41] != 15 || nice[42] != 15 {
		t.Fatalf("%+v nice=%v err=%v", all, nice, err)
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 || nice[41] != 0 || nice[42] != 3 {
		t.Fatalf("left=%v err=%v nice=%v", left, err, nice)
	}
}

func TestPersonLimitLeavesAManualOneAlone(t *testing.T) {
	f, l := serviceLimiter(t)
	if _, err := l.apply("s1", secretCommand, 41, testJob, 20, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := l.applyAuto("s1", secretCommand, 41, testJob); err == nil || records(t)[0].Auto {
		t.Fatalf("taken from a person: %v", err)
	}
	if _, err := l.undoAuto("build@one.service"); !errors.Is(err, ErrNotAutomatic) || f.weight != "20" || len(records(t)) != 1 {
		t.Fatalf("weight=%s err=%v", f.weight, err)
	}
	path, _ := recordsPath()
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), `"auto"`) {
		t.Errorf("limits.json: %s %v", b, err)
	}
}

func TestAutomaticLeftoverIsTriedOnce(t *testing.T) {
	f, l := serviceLimiter(t)
	r, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err != nil {
		t.Fatal(err)
	}
	f.weight = "50" // someone else's now
	left, err := l.undoAuto(r.ID)
	if !errors.Is(err, ErrLeftover) || len(left) != 1 || f.weight != "50" {
		t.Fatalf("left=%v err=%v", left, err)
	}
	f.weight = "20"
	writes := len(f.writes)
	if _, err := l.undoAuto(r.ID); !errors.Is(err, ErrLeftover) || len(f.writes) != writes {
		t.Fatalf("tried again: writes=%v err=%v", f.writes, err)
	}
	if all := records(t); len(all) != 1 || all[0].State != RecordLeftover || !all[0].Auto {
		t.Fatalf("%+v", all)
	}
}

func TestAutomaticUndoSparesAReusedPid(t *testing.T) {
	nice, born, l := sharedLimiter(t)
	r, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err != nil {
		t.Fatal(err)
	}
	born[41], born[42] = 91, 92 // other processes have these pids now
	nice[41], nice[42] = 15, 15
	if left, err := l.undoAuto(r.ID); err != nil || len(left) != 0 || nice[41] != 15 || nice[42] != 15 || len(records(t)) != 0 {
		t.Fatalf("left=%v err=%v nice=%v records=%v", left, err, nice, records(t))
	}
}

func TestAutomaticUndoAfterReboot(t *testing.T) {
	f, l := serviceLimiter(t)
	r, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err != nil {
		t.Fatal(err)
	}
	writes := len(f.writes)
	l.boot = func() string { return "later" }
	if left, err := l.undoAuto(r.ID); err != nil || len(left) != 0 || len(f.writes) != writes || len(records(t)) != 0 {
		t.Fatalf("writes=%v left=%v err=%v", f.writes, left, err)
	}
}

func TestNoAutomaticLimitOnAJobOnlyNamedByACommandLine(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	// No members: nothing real can be touched whatever it answers.
	if _, err := ApplyAuto(activity.Session{ID: "s1"}, activity.Job{Pid: 41, Via: "cmdline"}, 0); !errors.Is(err, ErrUnproven) {
		t.Fatalf("err = %v", err)
	}
}

// A refusal before the first write must not be "rolled back": what looks like
// our value may be one a person has set meanwhile.
func TestRefusalBeforeWritingLeavesAPersonsValue(t *testing.T) {
	for name, apply := range map[string]func(limiter) error{
		"asked": func(l limiter) error { _, err := l.apply("s1", secretCommand, 41, testJob, 20, 0); return err },
		"auto":  func(l limiter) error { _, err := l.applyAuto("s1", secretCommand, 41, testJob); return err },
	} {
		t.Run(name, func(t *testing.T) {
			f, l := serviceLimiter(t)
			systemctl := l.service.systemctl
			l.service.systemctl = func(args ...string) (string, error) {
				if args[0] == "show" && len(records(t)) == 1 {
					f.weight = "20" // a person, between the plan and the change
				}
				return systemctl(args...)
			}
			err := apply(l)
			if err == nil || !strings.Contains(err.Error(), "changed since planning") || strings.Contains(err.Error(), "--undo") {
				t.Errorf("err = %v", err)
			}
			if f.weight != "20" || len(f.writes) != 0 || len(records(t)) != 0 {
				t.Errorf("weight=%s writes=%v records=%+v", f.weight, f.writes, records(t))
			}
		})
	}
}

// Nothing was written, so no later undo may take a value a person set for ours.
func TestNiceRefusedBeforeWritingLeavesNoRecord(t *testing.T) {
	nice, _, l := sharedLimiter(t)
	l.nice.setNice = func(int32, int) error { return errors.New("refused") }
	_, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err == nil || !strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "--undo") {
		t.Errorf("err = %v", err)
	}
	if nice[41] != 0 || nice[42] != 3 || len(records(t)) != 0 {
		t.Errorf("nice=%v records=%+v", nice, records(t))
	}
}
