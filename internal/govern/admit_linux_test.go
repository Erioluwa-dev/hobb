package govern

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

// free has two CPUs, so one start at a time.
var free = Machine{CPUs: 2, MemoryTotal: 16 << 30, MemoryFree: 8 << 30}

type world struct {
	admitter
	at    time.Time
	set   time.Duration // how far the time of day was set back
	bootN string
	procs map[int32]uint64
}

func newWorld(t *testing.T, m Machine) *world {
	t.Helper()
	t.Setenv("HOBB_HOME", filepath.Join(t.TempDir(), "state"))
	w := &world{at: time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC), bootN: "one", procs: map[int32]uint64{10: 1, 11: 2}}
	w.admitter = admitter{
		write:   home.Write,
		machine: func() (Machine, error) { return m, nil },
		now:     func() time.Time { return w.at },
		up:      func() time.Duration { return w.at.Sub(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) + w.set },
		boot:    func() string { return w.bootN },
		born:    func(pid int32) (uint64, bool) { b, ok := w.procs[pid]; return b, ok },
	}
	return w
}

func (w *world) want(t *testing.T, decision, reason string) Admission {
	t.Helper()
	a, err := w.admit(11, "hub/r2")
	if err != nil || a.V != 1 || a.Decision != decision || a.Reason != reason ||
		(decision == "start") != (a.Lease != "" && a.TTL == 15000) || (decision == "wait") != (a.Retry == 2000 || reason == "starting" && a.Retry == 500) {
		t.Fatalf("got %+v %v, want %s %s", a, err, decision, reason)
	}
	return a
}

func TestOneStartAtATime(t *testing.T) {
	w := newWorld(t, free)
	var wg sync.WaitGroup
	var mu sync.Mutex
	starts := 0
	for i := range 50 {
		wg.Go(func() {
			a, err := w.admit(10, "hub/r"+strconv.Itoa(i))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				// A caller that could not get the lock got no start either.
				if !strings.Contains(err.Error(), "locked") {
					t.Error(err)
				}
			case a.Decision == "start":
				starts++
			case a.Reason != "starting":
				t.Errorf("%+v", a)
			}
		})
	}
	wg.Wait()
	if starts != 1 {
		t.Fatalf("%d starts at once", starts)
	}
}

func TestLeaseEnds(t *testing.T) {
	for name, c := range map[string]struct {
		change func(w *world)
		freed  bool
	}{
		"held":       {func(w *world) { w.at = w.at.Add(leaseTTL - time.Millisecond) }, false},
		"too old":    {func(w *world) { w.at = w.at.Add(leaseTTL) }, true},
		"clock back": {func(w *world) { w.at, w.set = w.at.Add(-time.Hour), time.Hour }, false},
		"clock back and later": {func(w *world) {
			w.at, w.set = w.at.Add(leaseTTL-time.Hour), time.Hour
		}, true},
		"process gone": {func(w *world) { delete(w.procs, 10) }, true},
		"pid recycled": {func(w *world) { w.procs[10] = 99 }, true},
		"reboot":       {func(w *world) { w.bootN = "two" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, free)
			if a, err := w.admit(10, "hub/r1"); err != nil || a.Decision != "start" {
				t.Fatalf("%+v %v", a, err)
			}
			c.change(w)
			if c.freed {
				w.want(t, "start", "")
			} else {
				w.want(t, "wait", "starting")
			}
		})
	}
}

func TestReleaseEndsOnlyItsOwnLease(t *testing.T) {
	w := newWorld(t, free)
	first := w.want(t, "start", "")
	release := func(token string, want bool) {
		t.Helper()
		if r, err := w.release(token); err != nil || r.V != 1 || r.Released != want {
			t.Fatalf("release %q: %+v %v, want %v", token, r, err, want)
		}
	}
	release("wrong", false)
	w.want(t, "wait", "starting")
	release(first.Lease, true)
	release(first.Lease, false)
	second := w.want(t, "start", "")
	release(first.Lease, false)
	w.want(t, "wait", "starting")
	if second.Lease == first.Lease {
		t.Error("a token came back")
	}
}

func TestNoRoomTakesNoLease(t *testing.T) {
	busy := free
	busy.CPUNow, busy.CPUMinute = 90, 90
	newWorld(t, busy).want(t, "wait", "cpu")
	low := free
	low.MemoryFree = 1 << 30
	w := newWorld(t, low)
	w.want(t, "wait", "memory")
	w.machine = func() (Machine, error) { return free, nil }
	w.want(t, "start", "")
}

