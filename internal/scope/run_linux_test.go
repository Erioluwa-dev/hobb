package scope_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const (
	job1 = int32(501)
	job2 = int32(502)
	job3 = int32(503)
)

// newRunBox has room for 4 GiB of jobs: 5 are available and 1 is kept free.
func newRunBox(t *testing.T) (*box, scope.Entrance) {
	b, e := newBox(t)
	for _, pid := range []int32{job1, job2, job3} {
		b.cgroups[pid] = own
	}
	b.dead = map[int32]bool{}
	b.slice(e, map[string]string{"memory.max": fmt.Sprint(6 * gib), "memory.current": "0"})
	return b, e
}

func want(session string, mem uint64, cpus int) scope.Request {
	return scope.Request{Session: session, Agent: "claude", Label: "make", Memory: mem, CPUs: cpus}
}

// fills makes the job's scope hold n bytes, which the machine then lacks.
func (b *box) fills(e scope.Entrance, j scope.Job, n uint64, populated int) {
	b.t.Helper()
	dir := filepath.Join(e.CgroupRoot, j.Scope)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		b.t.Fatal(err)
	}
	for file, v := range map[string]string{"memory.current": fmt.Sprint(n), "memory.stat": "inactive_file 0\n",
		"cgroup.events": fmt.Sprintf("populated %d\nfrozen 0\n", populated)} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(v), 0o600); err != nil {
			b.t.Fatal(err)
		}
	}
}

func refused(t *testing.T, err error, says string) {
	t.Helper()
	var r *scope.Refusal
	if !errors.As(err, &r) || !strings.Contains(r.Short, says) {
		t.Errorf("err = %v, want a refusal with %q", err, says)
	}
}

func TestRunCapsAtWhatWasAsked(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(b.calls); got != fmt.Sprintf("[start hobb.slice %d %d weight 200]", job1, 3*gib) {
		t.Error(got)
	}
	if b.cgroups[job1] != j.Scope || j.Cap != 3*gib {
		t.Errorf("in %q, job %+v", b.cgroups[job1], j)
	}
}

func TestAJobMayGrowPastWhatIsKept(t *testing.T) {
	for _, c := range []struct{ mem, max, kept, cap uint64 }{
		{2 * gib, 3 * gib, 2 * gib, 3 * gib},
		{2 * gib, 100 * gib, 2 * gib, 6 * gib}, // never past the slice
		{2 * gib, gib, 2 * gib, 2 * gib},       // nor below what is kept
		{0, 3 * gib, gib, 3 * gib},
	} {
		_, e := newRunBox(t)
		r := want("session-a", c.mem, 1)
		r.Max = c.max
		if j, err := e.Start(job1, r, nil); err != nil || j.Memory != c.kept || j.Cap != c.cap || e.Outstanding() != c.kept {
			t.Errorf("%+v: %+v %v, outstanding %d", c, j, err, e.Outstanding())
		}
	}
}

func TestAGuessedSizeIsNotTheCap(t *testing.T) {
	_, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 0, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	if j.Memory != gib || j.Cap != 6*gib/4*3 || j.Sized {
		t.Errorf("%+v", j)
	}
}

func TestAPromiseLastsAsLongAsTheJob(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	second := func() error {
		_, err := e.Start(job2, want("session-b", 2*gib, 1), nil)
		return err
	}
	// Hours later the job still has not grown, and what it was promised is still its.
	b.now = b.now.Add(5 * time.Hour)
	refused(t, second(), "no room for 2.0 GB")
	// Grown, its memory is in the machine's numbers and is not counted twice.
	b.fills(e, j, 2*gib, 1)
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(2 * gib)})
	b.available = 3 * gib
	if n := e.Outstanding(); n != gib {
		t.Errorf("outstanding %d, want 1 GiB", n)
	}
	refused(t, second(), "no room")
	// The process that asked is gone, but something it started runs on.
	b.dead[job1] = true
	refused(t, second(), "no room")
	// Empty, it holds nothing.
	b.fills(e, j, 0, 0)
	b.slice(e, map[string]string{"memory.current": "0"})
	b.available = 5 * gib
	if err := second(); err != nil {
		t.Errorf("after the job ended: %v", err)
	}
}

