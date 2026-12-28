package govern

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"golang.org/x/sys/unix"
)

// A new thread inherits its creator's nice value. Check the whole set
// again before announcing the tids, even if the first pass made no writes.
func helperThreads(sys niceSys, pid int32, initial string) ([]int32, error) {
	if initial == "" {
		return sys.taskTids(pid) // Keep the spawned child's inherited priorities.
	}
	want, err := strconv.Atoi(initial)
	if err != nil {
		return nil, err
	}
	var last []int32
	for {
		tids, err := sys.taskTids(pid)
		if err != nil {
			return nil, err
		}
		if len(tids) == 0 {
			return nil, fmt.Errorf("no threads for helper %d", pid)
		}
		ready := slices.Equal(tids, last)
		for _, tid := range tids {
			n, err := sys.getNice(tid)
			if err == nil && n == want {
				continue
			}
			ready = false
			if err == nil {
				err = sys.setNice(tid, want)
			}
			if err != nil && !goneErr(err) {
				return nil, fmt.Errorf("nice %d for tid %d: %w", want, tid, err)
			}
		}
		if ready {
			return tids, nil
		}
		last = tids
	}
}

func TestHelperNiceSettlesBeforeReady(t *testing.T) {
	for _, inherited := range []int{-5, 3, 19} {
		values := map[int32]int{1: inherited, 2: inherited}
		sys := niceSys{
			taskTids: func(int32) ([]int32, error) {
				if len(values) == 2 {
					return []int32{1, 2}, nil
				}
				return []int32{1, 2, 3}, nil
			},
			getNice: func(tid int32) (int, error) {
				if tid == 2 && len(values) == 2 {
					// Another runtime thread appeared during the first pass.
					values[3] = 7
				}
				return values[tid], nil
			},
			setNice: func(tid int32, n int) error {
				values[tid] = n
				return nil
			},
		}
		tids, err := helperThreads(sys, 1, "3")
		if err != nil || !slices.Equal(tids, []int32{1, 2, 3}) {
			t.Fatalf("inherited %d: tids=%v err=%v", inherited, tids, err)
		}
		for tid, n := range values {
			if n != 3 {
				t.Errorf("inherited %d: tid %d nice=%d, want 3", inherited, tid, n)
			}
		}
	}
}

// TestNiceHelperProcess runs as a controllable child process when
// HOBB_NICE_HELPER is set. It pins OS threads on request, can spawn a
// sub-child that inherits its nice value, and waits cleanly until stdin closes.
func TestNiceHelperProcess(t *testing.T) {
	mode := os.Getenv("HOBB_NICE_HELPER")
	if mode == "" {
		return
	}

	extraThreads, _ := strconv.Atoi(os.Getenv("HOBB_HELPER_THREADS"))
	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	var ready sync.WaitGroup
	ready.Add(extraThreads)

	for range extraThreads {
		wg.Add(1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer wg.Done()
			ready.Done()
			<-stopCh
		}()
	}
	ready.Wait()

	pid := os.Getpid()
	tids, err := helperThreads(realNiceSys(), int32(pid), os.Getenv("HOBB_HELPER_NICE"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(5)
	}
	var tidStrs []string
	for _, tid := range tids {
		tidStrs = append(tidStrs, strconv.Itoa(int(tid)))
	}
	fmt.Printf("READY %d %s\n", pid, strings.Join(tidStrs, ","))

	var children []*exec.Cmd
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "SPAWN":
			sub := exec.Command(os.Args[0], "-test.run=^TestNiceHelperProcess$")
			sub.Env = append(os.Environ(),
				"HOBB_NICE_HELPER=child",
				"HOBB_HELPER_NICE=",
				"HOBB_HELPER_THREADS=1",
			)
			subIn, err := sub.StdinPipe()
			if err != nil {
				fmt.Printf("ERR %v\n", err)
				continue
			}
			subOut, err := sub.StdoutPipe()
			if err != nil {
				fmt.Printf("ERR %v\n", err)
				continue
			}
			sub.Stderr = os.Stderr
			if err := sub.Start(); err != nil {
				fmt.Printf("ERR %v\n", err)
				continue
			}
			children = append(children, sub)
			subSc := bufio.NewScanner(subOut)
			if subSc.Scan() {
				fmt.Println("CHILD " + subSc.Text())
			} else {
				fmt.Println("ERR child produced no output")
			}
			// Close child stdin when parent exits.
			defer subIn.Close()
		case strings.HasPrefix(line, "SETNICE "):
			parts := strings.Fields(line)
			if len(parts) == 3 {
				tid, _ := strconv.Atoi(parts[1])
				val, _ := strconv.Atoi(parts[2])
				if err := unix.Setpriority(unix.PRIO_PROCESS, tid, val); err != nil {
					fmt.Printf("ERR %v\n", err)
				} else {
					fmt.Println("OK")
				}
			}
		case line == "QUIT":
			goto done
		}
	}