func TestAdmitErrors(t *testing.T) {
	w := newWorld(t, free)
	if a, err := w.admit(12, "x"); err == nil {
		t.Errorf("a start for a process that does not exist: %+v", a)
	}
	w.machine = func() (Machine, error) { return Machine{}, errors.New("unreadable") }
	if a, err := w.admit(10, "x"); err == nil {
		t.Errorf("an answer without a reading: %+v", a)
	}
}

func TestBrokenStateIsReplacedAndPrivate(t *testing.T) {
	w := newWorld(t, free)
	dir := os.Getenv("HOBB_HOME")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "admit.json")
	if err := os.WriteFile(file, []byte(`{"token":`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := w.want(t, "start", "")
	for path, want := range map[string]os.FileMode{dir: 0o700, file: 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", path, st.Mode(), want)
		}
	}
	if _, err := w.release(a.Lease); err != nil {
		t.Fatal(err)
	}
	// A folder in its place cannot be read at all.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	w.want(t, "start", "")
}

func TestAdmitAndAdviseAgree(t *testing.T) {
	for _, cpu := range []float64{0, 39, 40, 100} {
		for _, mem := range []uint64{1 << 30, 1536 << 20, 2 << 30, 8 << 30} {
			for _, stall := range []float64{0, 5} {
				for _, load := range []float64{0, 1.5, 1.6} {
					m := Machine{CPUs: 4, CPUNow: cpu, CPUMinute: cpu, MemoryStall: stall, MemoryTotal: 16 << 30, MemoryFree: mem}
					if load > 0 {
						m.CPUNow, m.CPUMinute, m.MemoryStall, m.Load, m.Degraded = 0, 0, 0, load, "test"
					}
					room := Advise(m, report(), nil).Room
					a, err := newWorld(t, m).admit(10, "x")
					if err != nil || room.OK != (a.Decision == "start") || room.Short != a.Reason || a.Degraded != m.Degraded {
						t.Errorf("%+v: advise %+v, admit %+v %v", m, room, a, err)
					}
				}
			}
		}
	}
}

func TestMachineWithoutPressureReadings(t *testing.T) {
	none := func(string, string, string) (float64, error) { return 0, os.ErrNotExist }
	for load, ok := range map[float64]bool{0.1: true, 1e6: false} {
		m, err := readMachine(none, func() (float64, error) { return load, nil })
		if err != nil || m.Degraded == "" || m.MemoryTotal == 0 {
			t.Fatalf("%+v %v", m, err)
		}
		m.MemoryFree = m.MemoryTotal
		if m.MemoryTotal > roomMemory && Room(m).OK != ok {
			t.Errorf("load %v: %+v", load, Room(m))
		}
	}
	if _, err := readMachine(none, func() (float64, error) { return 0, os.ErrNotExist }); err == nil {
		t.Error("no reading at all, yet an answer")
	}
}

// ask is one poll of the caller pid/id, whatever it is answered.
func (w *world) ask(t *testing.T, pid int32, id string) Admission {
	t.Helper()
	a, err := w.admit(pid, id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *world) pass(d time.Duration) { w.at = w.at.Add(d) }

// room turns the machine short of CPU, or free again.
func (w *world) room(ok bool) {
	m := free
	if !ok {
		m.CPUNow, m.CPUMinute = 90, 90
	}
	w.machine = func() (Machine, error) { return m, nil }
}

func waits(t *testing.T) []time.Duration {
	t.Helper()
	all, err := Starts(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []time.Duration
	for _, s := range all {
		out = append(out, s.Waited)
	}
	return out
}

func stored(t *testing.T) state {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("HOBB_HOME"), "admit.json"))
	if err != nil {
		t.Fatal(err)
	}
	return decodeState(b)
}