func TestAReusedPidHoldsNothing(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	e.Born = func(pid int32) (uint64, bool) { return uint64(pid) + 9000, true }
	if n := e.Outstanding(); n != 0 {
		t.Errorf("another process with the pid holds %d", n)
	}
	b.now = b.now.Add(time.Second)
	if _, err := e.Start(job2, want("session-b", 4*gib, 1), nil); err != nil {
		t.Error(err)
	}
}

func TestAnotherBootHoldsNothing(t *testing.T) {
	_, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	e.Boot = func() string { return "next" }
	if n := e.Outstanding(); n != 0 {
		t.Errorf("%d", n)
	}
}

func TestManyAtOnceNeverGetMoreThanThereIs(t *testing.T) {
	_, e := newRunBox(t)
	e.CPUs = 100
	var mu sync.Mutex // the box is not made for two at once
	groups := map[int32]string{}
	e.Cgroup = func(pid int32) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if g := groups[pid]; g != "" {
			return g, nil
		}
		return own, nil
	}
	e.Systemd = lockedSystemd{&mu, groups}
	e.Now, e.Sleep = time.Now, time.Sleep
	var wg sync.WaitGroup
	got := make(chan bool, 20)
	for i := range int32(20) {
		wg.Go(func() {
			_, err := e.Start(600+i, want(fmt.Sprintf("session-%d", i), gib, 1), nil)
			got <- err == nil
		})
	}
	wg.Wait()
	close(got)
	n := 0
	for ok := range got {
		if ok {
			n++
		}
	}
	if n < 1 || n > 4 || e.Outstanding() != uint64(n)*gib {
		t.Errorf("%d jobs of 1 GiB got in, %d promised; there is room for 4", n, e.Outstanding())
	}
}

type lockedSystemd struct {
	mu     *sync.Mutex
	groups map[int32]string
}

func (lockedSystemd) Root() (string, error)                   { return "/", nil }
func (lockedSystemd) LimitSlice(string, uint64, uint64) error { return nil }
func (s lockedSystemd) StartScope(name, slice string, pid int32, _, _ uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.groups[pid] = "/" + slice + "/" + name
	return nil
}

func TestWhatCanNeverFitIsRefusedAtOnce(t *testing.T) {
	b, e := newRunBox(t)
	start := b.now
	r := want("session-a", 7*gib, 1)
	r.Wait = time.Hour
	_, err := e.Start(job1, r, nil)
	refused(t, err, "can never fit")
	r = want("session-a", gib, 5)
	r.Wait = time.Hour
	_, err = e.Start(job1, r, nil)
	refused(t, err, "5 cpus can never fit")
	if b.now != start || len(b.calls) != 0 {
		t.Errorf("waited %v, calls %q", b.now.Sub(start), b.calls)
	}
}

func TestRunWaitsUntilTheJobBeforeItEnds(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", gib, 3), nil); err != nil {
		t.Fatal(err)
	}
	start, told := b.now, 0
	b.onSleep = func() {
		if b.now.Sub(start) >= 30*time.Second {
			b.dead[job1] = true
		}
	}
	r := want("session-b", gib, 2) // cores, too, are given once
	r.Wait = time.Minute
	_, err := e.Start(job2, r, func(b scope.Budget) {
		if told++; len(b.Holding) != 1 || b.Cores != 1 {
			t.Errorf("told %+v", b)
		}
	})
	if waited := b.now.Sub(start); err != nil || waited < 30*time.Second || waited > 32*time.Second || told != 1 {
		t.Errorf("%v after %v, told %d times", err, waited, told)
	}
}