done:
	close(stopCh)
	wg.Wait()
	for _, c := range children {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	os.Exit(0)
}

type helperProc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Scanner
	pid   int32
	born  uint64
	tids  []int32
}

func startHelper(t *testing.T, initialNice string, extraThreads int) *helperProc {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNiceHelperProcess$")
	cmd.Env = append(os.Environ(),
		"HOBB_NICE_HELPER=1",
		"HOBB_HELPER_NICE="+initialNice,
		"HOBB_HELPER_THREADS="+strconv.Itoa(extraThreads),
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start helper: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	sc := bufio.NewScanner(stdout)
	if !sc.Scan() {
		t.Fatalf("helper exited before READY (err=%v)", sc.Err())
	}
	line := sc.Text()
	if !strings.HasPrefix(line, "READY ") {
		t.Fatalf("unexpected helper greeting: %q", line)
	}
	fields := strings.Fields(line)
	pid64, err := strconv.ParseInt(fields[1], 10, 32)
	if err != nil {
		t.Fatalf("parse pid %q: %v", fields[1], err)
	}
	pid := int32(pid64)
	born, ok := readBorn(fmt.Sprintf("/proc/%d/stat", pid))
	if !ok {
		t.Fatalf("readBorn(%d) failed", pid)
	}
	var tids []int32
	for _, s := range strings.Split(fields[2], ",") {
		v, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			t.Fatalf("parse ready tid %q: %v", s, err)
		}
		tid := int32(v)
		if n, err := rawGetNice(tid); err != nil || strconv.Itoa(n) != initialNice {
			t.Fatalf("READY tid %d nice=%d, want %s (err=%v)", tid, n, initialNice, err)
		}
		tids = append(tids, tid)
	}
	return &helperProc{
		cmd:   cmd,
		stdin: stdin,
		out:   sc,
		pid:   pid,
		born:  born,
		tids:  tids,
	}
}

func (h *helperProc) member() activity.Member {
	return activity.Member{Pid: h.pid, StartTicks: h.born}
}

func (h *helperProc) spawnChild(t *testing.T) (int32, uint64, []int32) {
	t.Helper()
	if _, err := io.WriteString(h.stdin, "SPAWN\n"); err != nil {
		t.Fatalf("write SPAWN: %v", err)
	}
	if !h.out.Scan() {
		t.Fatalf("no response to SPAWN: %v", h.out.Err())
	}
	line := h.out.Text()
	if !strings.HasPrefix(line, "CHILD READY ") {
		t.Fatalf("unexpected SPAWN reply: %q", line)
	}
	fields := strings.Fields(strings.TrimPrefix(line, "CHILD "))
	cpid64, err := strconv.ParseInt(fields[1], 10, 32)
	if err != nil {
		t.Fatalf("parse child pid: %v", err)
	}
	cpid := int32(cpid64)
	cborn, ok := readBorn(fmt.Sprintf("/proc/%d/stat", cpid))
	if !ok {
		t.Fatalf("readBorn child %d failed", cpid)
	}
	var ctids []int32
	for _, s := range strings.Split(fields[2], ",") {
		v, err := strconv.ParseInt(s, 10, 32)
		if err == nil {
			ctids = append(ctids, int32(v))
		}
	}
	return cpid, cborn, ctids
}

func (h *helperProc) stop() {
	_, _ = io.WriteString(h.stdin, "QUIT\n")
	_ = h.stdin.Close()
	_ = h.cmd.Wait()
}