func TestWaitsAreKept(t *testing.T) {
	const s = time.Second
	for name, c := range map[string]struct {
		run  func(t *testing.T, w *world)
		want []time.Duration
	}{
		"first ask": {func(t *testing.T, w *world) { w.ask(t, 10, "a") }, []time.Duration{0}},
		"no room, then room": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(2 * s)
			w.ask(t, 10, "a")
			w.pass(3 * s)
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{5 * s}},
		"renewed past the limit": {func(t *testing.T, w *world) {
			w.room(false)
			for range 3 {
				w.ask(t, 10, "a")
				w.pass(askingTTL - s)
			}
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{3 * (askingTTL - s)}},
		"abandoned": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(askingTTL)
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{0}},
		"recycled pid": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(s)
			w.procs[10] = 99
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{0}},
		"reboot": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(s)
			w.bootN = "two"
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{0}},
		"two at the same moment": {func(t *testing.T, w *world) {
			w.ask(t, 10, "first")
			w.ask(t, 10, "a") // both wait for the lease
			w.ask(t, 11, "a")
			w.pass(leaseTTL)
			w.ask(t, 10, "a")
			w.pass(leaseTTL)
			w.ask(t, 11, "a")
		}, []time.Duration{0, leaseTTL, 2 * leaseTTL}},
		"clock back a little": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(-s)
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{0}},
		"clock back far": {func(t *testing.T, w *world) {
			w.room(false)
			w.ask(t, 10, "a")
			w.pass(-time.Hour)
			w.room(true)
			w.ask(t, 10, "a")
		}, []time.Duration{0}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, free)
			c.run(t, w)
			if got := waits(t); !slices.Equal(got, c.want) {
				t.Errorf("waited %v, want %v", got, c.want)
			}
		})
	}
}