func TestAWaiterThatGaveUpIsForgotten(t *testing.T) {
	b, e := newRunBox(t)
	b.available = gib
	r := want("session-a", 2*gib, 1)
	r.Wait = 5 * time.Second
	_, err := e.Start(job1, r, nil)
	refused(t, err, "within 5s")
	if got, err := e.Budget(0); err != nil || len(got.Waiting) != 0 || len(got.Holding) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

// A small job may pass one that does not fit yet, but not for ever, and neither
// may the commands that enter lets in.
func TestABigJobGetsItsTurn(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 4 * gib // 3 for jobs
	big := want("session-a", 4*gib, 1)
	big.Wait = time.Hour
	passed := 0
	var entered error
	b.onSleep = func() {
		b.onSleep = nil // only the big one's first pause
		for pid := job2; pid < job2+5; pid++ {
			b.cgroups[pid] = own
			if _, err := e.Start(pid, want("session-b", gib/2, 1), nil); err == nil {
				passed++
				b.dead[pid] = true // over at once
			}
		}
		b.available = 4*gib + gib/2
		entered = e.Enter(shell, id, 0)
		b.available = 5 * gib
	}
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)}) // so that it could fit one day
	b.slice(e, map[string]string{"memory.max": fmt.Sprint(6 * gib)})
	if _, err := e.Start(job1, big, nil); err != nil {
		t.Fatal(err)
	}
	if passed != 3 {
		t.Errorf("%d jobs passed the big one, want 3", passed)
	}
	refused(t, entered, "MiB")
}