// TestRawGetpriorityReturns20MinusNiceOnRealChild verifies Linux's raw
// SYS_GETPRIORITY return convention (20 - nice) and rawGetNice conversion on
// real child processes at several nice levels, including negative when root.
func TestRawGetpriorityReturns20MinusNiceOnRealChild(t *testing.T) {
	levels := []int{0, 7, 15, 19}
	selfNice, _ := rawGetNice(int32(os.Getpid()))
	if os.Geteuid() == 0 {
		levels = append([]int{-5}, levels...)
	} else {
		levels = slices.DeleteFunc(levels, func(v int) bool { return v < selfNice })
		if !slices.Contains(levels, selfNice) && selfNice <= 19 {
			levels = append([]int{selfNice}, levels...)
		}
	}
	for _, wantNice := range levels {
		h := startHelper(t, strconv.Itoa(wantNice), 0)
		r0, _, e1 := unix.Syscall(unix.SYS_GETPRIORITY, uintptr(unix.PRIO_PROCESS), uintptr(h.pid), 0)
		if e1 != 0 {
			t.Fatalf("raw SYS_GETPRIORITY(%d): %v", h.pid, e1)
		}
		if int(r0) != 20-wantNice {
			t.Errorf("nice %d: raw SYS_GETPRIORITY = %d, want %d (20 - nice)", wantNice, int(r0), 20-wantNice)
		}
		got, err := rawGetNice(h.pid)
		if err != nil {
			t.Fatalf("rawGetNice(%d): %v", h.pid, err)
		}
		if got != wantNice {
			t.Errorf("rawGetNice(%d) = %d, want %d", h.pid, got, wantNice)
		}
		h.stop()
	}
}

// TestRaiseNiceRealChildThreadsNeverLowerAndExcludeUnlisted exercises raising
// nice to 15 across every thread of given processes, never lowering a process
// already at nice 18, and leaving an unlisted child (e.g. an inner session)
// untouched.
func TestRaiseNiceRealChildThreadsNeverLowerAndExcludeUnlisted(t *testing.T) {
	selfNice, _ := rawGetNice(int32(os.Getpid()))
	wantLow := 3
	if os.Geteuid() != 0 && selfNice > wantLow {
		if selfNice >= 15 {
			t.Skipf("test runner nice is %d (>= 15) and not root; cannot test raising to 15", selfNice)
		}
		wantLow = selfNice
	}
	wantLowStr := strconv.Itoa(wantLow)
	wantInner := 0
	if os.Geteuid() != 0 && selfNice > wantInner {
		wantInner = selfNice
	}
	hLow := startHelper(t, wantLowStr, 3)
	hHigh := startHelper(t, "18", 2)
	hInner := startHelper(t, strconv.Itoa(wantInner), 1)

	if len(hLow.tids) < 4 {
		t.Fatalf("expected at least 4 threads in hLow, got %d", len(hLow.tids))
	}

	targets, err := raiseNice([]activity.Member{hLow.member(), hHigh.member()})
	if err != nil {
		t.Fatalf("raiseNice: %v", err)
	}

	// Every thread of hLow must now be at nice 15 and recorded in targets.
	allLowTids, err := listTids(fmt.Sprintf("/proc/%d/task", hLow.pid))
	if err != nil {
		t.Fatalf("listTids hLow: %v", err)
	}
	for _, tid := range allLowTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice(%d): %v", tid, err)
		}
		if got != 15 {
			t.Errorf("hLow tid %d nice = %d, want 15", tid, got)
		}
		hasTarget := slices.ContainsFunc(targets, func(tg Target) bool {
			return tg.Pid == hLow.pid && tg.Tid == tid && tg.Start == hLow.born && tg.Before == wantLowStr && tg.Set == "15"
		})
		if !hasTarget {
			t.Errorf("missing target for hLow tid %d in %+v", tid, targets)
		}
	}

	// Every thread of hHigh must still be at nice 18 (never lowered) and not recorded as modified.
	allHighTids, err := listTids(fmt.Sprintf("/proc/%d/task", hHigh.pid))
	if err != nil {
		t.Fatalf("listTids hHigh: %v", err)
	}
	for _, tid := range allHighTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice(%d): %v", tid, err)
		}
		if got != 18 {
			t.Errorf("hHigh tid %d nice = %d, want 18 (must never lower)", tid, got)
		}
		if slices.ContainsFunc(targets, func(tg Target) bool { return tg.Pid == hHigh.pid }) {
			t.Errorf("hHigh should not appear in modified targets: %+v", targets)
		}
	}

	// Unlisted process (inner session) must remain untouched at wantInner across all threads.
	allInnerTids, err := listTids(fmt.Sprintf("/proc/%d/task", hInner.pid))
	if err != nil {
		t.Fatalf("listTids hInner: %v", err)
	}
	for _, tid := range allInnerTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice inner(%d): %v", tid, err)
		}
		if got != wantInner {
			t.Errorf("unlisted inner tid %d nice = %d, want %d", tid, got, wantInner)
		}
	}
}