func TestStartsReadsOnly(t *testing.T) {
	w := newWorld(t, free)
	if got, err := Starts(time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("no file: %v %v", got, err)
	}
	if _, err := os.Stat(os.Getenv("HOBB_HOME")); !os.IsNotExist(err) {
		t.Fatalf("reading made the folder: %v", err)
	}
	first := w.at
	w.ask(t, 10, "a")
	w.pass(time.Minute)
	w.ask(t, 10, "b")
	file := filepath.Join(os.Getenv("HOBB_HOME"), "admit.json")
	before, _ := os.ReadFile(file)
	got, err := Starts(first)
	if err != nil || len(got) != 1 || !got[0].At.Equal(w.at) {
		t.Fatalf("after %v: %v %v", first, got, err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Error("reading changed the file")
	}
	// An hour on, the next call drops them.
	w.pass(startedKept)
	w.ask(t, 10, "c")
	if got := waits(t); len(got) != 1 {
		t.Errorf("kept %d starts", len(got))
	}
}

func TestOldShapeIsNoState(t *testing.T) {
	for _, old := range []string{"null", `{"token":"t","id":"a","pid":10,"start_ticks":1,"boot_id":"one","at":"2026-12-24T08:00:00Z"}`, "[1]"} {
		w := newWorld(t, free)
		dir := os.Getenv("HOBB_HOME")
		if err := home.Write(filepath.Join(dir, "admit.json"), []byte(old)); err != nil {
			t.Fatal(err)
		}
		if got, err := Starts(time.Time{}); err != nil || len(got) != 0 {
			t.Errorf("%s: %v %v", old, got, err)
		}
		w.want(t, "start", "")
	}
}

func TestListsAreCapped(t *testing.T) {
	w := newWorld(t, free)
	w.room(false)
	for i := range askingCap + 5 {
		w.pass(time.Millisecond)
		w.ask(t, 10, strconv.Itoa(i))
	}
	s := stored(t)
	oldest := w.at.Add(-(askingCap - 1) * time.Millisecond).UnixNano()
	for _, a := range s.Asking {
		if a.Last < oldest {
			t.Fatalf("an old one stayed: %d", oldest-a.Last)
		}
	}
	if len(s.Asking) != askingCap {
		t.Fatalf("%d asking", len(s.Asking))
	}
	w.room(true)
	for range startedCap + 5 {
		w.pass(time.Millisecond)
		r, err := w.release(w.ask(t, 10, "a").Lease)
		if err != nil || !r.Released {
			t.Fatal(r, err)
		}
	}
	got, err := Starts(time.Time{})
	if err != nil || len(got) != startedCap || !got[startedCap-1].At.Equal(w.at) {
		t.Fatalf("%d started %v", len(got), err)
	}
}

func TestIDsAreNotStored(t *testing.T) {
	const secret = "planted-secret-id"
	w := newWorld(t, free)
	w.ask(t, 10, secret) // start: lease
	w.ask(t, 11, secret) // wait: asking
	err := filepath.WalkDir(os.Getenv("HOBB_HOME"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), secret) || strings.Contains(path, secret) {
			t.Errorf("%s holds the id: %s", path, b)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if s := stored(t); len(s.Leases) != 1 || len(s.Asking) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestUnwritableStillAnswers(t *testing.T) {
	w := newWorld(t, free)
	w.ask(t, 10, "a")
	w.write = func(string, []byte) error { return errors.New("disk full") }
	w.want(t, "wait", "starting")
	w.room(false)
	w.want(t, "wait", "cpu")
	// A start without its lease on disk would let another in.
	w.room(true)
	w.pass(leaseTTL)
	if a, err := w.admit(10, "a"); err == nil {
		t.Errorf("%+v", a)
	}
	// Not even the folder: a short machine is still a wait.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOBB_HOME", file)
	w.room(false)
	w.want(t, "wait", "cpu")
}

// The card allows under a millisecond a call; full is the worst the caps allow.
func BenchmarkAdmit(b *testing.B) {
	for name, n := range map[string][2]int{"empty": {0, 0}, "busy": {10, 240}, "full": {askingCap, startedCap}} {
		b.Run(name, func(b *testing.B) { benchAdmit(b, n[0], n[1]) })
	}
}

func benchAdmit(b *testing.B, asking, starts int) {
	b.Setenv("HOBB_HOME", b.TempDir())
	now := time.Now()
	s := state{Asking: map[string]asker{}}
	for i := range asking {
		s.Asking[hashed(strconv.Itoa(i))] = asker{now.UnixNano(), now.UnixNano()}
	}
	for range starts {
		s.Started = append(s.Started, started{now.UnixNano(), time.Minute})
	}
	data, err := json.Marshal(s)
	if err != nil {
		b.Fatal(err)
	}
	if err := home.Write(filepath.Join(os.Getenv("HOBB_HOME"), "admit.json"), data); err != nil {
		b.Fatal(err)
	}
	busy := free
	busy.CPUNow, busy.CPUMinute = 90, 90
	a := realAdmitter()
	a.machine = func() (Machine, error) { return busy, nil }
	for b.Loop() {
		if _, err := a.admit(int32(os.Getpid()), "bench"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestOneBootReadForLiveLeases(t *testing.T) {
	m := free
	m.CPUs = 4
	w := newWorld(t, m)
	w.procs[12] = 3
	first := w.ask(t, 10, "a")
	w.ask(t, 12, "b")
	reads := 0
	w.boot = func() string { reads++; return w.bootN }
	w.want(t, "wait", "starting")
	if reads != 1 {
		t.Fatalf("admit read boot %d times with live leases, want 1", reads)
	}
	reads = 0
	if r, err := w.release(first.Lease); err != nil || !r.Released {
		t.Fatalf("release: %+v %v", r, err)
	}
	if reads != 1 {
		t.Fatalf("release read boot %d times with live leases, want 1", reads)
	}
}

func TestSeveralStartsAtOnceOnMoreCPUs(t *testing.T) {
	m := free
	m.CPUs = 4
	w := newWorld(t, m)
	w.procs[12] = 3
	first, err := w.admit(10, "a")
	if err != nil || first.Decision != "start" {
		t.Fatalf("%+v %v", first, err)
	}
	second, err := w.admit(12, "b")
	if err != nil || second.Decision != "start" || second.Lease == first.Lease {
		t.Fatalf("%+v %v", second, err)
	}
	w.want(t, "wait", "starting") // two of four CPUs are taken
	if r, err := w.release(first.Lease); err != nil || !r.Released {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := w.release(first.Lease); err != nil || r.Released {
		t.Fatalf("released twice: %+v %v", r, err)
	}
	w.want(t, "start", "")
	if s := stored(t); len(s.Leases) != 2 || s.Leases[0].Token != second.Lease {
		t.Fatalf("%+v", s.Leases)
	}
}

func TestEachStartNeedsItsOwnMemory(t *testing.T) {
	// Room for one more agent, not for two: the first has not taken its memory yet.
	w := newWorld(t, Machine{CPUs: 16, MemoryTotal: 8 << 30, MemoryFree: roomMemory + 100<<20})
	if a, err := w.admit(10, "a"); err != nil || a.Decision != "start" {
		t.Fatalf("%+v %v", a, err)
	}
	w.want(t, "wait", "starting")
}