func TestARunInsideARunUsesItsPlace(t *testing.T) {
	b, e := newRunBox(t)
	outer, err := e.Start(job1, want("session-a", 4*gib, 4), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.cgroups[job2] = b.cgroups[job1] // as /proc writes it
	calls := len(b.calls)
	in, err := e.Start(job2, want("session-a", 4*gib, 4), nil)
	if err != nil || !in.Nested || in.ID != outer.ID || len(b.calls) != calls {
		t.Errorf("%+v %v, %d new calls", in, err, len(b.calls)-calls)
	}
}

func TestRunLeavesOthersUnitsAlone(t *testing.T) {
	for name, set := range map[string]func(*box, *scope.Entrance){
		"a unit of its own": func(b *box, _ *scope.Entrance) { b.cgroups[job1] = "/system.slice/render.service" },
		"a service and no agent": func(b *box, e *scope.Entrance) {
			b.cgroups[job1] = "/system.slice/nightly.service"
			e.Processes = func() (scope.Snapshot, error) { return processes{{Pid: self, Name: "hobb", PPid: 1}}, nil }
		},
	} {
		b, e := newRunBox(t)
		set(b, &e)
		if _, err := e.Start(job1, want("session-a", gib, 1), nil); !errors.Is(err, scope.ErrLeft) || len(b.calls) != 0 {
			t.Errorf("%s: %v, calls %q", name, err, b.calls)
		}
	}
	// A person's shell has no agent and no service.
	b, e := newRunBox(t)
	b.cgroups[job1] = "/user.slice/user-1000.slice/session-3.scope"
	e.Processes = func() (scope.Snapshot, error) { return processes{{Pid: self, Name: "hobb", PPid: 1}}, nil }
	if _, err := e.Start(job1, want("shell-00000300", gib, 1), nil); err != nil {
		t.Error(err)
	}
}

func TestADetachedLoopStillWaitsItsTurn(t *testing.T) {
	const other = "/system.slice/nightly.service"
	for name, c := range map[string]struct {
		group string
		ids   []string
		agent string
		moved bool
	}{
		"left by its agent":          {own, []string{"session-a"}, "claude", true},
		"never an agent's":           {own, nil, "claude", false},
		"in a service with no agent": {other, []string{"session-a"}, "claude", false},
		"its agents are gone":        {own, []string{"session-a"}, "sshd", false},
	} {
		b, e := newRunBox(t)
		b.cgroups[job1] = c.group
		e.Processes = func() (scope.Snapshot, error) {
			return processes{{Pid: agent, Name: c.agent, PPid: 1}, {Pid: job1, Name: "hobb", PPid: 1}, {Pid: self, Name: "hobb", PPid: 1}}, nil
		}
		e.Sessions = func(pid int32) []string {
			if pid == job1 {
				return c.ids
			}
			return nil
		}
		_, err := e.Start(job1, want("session-a", gib, 1), nil)
		if c.moved && err != nil || !c.moved && !errors.Is(err, scope.ErrLeft) || len(b.calls) > 0 != c.moved {
			t.Errorf("%s: %v, calls %q", name, err, b.calls)
		}
	}
}

func TestAFailedMoveGivesThePlaceBack(t *testing.T) {
	b, e := newRunBox(t)
	b.fail["start"] = errors.New("no bus")
	var r *scope.Refusal
	if _, err := e.Start(job1, want("session-a", gib, 1), nil); err == nil || errors.As(err, &r) {
		t.Errorf("%v", err)
	}
	if n := e.Outstanding(); n != 0 {
		t.Errorf("still holds %d", n)
	}
}

func TestRunWithoutALedgerIsNoRefusal(t *testing.T) {
	_, e := newRunBox(t)
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(home.Env, file)
	var r *scope.Refusal
	if _, err := e.Start(job1, want("session-a", gib, 1), nil); err == nil || errors.As(err, &r) {
		t.Errorf("%v", err)
	}
}

func TestABrokenLedgerIsReplaced(t *testing.T) {
	_, e := newRunBox(t)
	file, err := home.File("budget.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(job1, want("session-a", gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	var got struct{ Grants []map[string]any }
	if err != nil || json.Unmarshal(b, &got) != nil || len(got.Grants) != 1 {
		t.Errorf("%s %v", b, err)
	}
}

// A stopped process that holds the lock hides what others were promised.
func TestALockedLedgerIsARefusal(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	file, err := home.File("budget.json.lock")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	_, err = e.Start(job2, want("session-b", gib, 1), nil)
	refused(t, err, "locked")
	refused(t, e.Enter(shell, id, 0), "MiB") // it can still read, and there is no room
	if len(b.calls) != 1 {
		t.Errorf("%q", b.calls)
	}
}

func TestWithoutABootNothingIsForgotten(t *testing.T) {
	_, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	boot := e.Boot
	e.Boot = func() string { return "" }
	var r *scope.Refusal
	if _, err := e.Start(job2, want("session-b", gib, 1), nil); err == nil || errors.As(err, &r) {
		t.Errorf("%v", err)
	}
	e.Boot = boot
	if n := e.Outstanding(); n != 4*gib {
		t.Errorf("outstanding %d", n)
	}
}

// Commands that enter lets in pass a waiting job too, and only for so long.
func TestEntersCannotPassForEver(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 4 * gib
	big := want("session-a", 4*gib, 1)
	big.Wait = 25 * time.Minute
	start := b.now
	var in, out []time.Duration
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)})
	next := start.Add(time.Minute)
	b.onSleep = func() {
		if b.now.Before(next) {
			return
		}
		next = next.Add(time.Minute)
		b.cgroups[shell] = own
		if err := e.Enter(shell, id, 0); err == nil {
			in = append(in, b.now.Sub(start).Round(time.Minute))
		} else {
			out = append(out, b.now.Sub(start).Round(time.Minute))
		}
	}
	_, err := e.Start(job1, big, nil)
	refused(t, err, "within 25m")
	if len(in) < 12 || len(out) < 8 || out[0] != 11*time.Minute || in[len(in)-1] < 21*time.Minute {
		t.Errorf("in at %v, out at %v", in, out)
	}
}