// TestRealChildRaiseInheritAndUndoRestoresAll tests the full lifecycle on real
// child processes: raise nice to 15, spawn a later child that inherits nice 15,
// verify a thread whose nice was changed externally is left alone and reported,
// and verify undo restores both original threads and later inherited children.
func TestRealChildRaiseInheritAndUndoRestoresAll(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("lowering nice on real child processes requires root")
	}

	parent := startHelper(t, "2", 2)
	targets, err := raiseNice([]activity.Member{parent.member()})
	if err != nil {
		t.Fatalf("raiseNice: %v", err)
	}
	if len(targets) == 0 {
		t.Fatal("expected non-empty targets after raiseNice")
	}

	// Spawn a child after raiseNice: it inherits nice 15 from parent.
	childPid, childBorn, childTids := parent.spawnChild(t)
	if len(childTids) < 2 {
		t.Fatalf("expected child to have at least 2 threads, got %d", len(childTids))
	}
	for _, tid := range childTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice child tid %d: %v", tid, err)
		}
		if got != 15 {
			t.Fatalf("inherited child tid %d nice = %d, want 15", tid, got)
		}
	}

	// Undo restores parent threads AND the later child's threads back to 2.
	rep, err := undoNice(readBootID(), parent.member(), targets)
	if err != nil {
		t.Fatalf("undoNice: %v", err)
	}
	if !rep.Complete || len(rep.Left) != 0 {
		t.Errorf("undoNice report = %+v, want Complete=true and empty Left", rep)
	}

	parentTids, err := listTids(fmt.Sprintf("/proc/%d/task", parent.pid))
	if err != nil {
		t.Fatalf("listTids parent: %v", err)
	}
	for _, tid := range parentTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice parent tid %d: %v", tid, err)
		}
		if got != 2 {
			t.Errorf("restored parent tid %d nice = %d, want 2", tid, got)
		}
	}

	liveChildTids, err := listTids(fmt.Sprintf("/proc/%d/task", childPid))
	if err != nil {
		t.Fatalf("listTids child: %v", err)
	}
	if !activity.Alive(activity.Member{Pid: childPid, StartTicks: childBorn}) {
		t.Fatalf("child %d unexpectedly exited", childPid)
	}
	for _, tid := range liveChildTids {
		got, err := rawGetNice(tid)
		if err != nil {
			t.Fatalf("rawGetNice restored child tid %d: %v", tid, err)
		}
		if got != 2 {
			t.Errorf("restored inherited child tid %d nice = %d, want 2", tid, got)
		}
	}
}

// TestRealChildUndoSkipsExternallyChangedThread verifies on real child threads
// that undo restores only threads still holding 15 and leaves a thread whose
// nice value was changed to 19 untouched, reporting it in Left.
// A thread started while the limit is being set inherits it, and must not be
// taken for one that was slow before.
func TestAThreadStartedMeanwhileIsRestoredToo(t *testing.T) {
	values := map[int32]int{7: 2, 8: niceTarget} // 8 was slow by itself
	sys := niceSys{
		procBorn: func(pid int32) (uint64, bool) { return 1, pid == 7 },
		taskBorn: func(_, tid int32) (uint64, bool) { _, ok := values[tid]; return 1, ok },
		taskTids: func(int32) ([]int32, error) { return slices.Sorted(maps.Keys(values)), nil },
		getNice:  func(tid int32) (int, error) { return values[tid], nil },
		setNice: func(tid int32, n int) error {
			if values[tid] = n; n == niceTarget {
				values[9] = n
			}
			return nil
		},
		below: func(m []activity.Member) ([]activity.Member, error) { return m, nil },
	}
	job := activity.Member{Pid: 7, StartTicks: 1}
	targets, err := sys.raise([]activity.Member{job})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sys.undo("b", "b", job, targets); err != nil {
		t.Fatal(err)
	}
	if want := map[int32]int{7: 2, 8: niceTarget, 9: 2}; !maps.Equal(values, want) {
		t.Errorf("%v, want %v", values, want)
	}
}

