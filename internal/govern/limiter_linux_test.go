package govern

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

const secretCommand = "/opt/bin/render --token=hunter2 film.py"

// serviceLimiter works on fakes for the job of processes 41 and 42.
func serviceLimiter(t *testing.T) (*fakeService, limiter) {
	t.Helper()
	t.Setenv("HOBB_HOME", t.TempDir())
	f := newFakeService(t, "100", "125ms")
	nice := niceSys{
		procBorn: func(pid int32) (uint64, bool) { return uint64(pid - 40), true },
		taskTids: func(pid int32) ([]int32, error) { return []int32{pid}, nil },
		getNice:  func(int32) (int, error) { return 0, nil },
		setNice: func(int32, int) error {
			t.Error("nice changed for a job that has its own service")
			return nil
		},
	}
	return f, limiter{f.serviceSys, nice, func(activity.Member) bool { return true }, func() string { return "boot" }, nil, func(int) bool { return true }}
}

func records(t *testing.T) []Record {
	t.Helper()
	all, err := readRecords()
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestJobWithItsOwnServiceIsLimitedThere(t *testing.T) {
	f, l := serviceLimiter(t)
	r, err := l.apply("s1", secretCommand, 41, testJob, 20, 10)
	if err != nil || r.ID != "build@one.service" || r.State != RecordApplied || f.weight != "20" || f.quota != "100ms" {
		t.Fatalf("%+v weight=%s quota=%s err=%v", r, f.weight, f.quota, err)
	}
	if w := r.Way(); !strings.Contains(w, "CPUWeight=20") || !strings.Contains(w, "CPUQuota=10%") {
		t.Errorf("the plan hides a change: %q", w)
	}
	// A second limit would make undo restore the first one's values.
	if _, err := l.apply("s1", secretCommand, 41, testJob, 5, 0); err == nil || !strings.Contains(err.Error(), "limited already") || f.weight != "20" {
		t.Errorf("limited twice: weight=%s err=%v", f.weight, err)
	}
	path, _ := recordsPath()
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), `"render"`) {
		t.Errorf("limits.json: %s %v", b, err)
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 || f.weight != "100" || f.quota != "125ms" || len(records(t)) != 0 {
		t.Errorf("undo: weight=%s quota=%s left=%v err=%v records=%v", f.weight, f.quota, left, err, records(t))
	}
}

func TestPlanChangesNothing(t *testing.T) {
	f, l := serviceLimiter(t)
	if _, _, err := l.plan("s1", secretCommand, 41, testJob, 20, 10); err != nil || len(f.writes) != 0 || len(records(t)) != 0 {
		t.Fatalf("writes=%v records=%v err=%v", f.writes, records(t), err)
	}
}

func TestSharedServiceIsNotTouched(t *testing.T) {
	f, l := serviceLimiter(t)
	procs(t, f.root, testGroup, "41\n42\n43\n")
	r, _, err := l.plan("s1", secretCommand, 41, testJob, 20, 0)
	if err != nil || r.Unit != "" || r.ID != "job-41" || len(r.Targets) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, _, err := l.plan("s1", secretCommand, 41, testJob, 20, 50); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("a quota on a shared service: %v", err)
	}
}

func TestCrashAfterPendingCanBeUndone(t *testing.T) {
	f, l := serviceLimiter(t)
	systemctl := l.service.systemctl
	l.service.systemctl = func(args ...string) (string, error) {
		out, err := systemctl(args...)
		if args[0] == "set-property" {
			panic("crash") // the change is made, but nothing after it runs
		}
		return out, err
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = l.apply("s1", secretCommand, 41, testJob, 20, 0)
	}()
	if all := records(t); len(all) != 1 || all[0].State != RecordPending || f.weight != "20" {
		t.Fatalf("records=%+v weight=%s", all, f.weight)
	}
	l.service.systemctl = systemctl
	if left, err := l.undo("build@one.service"); err != nil || len(left) != 0 || f.weight != "100" || len(records(t)) != 0 {
		t.Fatalf("weight=%s left=%v err=%v records=%v", f.weight, left, err, records(t))
	}
}