func TestAJobKnowsItWasKilledForMemory(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", gib, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.fills(e, j, gib, 1)
	if n := j.Killed(); n != 0 {
		t.Errorf("no record, %d", n)
	}
	events := "low 0\nhigh 0\nmax 9\noom 2\noom_kill 1\noom_group_kill 0\n"
	if err := os.WriteFile(filepath.Join(e.CgroupRoot, j.Scope, "memory.events"), []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := j.Killed(); n != 1 {
		t.Errorf("%d, want 1", n)
	}
}

func TestTheLedgerKeepsNoArguments(t *testing.T) {
	_, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	file, err := home.File("budget.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Grants []map[string]any }
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	known := []string{"id", "session", "agent", "label", "memory_bytes", "sized", "cap_bytes", "cpus", "pid", "start_ticks", "boot_id", "scope", "at", "for", "enter"}
	for k := range got.Grants[0] {
		if !slices.Contains(known, k) {
			t.Errorf("the ledger holds %q; is it free of commands and paths?", k)
		}
	}
}

func TestCaller(t *testing.T) {
	const c, x = "11111111-claude", "22222222-codex"
	both := map[string]string{"CLAUDE_CODE_SESSION_ID": c, "CODEX_THREAD_ID": x}
	for name, tc := range map[string]struct {
		above, session string
		env            map[string]string
	}{
		"claude":              {"claude", c, both},
		"codex inside claude": {"codex", x, both},
		"given":               {"claude", "my-own-session", map[string]string{"HOBB_SESSION": "my-own-session", "CLAUDE_CODE_SESSION_ID": c}},
		"no id":               {"opencode", "opencode-00000200", nil},
		"a bad id":            {"claude", "claude-00000200", map[string]string{"CLAUDE_CODE_SESSION_ID": "../../x"}},
	} {
		_, e := newRunBox(t)
		e.Processes = func() (scope.Snapshot, error) {
			return processes{{Pid: agent, Name: tc.above, PPid: 1}, {Pid: self, Name: "hobb", PPid: agent}}, nil
		}
		if session, kind := e.Caller(func(k string) string { return tc.env[k] }); session != tc.session || kind != tc.above {
			t.Errorf("%s: %q %q", name, session, kind)
		}
	}
}

// A failed build may leave helpers behind. They keep what they use, not the
// room and the cores the build was promised.
func TestWhatAFailedJobLeavesHoldsOnlyWhatItUses(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 4), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.fills(e, j, gib, 1)
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)})
	b.available = 4 * gib
	b.dead[job1] = true
	_, err = e.Start(job2, want("session-b", 2*gib, 2), nil)
	refused(t, err, "no room")
	e.Failed(j)
	if n := e.Outstanding(); n != 0 {
		t.Errorf("outstanding %d, want 0", n)
	}
	if got, err := e.Budget(0); err != nil || len(got.Holding) != 1 || got.Cores != 4 {
		t.Errorf("%+v %v, want the leftovers shown and all cores free", got, err)
	}
	if _, err := e.Start(job2, want("session-b", 2*gib, 2), nil); err != nil {
		t.Errorf("beside the leftovers: %v", err)
	}
}

// Running a small command smaller does not help when the room is kept for
// another job, so the refusal has to say so.
func TestARefusalNamesTheJobItKeepsRoomFor(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 4 * gib
	big := want("session-a", 4*gib, 1)
	big.Label, big.Wait = "build-apk.sh", 15*time.Minute
	b.slice(e, map[string]string{"memory.current": fmt.Sprint(gib)})
	start, looked := b.now, false
	var early, late error
	earlyTried := false
	b.onSleep = func() {
		switch at := b.now.Sub(start); {
		case at >= time.Minute && !earlyTried:
			earlyTried, b.cgroups[shell] = true, own
			early = e.Enter(shell, id, 0)
		case at >= 12*time.Minute && !looked:
			looked, b.cgroups[shell] = true, own
			late = e.Enter(shell, id, 0)
		}
	}
	_, _ = e.Start(job1, big, nil)
	if early != nil {
		t.Errorf("before its turn was closed: %v", early)
	}
	refused(t, late, "4096 MiB of it for build-apk.sh, which is next in line")
}