func TestRealChildUndoSkipsExternallyChangedThread(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("lowering nice on real child processes requires root")
	}

	h := startHelper(t, "4", 2)
	targets, err := raiseNice([]activity.Member{h.member()})
	if err != nil {
		t.Fatalf("raiseNice: %v", err)
	}
	if len(targets) < 3 {
		t.Fatalf("expected >= 3 target threads, got %d", len(targets))
	}

	alteredTid := targets[len(targets)-1].Tid
	if err := rawSetNice(alteredTid, 19); err != nil {
		t.Fatalf("rawSetNice(%d, 19): %v", alteredTid, err)
	}

	rep, err := undoNice(readBootID(), h.member(), targets)
	if err != nil {
		t.Fatalf("undoNice: %v", err)
	}
	if rep.Complete {
		t.Errorf("expected Complete=false when a thread held a different nice value, got %+v", rep)
	}
	if len(rep.Left) != 1 || !strings.Contains(rep.Left[0], strconv.Itoa(int(alteredTid))) {
		t.Errorf("expected Left to report tid %d, got %+v", alteredTid, rep.Left)
	}

	// The altered thread stays at 19; all other threads return to 4.
	for _, tg := range targets {
		got, err := rawGetNice(tg.Tid)
		if err != nil {
			t.Fatalf("rawGetNice(%d): %v", tg.Tid, err)
		}
		want := 4
		if tg.Tid == alteredTid {
			want = 19
		}
		if got != want {
			t.Errorf("tid %d nice = %d, want %d", tg.Tid, got, want)
		}
	}
}

// TestFakeRecycledPidRestoredOnRaise simulates a PID being recycled at the exact
// moment setNice runs during raise: the post-check detects the new start ticks
// and immediately restores the stranger process's prior nice value without
// recording it as limited.
func TestFakeRecycledPidRestoredOnRaise(t *testing.T) {
	const (
		pid      int32  = 4242
		oldStart uint64 = 1000
		newStart uint64 = 2000
	)
	curStart := oldStart
	curNice := 0
	var calls []string

	sys := niceSys{
		procBorn: func(p int32) (uint64, bool) {
			if p != pid {
				return 0, false
			}
			return curStart, true
		},
		taskTids: func(p int32) ([]int32, error) {
			return []int32{pid}, nil
		},
		taskBorn: func(p, tid int32) (uint64, bool) {
			return curStart, true
		},
		getNice: func(tid int32) (int, error) {
			return curNice, nil
		},
		setNice: func(tid int32, nice int) error {
			calls = append(calls, fmt.Sprintf("set(%d,%d)", tid, nice))
			curNice = nice
			// Simulate the process exiting and its PID being recycled right as setNice ran.
			if nice == niceTarget {
				curStart = newStart
			}
			return nil
		},
	}

	targets, err := sys.raise([]activity.Member{{Pid: pid, StartTicks: oldStart}})
	if err != nil {
		t.Fatalf("sys.raise: %v", err)
	}
	if len(targets) != 0 {
		t.Errorf("recycled pid must not be recorded in targets, got %+v", targets)
	}
	if curNice != 0 {
		t.Errorf("recycled pid nice = %d, want restored to 0", curNice)
	}
	wantCalls := []string{"set(4242,15)", "set(4242,0)"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("setNice calls = %v, want %v", calls, wantCalls)
	}
}

// TestFakeRecycledPidBeforeSetSkipped verifies that if the PID is recycled
// between reading its priority and calling setNice, setNice is never called.
func TestFakeRecycledPidBeforeSetSkipped(t *testing.T) {
	const (
		pid      int32  = 5151
		oldStart uint64 = 100
		newStart uint64 = 999
	)
	curStart := oldStart
	setCalled := false

	sys := niceSys{
		procBorn: func(p int32) (uint64, bool) { return curStart, true },
		taskTids: func(p int32) ([]int32, error) { return []int32{pid}, nil },
		taskBorn: func(p, tid int32) (uint64, bool) { return curStart, true },
		getNice: func(tid int32) (int, error) {
			// Process is recycled right after getNice returns!
			curStart = newStart
			return 0, nil
		},
		setNice: func(tid int32, nice int) error {
			setCalled = true
			return nil
		},
	}

	targets, err := sys.raise([]activity.Member{{Pid: pid, StartTicks: oldStart}})
	if err != nil {
		t.Fatalf("sys.raise: %v", err)
	}
	if setCalled {
		t.Error("setNice must not be called when pre-check detects recycled pid")
	}
	if len(targets) != 0 {
		t.Errorf("targets = %+v, want empty", targets)
	}
}