func TestUndoKeepsTheRecordWhenItFails(t *testing.T) {
	_, l := serviceLimiter(t)
	r, err := l.apply("s1", secretCommand, 41, testJob, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	l.service.systemctl = func(...string) (string, error) { return "", errors.New("timeout") }
	if _, err := l.undo(r.ID); err == nil || len(records(t)) != 1 {
		t.Fatalf("err=%v records=%v", err, records(t))
	}
	if l.gone(r) {
		t.Error("a systemctl that fails does not mean the service is gone")
	}
}

func TestGoneRecords(t *testing.T) {
	f, l := serviceLimiter(t)
	job := Record{ID: "job-41", BootID: "boot", Pid: 41, Start: 1, Targets: []Target{{Pid: 42, Tid: 42, Start: 2}}}
	unit := Record{ID: "build@one.service", Unit: "build@one.service", BootID: "boot"}
	l.alive = func(m activity.Member) bool { return m.Pid == 42 }
	if l.gone(job) || l.gone(unit) {
		t.Error("the first process ending is not the end of the limit")
	}
	l.alive = func(activity.Member) bool { return false }
	if !l.gone(job) || l.gone(unit) {
		t.Error("a runtime setting outlives the service's processes; nice values do not")
	}
	l.service.systemctl = func(...string) (string, error) { return "LoadState=not-found\n", nil }
	if !l.gone(unit) {
		t.Error("the unit is gone")
	}
	l.service.systemctl = f.run
	l.boot = func() string { return "later" }
	if !l.gone(unit) {
		t.Error("nothing survives a reboot")
	}
}

func TestOldRecordsAreDropped(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	path, err := recordsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`[{"unit":"hobb-job-7.scope","pid":7,"command":"x --token=hunter2","ours":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if all := records(t); len(all) != 0 {
		t.Fatalf("%+v", all)
	}
}

// The whole way on real processes: a job in this test's own login, a helper of
// another session beside it, a later child, and the first process ending.
func TestRealJobYieldsAndComesBack(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("putting nice values back needs root")
	}
	t.Setenv("HOBB_HOME", t.TempDir())
	job, inner := startHelper(t, "1", 2), startHelper(t, "0", 1)
	l := realLimiter()
	niceIs := func(pid int32, want int) {
		t.Helper()
		tids, err := listTids(filepath.Join("/proc", strconv.Itoa(int(pid)), "task"))
		if err != nil || len(tids) == 0 {
			t.Fatalf("threads of %d: %v %v", pid, tids, err)
		}
		for _, tid := range tids {
			if got, err := rawGetNice(tid); err != nil || got != want {
				t.Errorf("thread %d of %d: nice %d (%v), want %d", tid, pid, got, err, want)
			}
		}
	}
	r, err := l.apply("s1", secretCommand, job.pid, []activity.Member{job.member()}, 20, 0)
	if err != nil || r.Unit != "" || r.State != RecordApplied {
		t.Fatalf("%+v %v", r, err)
	}
	niceIs(job.pid, 15)
	niceIs(inner.pid, 0)
	if _, err := l.apply("s1", secretCommand, job.pid, []activity.Member{job.member()}, 20, 0); err == nil || !strings.Contains(err.Error(), "--undo "+r.ID) {
		t.Errorf("limited twice: %v", err)
	}
	child, _, _ := job.spawnChild(t)
	niceIs(child, 15)
	if all, err := List(); err != nil || len(all) != 1 || all[0].ID != r.ID {
		t.Fatalf("list: %+v %v", all, err)
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 || len(records(t)) != 0 {
		t.Fatalf("undo: %v %v", left, err)
	}
	niceIs(job.pid, 1)
	niceIs(child, 1)
	niceIs(inner.pid, 0)
}

func TestFailedRaiseStaysUndoable(t *testing.T) {
	f, l := serviceLimiter(t)
	procs(t, f.root, testGroup, "41\n42\n43\n") // shared, so nice values
	nice := map[int32]int{41: 0, 42: 3}
	l.nice.taskBorn = func(pid, _ int32) (uint64, bool) { return uint64(pid - 40), true }
	l.nice.getNice = func(tid int32) (int, error) { return nice[tid], nil }
	l.nice.below = func([]activity.Member) ([]activity.Member, error) { return testJob, nil }
	broken := true
	l.nice.setNice = func(tid int32, n int) error {
		if broken && tid == 42 {
			return errors.New("refused")
		}
		nice[tid] = n
		return nil
	}
	if _, err := l.apply("s1", secretCommand, 41, testJob, 20, 0); err == nil || nice[41] != 15 {
		t.Fatalf("err=%v nice=%v", err, nice)
	}
	if all := records(t); len(all) != 1 || all[0].State != RecordPending || len(all[0].Targets) != 2 {
		t.Fatalf("%+v", all)
	}
	broken = false
	if left, err := l.undo("job-41"); err != nil || len(left) != 0 || nice[41] != 0 || nice[42] != 3 {
		t.Fatalf("left=%v err=%v nice=%v", left, err, nice)
	}
}

func TestUndoWaitsForALimitInTheMaking(t *testing.T) {
	f, l := serviceLimiter(t)
	systemctl := l.service.systemctl
	undone := make(chan error, 1)
	l.service.systemctl = func(args ...string) (string, error) {
		if args[0] == "set-property" && len(records(t)) == 1 && f.weight == "100" {
			other := l
			other.service.systemctl = systemctl
			go func() { _, err := other.undo("build@one.service"); undone <- err }()
			select {
			case err := <-undone:
				t.Errorf("undo ran in the middle: %v", err)
				undone <- err
			case <-time.After(100 * time.Millisecond):
			}
		}
		return systemctl(args...)
	}
	if _, err := l.apply("s1", secretCommand, 41, testJob, 20, 0); err != nil {
		t.Fatal(err)
	}
	if err := <-undone; err != nil || f.weight != "100" || len(records(t)) != 0 {
		t.Fatalf("err=%v weight=%s records=%v", err, f.weight, records(t))
	}
}

func TestLeftoverIsListedUntilForgotten(t *testing.T) {
	f, l := serviceLimiter(t)
	r, err := l.apply("s1", secretCommand, 41, testJob, 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	f.weight = "50" // someone else's now
	left, err := l.undo(r.ID)
	if err != nil || len(left) != 1 || f.weight != "50" || f.quota != "125ms" {
		t.Fatalf("left=%v err=%v weight=%s quota=%s", left, err, f.weight, f.quota)
	}
	if all := records(t); len(all) != 1 || all[0].State != RecordLeftover {
		t.Fatalf("%+v", all)
	}
	if left, err = l.undo(r.ID); err != nil || len(left) != 1 || f.weight != "50" || len(records(t)) != 0 {
		t.Fatalf("left=%v err=%v weight=%s records=%v", left, err, f.weight, records(t))
	}
}

// shell runs script as a session of its own. step lets it go on past a read and
// say returns its next word, a pid.
func shell(t *testing.T, script string) (job activity.Member, step func(), say func() activity.Member) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("putting nice values back needs root")
	}
	t.Setenv("HOBB_HOME", t.TempDir())
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	member := func(pid int) activity.Member {
		born, ok := readBorn(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if !ok {
			t.Fatalf("no process %d", pid)
		}
		return activity.Member{Pid: int32(pid), StartTicks: born}
	}
	words := bufio.NewScanner(out)
	return member(cmd.Process.Pid), func() { _, _ = io.WriteString(in, "\n") }, func() activity.Member {
		if !words.Scan() {
			t.Fatal("the script said nothing")
		}
		pid, err := strconv.Atoi(words.Text())
		if err != nil {
			t.Fatal(err)
		}
		return member(pid)
	}
}

func wantNice(t *testing.T, m activity.Member, want int) {
	t.Helper()
	if got, err := rawGetNice(m.Pid); err != nil || got != want {
		t.Errorf("process %d has nice %d (%v), want %d", m.Pid, got, err, want)
	}
}

func TestUndoFindsAChildWhoseParentsAreGone(t *testing.T) {
	job, step, say := shell(t, `read a; sleep 30 >/dev/null & echo $!; read b`)
	l := realLimiter()
	r, err := l.apply("s1", "sh", job.Pid, []activity.Member{job}, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	step()
	child := say()
	wantNice(t, child, 15)
	step()
	for end := time.Now().Add(5 * time.Second); activity.Alive(job); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the job did not end")
		}
	}
	if all, err := List(); err != nil || len(all) != 1 {
		t.Errorf("the limit still holds a process but is not listed: %v %v", all, err)
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 {
		t.Fatalf("left=%v err=%v", left, err)
	}
	wantNice(t, child, 0)
}

func TestUndoLeavesWhatWasNiceBefore(t *testing.T) {
	job, step, say := shell(t, `nice -n 15 sleep 30 >/dev/null & echo $!; nice -n 15 sleep 31 >/dev/null & echo $!; read a; sleep 32 >/dev/null & echo $!; read b`)
	mine, stranger := say(), say()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		a, _ := rawGetNice(mine.Pid)
		b, _ := rawGetNice(stranger.Pid)
		if a == 15 && b == 15 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("nice values %d and %d", a, b)
		}
	}
	time.Sleep(20 * time.Millisecond) // start times count in hundredths of a second
	l := realLimiter()
	// stranger stands for an inner session: below the job, but not a member.
	r, err := l.apply("s1", "sh", job.Pid, []activity.Member{job, mine}, 20, 0)
	if err != nil || r.raised() != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	step()
	child := say()
	wantNice(t, child, 15)
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 {
		t.Fatalf("left=%v err=%v", left, err)
	}
	wantNice(t, job, 0)
	wantNice(t, child, 0)
	wantNice(t, mine, 15)
	wantNice(t, stranger, 15)
}

func TestYoung(t *testing.T) {
	job, step, say := shell(t, `sleep 30 >/dev/null & echo $!; read a; sleep 31 >/dev/null & echo $!; read b`)
	first := say()
	time.Sleep(20 * time.Millisecond)
	since := activity.Ticks()
	step()
	second := say()
	if !activity.Young(second.Pid, []activity.Member{job, first}, since) {
		t.Error("a new child of the job is a stranger")
	}
	if activity.Young(first.Pid, []activity.Member{job, second}, since) {
		t.Error("an older process that is not listed is taken for the job's")
	}
	if activity.Young(int32(os.Getpid()), []activity.Member{job}, 0) || activity.Young(1, []activity.Member{job}, 0) {
		t.Error("a stranger is taken for the job's")
	}
}

func TestSomeoneJoiningTheServiceEndsTheLimit(t *testing.T) {
	f, l := serviceLimiter(t)
	joined := false
	cgroup := l.service.cgroup
	l.service.cgroup = func(pid int32) string {
		if f.weight == "20" {
			joined = true
			return "/other.service"
		}
		return cgroup(pid)
	}
	_, err := l.apply("s1", secretCommand, 41, testJob, 20, 0)
	if err == nil || !joined || f.weight != "100" || len(records(t)) != 0 {
		t.Fatalf("err=%v joined=%v weight=%s records=%v", err, joined, f.weight, records(t))
	}
}

func TestUndoLeavesWhatAnInnerSessionStarted(t *testing.T) {
	// The inner shell stands for a session the limit leaves out: it was there
	// before, and starts something at nice 15 of its own choice afterwards.
	job, _, say := shell(t, `sh -c 'echo $$; while [ ! -e "$0" ]; do sleep 0.01; done; nice -n 15 sleep 30 >/dev/null & echo $!; wait' "$HOBB_HOME/go" & read a; wait`)
	inner := say()
	time.Sleep(20 * time.Millisecond)
	l := realLimiter()
	r, err := l.apply("s1", "sh", job.Pid, []activity.Member{job}, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOBB_HOME"), "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	own := say()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if n, _ := rawGetNice(own.Pid); n == 15 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("nice did not run")
		}
	}
	if left, err := l.undo(r.ID); err != nil || len(left) != 0 {
		t.Fatalf("left=%v err=%v", left, err)
	}
	wantNice(t, job, 0)
	wantNice(t, inner, 0)
	wantNice(t, own, 15)
}

func TestNoLimitThisUserCannotUndo(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to become someone else")
	}
	job, _, _ := shell(t, "read a")
	l := realLimiter()
	l.restorable = func(nice int) bool { return nice >= 10 }
	if _, err := l.apply("s1", "sh", job.Pid, []activity.Member{job}, 20, 0); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("err = %v", err)
	}
	wantNice(t, job, 0)
	if len(records(t)) != 0 {
		t.Fatal("a refused limit is on record")
	}
	// The real check, asked by a process without the right.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for user, want := range map[uint32]string{0: "true", 65534: "false"} {
		b, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := os.MkdirTemp("", "nice") // readable by the other user, unlike t.TempDir
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		copied := filepath.Join(dir, "test")
		if err := errors.Join(os.Chmod(dir, 0o755), os.WriteFile(copied, b, 0o755)); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(copied, "-test.run=^TestHelperMayLowerNice$", "-test.v")
		cmd.Dir, cmd.Env = "/", append(os.Environ(), "MAY_LOWER_NICE=ask")
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: user, Gid: user}}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "may lower: "+want) {
			t.Errorf("user %d: %v %s", user, err, out)
		}
	}
}

func TestHelperMayLowerNice(t *testing.T) {
	if os.Getenv("MAY_LOWER_NICE") == "" {
		t.Skip("run by TestNoLimitThisUserCannotUndo")
	}
	t.Logf("may lower: %v", mayLowerNice(0))
}