// A failed limit setup gives the promise back, whether it is the slice or the scope.
func TestAnyLimitSetupFailureReleasesThePlace(t *testing.T) {
	for name, set := range map[string]func(*box, *scope.Entrance){
		"limit denied": func(b *box, e *scope.Entrance) {
			b.fail["limit"] = errors.New("permission denied")
			_ = os.Remove(filepath.Join(e.CgroupRoot, scope.Slice, "memory.max"))
		},
		"scope denied":     func(b *box, _ *scope.Entrance) { b.fail["start"] = errors.New("permission denied") },
		"move never lands": func(b *box, _ *scope.Entrance) { b.stuck = true },
	} {
		t.Run(name, func(t *testing.T) {
			b, e := newRunBox(t)
			set(b, &e)
			_, err := e.Start(job1, want("session-a", gib, 1), nil)
			var r *scope.Refusal
			if err == nil || errors.As(err, &r) {
				t.Fatalf("err = %v", err)
			}
			got, berr := e.Budget(0)
			if berr != nil || e.Outstanding() != 0 || len(got.Holding) != 0 || len(got.Waiting) != 0 {
				t.Errorf("still holds: %+v, budget %+v, err %v", e.Outstanding(), got, berr)
			}
		})
	}
}

// A waiter whose ledger cannot be read at the end is not left in the queue.
func TestALedgerThatCannotBeReadForgetsItsWaiter(t *testing.T) {
	b, e := newRunBox(t)
	b.available = 0 // the first look queues only
	lock, err := home.File("budget.json.lock")
	if err != nil {
		t.Fatal(err)
	}
	var held *os.File
	var unlocked chan struct{}
	b.onSleep = func() {
		if held != nil {
			return
		}
		var ferr error
		held, ferr = os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
		if ferr != nil {
			t.Fatal(ferr)
		}
		if ferr := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); ferr != nil {
			t.Fatal(ferr)
		}
		unlocked = make(chan struct{})
		go func(f *os.File) {
			time.Sleep(700 * time.Millisecond)
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			close(unlocked)
		}(held)
		b.now = b.now.Add(20 * time.Second)
	}
	r := want("session-a", gib, 1)
	r.Wait = 10 * time.Second
	_, err = e.Start(job1, r, nil)
	if held != nil {
		defer func() {
			<-unlocked
			held.Close()
		}()
	}
	refused(t, err, "locked")
	got, berr := e.Budget(0)
	if berr != nil || len(got.Waiting) != 0 || len(got.Holding) != 0 {
		t.Errorf("after failure: %+v, %v", got, berr)
	}
}