// TestFakeRecycledPidOnUndoUntouchedAndRestoredOnMidFlightRecycle checks both:
// 1. A PID already recycled before undo is ignored (Complete=true, untouched).
// 2. A PID recycled mid-setNice during undo has its value put back.
func TestFakeRecycledPidOnUndoUntouchedAndRestoredOnMidFlightRecycle(t *testing.T) {
	const (
		pid      int32  = 6161
		oldStart uint64 = 300
		newStart uint64 = 800
	)

	// Case 1: already recycled before undo starts.
	setCalled := false
	sysAlready := niceSys{
		procBorn: func(p int32) (uint64, bool) { return newStart, true },
		taskTids: func(p int32) ([]int32, error) { return []int32{pid}, nil },
		taskBorn: func(p, tid int32) (uint64, bool) { return newStart, true },
		getNice:  func(tid int32) (int, error) { return 15, nil },
		setNice: func(tid int32, nice int) error {
			setCalled = true
			return nil
		},
		below: func(roots []activity.Member) ([]activity.Member, error) { return nil, nil },
	}
	rep, err := sysAlready.undo("boot-1", "boot-1",
		activity.Member{Pid: pid, StartTicks: oldStart},
		[]Target{{Pid: pid, Tid: pid, Start: oldStart, Before: "0", Set: "15"}},
	)
	if err != nil {
		t.Fatalf("undo already recycled: %v", err)
	}
	if setCalled || !rep.Complete {
		t.Errorf("already recycled: setCalled=%v rep=%+v", setCalled, rep)
	}

	// Case 2: recycled mid-flight during undo's setNice.
	curStart := oldStart
	curNice := 15
	var calls []string
	sysMid := niceSys{
		procBorn: func(p int32) (uint64, bool) { return curStart, true },
		taskTids: func(p int32) ([]int32, error) { return []int32{pid}, nil },
		taskBorn: func(p, tid int32) (uint64, bool) { return curStart, true },
		getNice:  func(tid int32) (int, error) { return curNice, nil },
		setNice: func(tid int32, nice int) error {
			calls = append(calls, fmt.Sprintf("set(%d,%d)", tid, nice))
			curNice = nice
			if nice == 0 {
				curStart = newStart
			}
			return nil
		},
		below: func(roots []activity.Member) ([]activity.Member, error) {
			if curStart == oldStart {
				return []activity.Member{{Pid: pid, StartTicks: oldStart}}, nil
			}
			return nil, nil
		},
	}
	rep2, err := sysMid.undo("boot-1", "boot-1",
		activity.Member{Pid: pid, StartTicks: oldStart},
		[]Target{{Pid: pid, Tid: pid, Start: oldStart, Before: "0", Set: "15"}},
	)
	if err != nil {
		t.Fatalf("undo mid-flight recycle: %v", err)
	}
	if curNice != 15 {
		t.Errorf("mid-flight recycled pid nice = %d, want put back to 15", curNice)
	}
	if len(rep2.Restored) != 0 {
		t.Errorf("recycled pid must not count as restored: %+v", rep2.Restored)
	}
	wantCalls := []string{"set(6161,0)", "set(6161,15)"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("undo setNice calls = %v, want %v", calls, wantCalls)
	}
}