// A ledger entry that only looks like a hobb scope cannot exempt a job from limits.
func TestAMisleadingNestedGrantIsNotTrusted(t *testing.T) {
	const validID = "hobb-session-a-0000beef.scope"
	for name, c := range map[string]struct {
		scope, id, session string
		wantErr            bool
	}{
		"another slice": {"/system.slice/agent.service", validID, "session-a", false},
		"wrong slice":   {"/system.slice/" + validID, validID, "session-a", true},
		"wrong parent":  {"/hobb.slice/sub/" + validID, validID, "session-a", false},
		"wrong id":      {"/hobb.slice/other.scope", validID, "session-a", false},
		"wrong session": {"/hobb.slice/" + validID, validID, "session-b", false},
	} {
		t.Run(name, func(t *testing.T) {
			b, e := newRunBox(t)
			g := scope.Grant{ID: c.id, Session: c.session, Memory: gib, Cap: gib, Pid: job1,
				Start: uint64(job1), Boot: "boot", Scope: c.scope, At: b.now, CPUs: 1, Sized: true}
			raw, err := json.Marshal(struct {
				Grants []scope.Grant `json:"grants"`
			}{[]scope.Grant{g}})
			if err != nil {
				t.Fatal(err)
			}
			file, err := home.File("budget.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			b.cgroups[job2] = c.scope
			j, err := e.Start(job2, want("session-a", gib, 1), nil)
			if c.wantErr {
				if !errors.Is(err, scope.ErrLeft) || j.Nested {
					t.Errorf("err = %v, job %+v", err, j)
				}
				return
			}
			if err != nil || j.Nested || b.cgroups[job2] == c.scope || !strings.HasPrefix(b.cgroups[job2], "/hobb.slice/") {
				t.Errorf("err = %v, job %+v, cgroup %q", err, j, b.cgroups[job2])
			}
		})
	}
}

type misplaced struct{ *box }

func (m misplaced) StartScope(name, slice string, pid int32, weight, max uint64) error {
	m.calls = append(m.calls, fmt.Sprintf("start %s %d %d", slice, pid, max))
	if m.fail["start"] == nil && !m.stuck {
		m.cgroups[pid] = "/elsewhere.slice/" + name
	}
	return m.fail["start"]
}

// A move that lands the process outside the hobb slice is not a successful setup.
func TestAMoveOutsideTheSliceIsAFailedSetup(t *testing.T) {
	b, e := newRunBox(t)
	e.Systemd = misplaced{b}
	_, err := e.Start(job1, want("session-a", gib, 1), nil)
	var r *scope.Refusal
	if err == nil || errors.As(err, &r) {
		t.Fatalf("err = %v", err)
	}
	got, berr := e.Budget(0)
	if berr != nil || e.Outstanding() != 0 || len(got.Holding) != 0 || len(got.Waiting) != 0 {
		t.Errorf("still holds: %+v, budget %+v, err %v", e.Outstanding(), got, berr)
	}
}

// A nested run reuses its outer scope, and verification reads that scope's files.
func TestANestedRunUsesTheScopesRealLimits(t *testing.T) {
	b, e := newRunBox(t)
	outer, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.cgroups[job2] = b.cgroups[job1]
	in, err := e.Start(job2, want("session-a", 3*gib, 2), nil)
	if err != nil || !in.Nested || in.ID != outer.ID || in.Scope != outer.Scope {
		t.Fatalf("job %+v, err %v", in, err)
	}
	if err := in.VerifyLimits(); err == nil {
		t.Fatal("verified a nested job without kernel files")
	}
	writeLimits(t, e, in, map[string]string{
		"memory.max": fmt.Sprintf("%d\n", 3*gib),
		"cpu.weight": "200\n",
	})
	if err := in.VerifyLimits(); err != nil {
		t.Fatalf("nested job's real limits rejected: %v", err)
	}
}

var nestedMismatches = map[string]struct{ outer, inner scope.Request }{
	"less memory": {want("session-a", 3*gib, 2), want("session-a", 2*gib, 2)},
	"other cpus":  {want("session-a", 3*gib, 2), want("session-a", 3*gib, 1)},
	"other cap": {
		func() scope.Request { r := want("session-a", 3*gib, 2); r.Max = 4 * gib; return r }(),
		want("session-a", 3*gib, 2),
	},
}

// A strict nested run cannot get different limits from the scope it is already in.
func TestANestedRunWithOtherLimitsIsRejected(t *testing.T) {
	for name, c := range nestedMismatches {
		t.Run(name, func(t *testing.T) {
			b, e := newRunBox(t)
			if _, err := e.Start(job1, c.outer, nil); err != nil {
				t.Fatal(err)
			}
			b.cgroups[job2] = b.cgroups[job1]
			calls := len(b.calls)
			inner := c.inner
			inner.Strict = true
			in, err := e.Start(job2, inner, nil)
			if err == nil || in.Nested || len(b.calls) != calls {
				t.Errorf("err = %v, job %+v, %d new calls", err, in, len(b.calls)-calls)
			}
		})
	}
}

// Without strict limits, a nested run keeps its outer scope and limits.
func TestANestedRunWithoutStrictKeepsItsOuterLimits(t *testing.T) {
	for name, c := range nestedMismatches {
		t.Run(name, func(t *testing.T) {
			b, e := newRunBox(t)
			outer, err := e.Start(job1, c.outer, nil)
			if err != nil {
				t.Fatal(err)
			}
			b.cgroups[job2] = b.cgroups[job1]
			calls := len(b.calls)
			in, err := e.Start(job2, c.inner, nil)
			if err != nil || !in.Nested || in.ID != outer.ID || in.Scope != outer.Scope ||
				in.Memory != outer.Memory || in.Cap != outer.Cap || in.CPUs != outer.CPUs ||
				len(b.calls) != calls {
				t.Errorf("err = %v, job %+v, outer %+v, %d new calls", err, in, outer, len(b.calls)-calls)
			}
		})
	}
}

// A short job queued behind an active one looks again at once, not only after
// the full second it used to sleep.
func TestAShortJobQueuedBehindAnActiveOneRetriesQuickly(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	start := b.now
	var pauses []time.Duration
	b.onSleep = func() {
		pauses = append(pauses, b.now.Sub(start))
		b.dead[job1] = true // the active job ends before the first retry
	}
	r := want("session-b", gib, 1)
	r.Wait = 5 * time.Second
	if _, err := e.Start(job2, r, nil); err != nil {
		t.Fatal(err)
	}
	if waited := b.now.Sub(start); waited != 50*time.Millisecond || !slices.Equal(pauses, []time.Duration{50 * time.Millisecond}) {
		t.Errorf("started after %v, pauses %v, want 50ms once", waited, pauses)
	}
}

// Retries back off from 50ms to the old second without passing the deadline.
func TestRetryWaitsBackOffAndStopAtTheDeadline(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	start := b.now
	var gaps []time.Duration
	var last time.Time = start
	b.onSleep = func() {
		gaps = append(gaps, b.now.Sub(last))
		last = b.now
	}
	r := want("session-b", gib, 1)
	r.Wait = 5 * time.Second
	_, err := e.Start(job2, r, nil)
	refused(t, err, "within 5s")
	want := []time.Duration{
		50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond,
		400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second,
		time.Second, 450 * time.Millisecond,
	}
	if !slices.Equal(gaps, want) {
		t.Errorf("pauses %v, want %v", gaps, want)
	}
	if waited := b.now.Sub(start); waited != 5*time.Second {
		t.Errorf("gave up after %v, want 5s", waited)
	}
	if got, err := e.Budget(0); err != nil || len(got.Waiting) != 0 {
		t.Errorf("still waiting: %+v, %v", got, err)
	}
}

// One launch reads the boot id once, not again for the ledger lookups it does.
func TestStartReadsBootOnce(t *testing.T) {
	_, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	boot := e.Boot
	reads := 0
	e.Boot = func() string {
		reads++
		return boot()
	}
	if _, err := e.Start(job2, want("session-b", gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Errorf("Boot called %d times, want 1", reads)
	}
}

// A start that is refused after checking room asks the manager root only once.
func TestARefusalDoesNotAskTheManagerRootAgain(t *testing.T) {
	b, e := newRunBox(t)
	if _, err := e.Start(job1, want("session-a", 4*gib, 1), nil); err != nil {
		t.Fatal(err)
	}
	before := b.roots
	_, err := e.Start(job2, want("session-b", gib, 1), nil)
	refused(t, err, "no room")
	if got := b.roots - before; got != 1 {
		t.Errorf("Root called %d times, want 1", got)
	}
}