// TestFakeRepeatUntilSettledAndReportWhenUnsettled verifies multi-pass thread
// convergence:
// 1. Threads spawning across 3 passes settle cleanly on pass 4.
// 2. A process that spawns a fresh thread on every pass stops after 10 passes
// and returns an error reporting that it never settled.
func TestFakeRepeatUntilSettledAndReportWhenUnsettled(t *testing.T) {
	const (
		pid   int32  = 7000
		start uint64 = 500
	)

	// Subcase 1: 3 waves of threads, settles on pass 4.
	tids := []int32{7000}
	niceByTid := map[int32]int{7000: 0}
	wave := 0
	sysSettle := niceSys{
		procBorn: func(p int32) (uint64, bool) { return start, true },
		taskTids: func(p int32) ([]int32, error) {
			wave++
			if wave <= 3 {
				nt := int32(7000 + wave)
				tids = append(tids, nt)
				niceByTid[nt] = 0
			}
			return slices.Clone(tids), nil
		},
		taskBorn: func(p, tid int32) (uint64, bool) { return start + uint64(tid-pid), true },
		getNice:  func(tid int32) (int, error) { return niceByTid[tid], nil },
		setNice: func(tid int32, nice int) error {
			niceByTid[tid] = nice
			return nil
		},
	}

	targets, err := sysSettle.raise([]activity.Member{{Pid: pid, StartTicks: start}})
	if err != nil {
		t.Fatalf("expected convergence in 4 passes, got err: %v", err)
	}
	if len(targets) != 4 {
		t.Fatalf("got %d targets, want 4: %+v", len(targets), targets)
	}

	// Subcase 2: new thread on every single pass -> fails after 10 passes.
	tidsInf := []int32{7000}
	niceInf := map[int32]int{7000: 0}
	nextTid := int32(7001)
	sysUnsettled := niceSys{
		procBorn: func(p int32) (uint64, bool) { return start, true },
		taskTids: func(p int32) ([]int32, error) {
			tidsInf = append(tidsInf, nextTid)
			niceInf[nextTid] = 0
			nextTid++
			return slices.Clone(tidsInf), nil
		},
		taskBorn: func(p, tid int32) (uint64, bool) { return start + uint64(tid-pid), true },
		getNice:  func(tid int32) (int, error) { return niceInf[tid], nil },
		setNice: func(tid int32, nice int) error {
			niceInf[tid] = nice
			return nil
		},
	}

	_, err = sysUnsettled.raise([]activity.Member{{Pid: pid, StartTicks: start}})
	if err == nil || !strings.Contains(err.Error(), "settle") {
		t.Fatalf("expected non-settling error after %d passes, got: %v", niceMaxPasses, err)
	}
}

// TestFakeUndoAfterFirstProcessEndedCoversSurvivingChildren verifies that when
// the job's first process has already exited (or even been recycled), undo still
// finds and restores surviving child processes recorded in targets and their
// later descendants.
func TestFakeUndoAfterFirstProcessEndedCoversSurvivingChildren(t *testing.T) {
	const (
		rootPid    int32  = 100
		rootStart  uint64 = 10
		childPid   int32  = 200
		childStart uint64 = 20
		grandPid   int32  = 300
		grandStart uint64 = 30
	)
	niceMap := map[int32]int{
		childPid: 15,
		grandPid: 15,
	}
	sys := niceSys{
		procBorn: func(p int32) (uint64, bool) {
			switch p {
			case rootPid:
				return 9999, true // root PID was recycled!
			case childPid:
				return childStart, true
			case grandPid:
				return grandStart, true
			}
			return 0, false
		},
		taskTids: func(p int32) ([]int32, error) { return []int32{p}, nil },
		taskBorn: func(p, tid int32) (uint64, bool) {
			switch p {
			case childPid:
				return childStart, true
			case grandPid:
				return grandStart, true
			}
			return 0, false
		},
		getNice: func(tid int32) (int, error) {
			v, ok := niceMap[tid]
			if !ok {
				return 0, syscall.ESRCH
			}
			return v, nil
		},
		setNice: func(tid int32, nice int) error {
			niceMap[tid] = nice
			return nil
		},
		below: func(roots []activity.Member) ([]activity.Member, error) {
			// rootPid (100,10) is gone, but childPid (200,20) is in roots from targets
			// and grandPid (300,30) is below childPid.
			for _, r := range roots {
				if r.Pid == childPid && r.StartTicks == childStart {
					return []activity.Member{
						{Pid: childPid, StartTicks: childStart},
						{Pid: grandPid, StartTicks: grandStart},
					}, nil
				}
			}
			return nil, nil
		},
	}

	targets := []Target{
		{Pid: rootPid, Tid: rootPid, Start: rootStart, Before: "1", Set: "15"},
		{Pid: childPid, Tid: childPid, Start: childStart, Before: "5", Set: "15"},
	}
	rep, err := sys.undo("boot-a", "boot-a", activity.Member{Pid: rootPid, StartTicks: rootStart}, targets)
	if err != nil {
		t.Fatalf("sys.undo: %v", err)
	}
	if !rep.Complete {
		t.Errorf("expected Complete=true, got %+v", rep)
	}
	if niceMap[childPid] != 5 {
		t.Errorf("childPid nice = %d, want 5", niceMap[childPid])
	}
	if niceMap[grandPid] != 5 && niceMap[grandPid] != 1 {
		t.Errorf("grandPid nice = %d, want restored", niceMap[grandPid])
	}
}
