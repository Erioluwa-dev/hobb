package scope

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

type few []model.ProcInfo

func (p few) Processes() []model.ProcInfo { return p }
func (few) Detail(int32) model.Detail     { return model.Detail{} }
func (few) Ports() map[int32][]uint32     { return nil }
func (few) Self() int32                   { return 1 }

// outsideBox has a codex, 20, with a job, 30, in its sandbox, and room for 4 GiB.
type outsideBox struct {
	t      *testing.T
	e      Entrance
	s      server
	groups map[int32]string
	dead   map[int32]bool
	gone   map[int32]bool // asks no more
	caps   map[string]uint64
	now    time.Time
	err    error
}

func (b *outsideBox) Root() (string, error)                   { return "", nil }
func (b *outsideBox) LimitSlice(string, uint64, uint64) error { return nil }
func (b *outsideBox) StartScope(name, slice string, pid int32, _, max uint64) error {
	if b.err == nil {
		b.groups[pid], b.caps[name] = "/"+slice+"/"+name, max
	}
	return b.err
}

func newOutsideBox(t *testing.T) *outsideBox {
	t.Setenv(home.Env, t.TempDir())
	const own = "/system.slice/agent.service"
	b := &outsideBox{t: t, now: time.Unix(5000, 0), caps: map[string]uint64{}, dead: map[int32]bool{}, gone: map[int32]bool{}, groups: map[int32]string{20: own, 30: own, 31: own}}
	e := New()
	e.Systemd, e.CgroupRoot, e.CPUs = b, t.TempDir(), 4
	e.Memory = func() (uint64, uint64, error) { return 8 << 30, 5 << 30, nil }
	e.Cgroup = func(pid int32) (string, error) {
		if g := b.groups[pid]; g != "" {
			return g, nil
		}
		return "", os.ErrNotExist
	}
	e.Processes = func() (Snapshot, error) {
		return few{{Pid: 20, Name: "codex", PPid: 1}, {Pid: 30, Name: "hobb", PPid: 20}, {Pid: 31, Name: "hobb", PPid: 20}}, nil
	}
	e.Born = func(pid int32) (uint64, bool) { return uint64(pid), !b.dead[pid] }
	e.Boot = func() string { return "boot" }
	e.Sessions = func(int32) []string { return nil }
	e.Now = func() time.Time { return b.now }
	e.Sleep = func(d time.Duration) { b.now = b.now.Add(d) }
	b.e = e
	b.restart()
	return b
}

// restart is a watcher that has just started.
func (b *outsideBox) restart() {
	b.s = server{e: b.e, queue: map[asking]*queued{}, still: func(a asker) bool { return !b.gone[a.pid] }}
}

func (b *outsideBox) asks(pid int32, r Request) (asker, string) {
	p := plea{newName(r.Session), r.Session, r.Label, r.Memory, r.Max, r.CPUs, r.For}
	raw, err := json.Marshal(p)
	if err != nil {
		b.t.Fatal(err)
	}
	return asker{pid, uint64(pid), p}, string(raw)
}

func (b *outsideBox) round(all ...asker) bool {
	return b.s.round(all, func(w string) { b.t.Error(w) })
}

func TestTheWatcherPutsAWaitingJobInItsPlace(t *testing.T) {
	b := newOutsideBox(t)
	a, raw := b.asks(30, Request{Session: "codex-thread", Label: "make secret=1", Memory: 2 << 30, Max: 3 << 30, CPUs: 2})
	if b.round(a) {
		t.Error("still waits, and there is room")
	}
	j, err := b.e.Await(30, raw, time.Minute, nil)
	if err != nil || j.Memory != 2<<30 || j.Cap != 3<<30 || j.Agent != "codex" || j.Label != "make" || b.caps[a.plea.ID] != 3<<30 {
		t.Errorf("%+v %v, caps %v", j, err, b.caps)
	}
	if n := b.e.Outstanding(); n != 2<<30 {
		t.Errorf("outstanding %d", n)
	}
	// It goes on looking the same, and must not be given a second place, not
	// even by a watcher that has just started.
	b.round(a)
	b.restart()
	b.round(a)
	if n := b.e.Outstanding(); n != 2<<30 || len(b.caps) != 1 {
		t.Errorf("outstanding %d, %d scopes", n, len(b.caps))
	}
}

func TestAJobInASandboxTakesItsTurn(t *testing.T) {
	b := newOutsideBox(t)
	first, _ := b.asks(30, Request{Session: "codex-one", Memory: 3 << 30, CPUs: 1})
	second, raw := b.asks(31, Request{Session: "codex-two", Memory: 3 << 30, CPUs: 1})
	b.round(first)
	if !b.round(first, second) {
		t.Fatal("two jobs of 3 GiB in 4")
	}
	told := 0
	b.e.Sleep = func(d time.Duration) {
		b.now = b.now.Add(d)
		if b.now.Unix() == 5020 {
			b.dead[30] = true
		}
		b.round(first, second)
	}
	start := b.now
	if _, err := b.e.Await(31, raw, time.Minute, func(Budget) { told++ }); err != nil || told != 1 {
		t.Errorf("%v, told %d times", err, told)
	}
	if waited := b.now.Sub(start); waited < 19*time.Second || waited > 23*time.Second {
		t.Errorf("waited %v", waited)
	}
}

func TestWhatAWaitingJobIsTold(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(*outsideBox)
		r       Request
		deaf    bool
		refused bool
		says    string
	}{
		"can never fit":     {nil, Request{Session: "codex-one", Memory: 7 << 30, CPUs: 1}, false, true, "never fit"},
		"a unit of its own": {func(b *outsideBox) { b.groups[30] = "/system.slice/x.service" }, Request{Session: "codex-one", CPUs: 1}, false, false, "unit of its own"},
		"no move":           {func(b *outsideBox) { b.err = errors.New("no bus") }, Request{Session: "codex-one", CPUs: 1}, false, false, "no bus"},
		"no watcher":        {nil, Request{Session: "codex-one", CPUs: 1}, true, false, "does not answer"},
		"no room in time":   {func(b *outsideBox) { b.groups[31] = "/hobb.slice/x"; b.s.e.CPUs = 4 }, Request{Session: "codex-one", Memory: 4<<30 + 1<<29, CPUs: 1}, false, true, "within 30s"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newOutsideBox(t)
			if c.set != nil {
				c.set(b)
			}
			a, raw := b.asks(30, c.r)
			b.e.Sleep = func(d time.Duration) {
				b.now = b.now.Add(d)
				if !c.deaf {
					b.round(a)
				}
			}
			_, err := b.e.Await(30, raw, 30*time.Second, nil)
			var r *Refusal
			if err == nil || errors.As(err, &r) != c.refused || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v", err)
			}
			if n := b.e.Outstanding(); n != 0 {
				t.Errorf("still holds %d", n)
			}
		})
	}
}

func TestANestedWatcherRequestStaysInItsScope(t *testing.T) {
	for name, below := range map[string]bool{
		"its own scope":  false,
		"a child cgroup": true,
	} {
		t.Run(name, func(t *testing.T) {
			b := newOutsideBox(t)
			outer, _ := b.asks(30, Request{Session: "codex-one", Memory: 2 << 30, CPUs: 1})
			b.round(outer)
			if b.groups[30] != "/hobb.slice/"+outer.plea.ID || b.e.Outstanding() != 2<<30 {
				t.Fatalf("outer not placed: %s, %d", b.groups[30], b.e.Outstanding())
			}
			if below {
				b.groups[30] += "/inner"
			}
			p := plea{Name("codex-one", 0xdeadbeef), "codex-one", "", 2 << 30, 0, 1, 0}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			group, caps := b.groups[30], len(b.caps)
			b.round(asker{30, 30, p})
			if len(b.caps) != caps || b.groups[30] != group || b.e.Outstanding() != 2<<30 {
				t.Errorf("made a second place: %v, %s, outstanding %d", b.caps, b.groups[30], b.e.Outstanding())
			}
			_, err = b.e.Await(30, string(raw), time.Minute, nil)
			var r *Refusal
			if err == nil || errors.As(err, &r) || !strings.Contains(err.Error(), "already in hobb.slice") {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestARequestIsNotTrusted(t *testing.T) {
	b := newOutsideBox(t)
	good, _ := b.asks(30, Request{Session: "codex-one", Memory: 1 << 30, CPUs: 1})
	for name, bad := range map[string]func(*plea){
		"another's session": func(p *plea) { p.Session = "someone-else" },
		"a path":            func(p *plea) { p.ID = "../../x/" + p.ID },
		"any unit":          func(p *plea) { p.ID = "ssh.service" },
		"no cpus":           func(p *plea) { p.CPUs = -5 },
	} {
		a := good
		bad(&a.plea)
		b.round(a)
		if len(b.caps) != 0 || b.e.Outstanding() != 0 {
			t.Errorf("%s: made %v", name, b.caps)
		}
	}
}

func TestAskersAreFoundByTheirCommandLine(t *testing.T) {
	id := newName("codex-one")
	fake := t.TempDir()
	proc := func(pid int, comm string, args ...string) {
		dir := filepath.Join(fake, fmt.Sprint(pid))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for f, v := range map[string]string{"comm": comm + "\n", "cmdline": strings.Join(args, "\x00") + "\x00"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(v), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	me := os.Getpid() // askers reads the start from the real /proc
	req := `{"id":"` + id + `","session":"codex-one","cpus":1}`
	proc(me, "hobb", "hobb", "run", OutsideFlag, req, "--", "make")
	got := askers(fake, os.Geteuid())
	if len(got) != 1 || got[0].pid != int32(me) || got[0].plea.ID != id || got[0].start == 0 {
		t.Errorf("%+v", got)
	}
	if got := askers(fake, os.Geteuid()+1); len(got) != 0 {
		t.Errorf("another user's: %+v", got)
	}
	for name, args := range map[string][]string{
		"no request":         {"hobb", "run", "--", "make"},
		"only mentions it":   {"hobb", "run", "--", "echo", OutsideFlag, req},
		"half a request":     {"hobb", "run", OutsideFlag, "{", "--", "make"},
		"an endless request": {"hobb", "run", OutsideFlag, strings.Repeat(" ", mostAsked) + req, "--", "make"},
	} {
		proc(me, "hobb", args...)
		if got := askers(fake, os.Geteuid()); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	proc(me, "python3", "hobb", "run", OutsideFlag, req, "--", "make")
	if got := askers(fake, os.Geteuid()); len(got) != 0 {
		t.Errorf("another program: %+v", got)
	}
}

func TestAWatcherThatDiedBeforeTheMoveIsTakenOver(t *testing.T) {
	b := newOutsideBox(t)
	// 3 of 4 GiB: a second promise for the same job would not fit.
	a, raw := b.asks(30, Request{Session: "codex-one", Memory: 3 << 30, CPUs: 1})
	q := &queued{}
	if err := b.s.admit(a, q); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.e.ask(&q.g, q.pl); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b.restart()
	if b.round(a) {
		t.Error("it waits for itself")
	}
	if _, err := b.e.Await(30, raw, time.Minute, nil); err != nil || b.e.Outstanding() != 3<<30 {
		t.Errorf("%v, outstanding %d", err, b.e.Outstanding())
	}
}

func TestACopiedRequestTakesNothing(t *testing.T) {
	b := newOutsideBox(t)
	a, _ := b.asks(30, Request{Session: "codex-one", Memory: 1 << 30, CPUs: 1})
	b.round(a)
	b.restart()
	b.round(asker{31, 31, a.plea})
	if n := b.e.Outstanding(); n != 1<<30 || b.groups[31] != b.groups[20] {
		t.Errorf("outstanding %d, the copy is in %s", n, b.groups[31])
	}
}

func TestOneThatGaveUpIsNotMoved(t *testing.T) {
	b := newOutsideBox(t)
	a, _ := b.asks(30, Request{Session: "codex-one", Memory: 1 << 30, CPUs: 1})
	b.gone[30] = true // after the look at who asks
	b.round(a)
	b.round()
	if len(b.caps) != 0 || b.e.Outstanding() != 0 {
		t.Errorf("moved: %v", b.caps)
	}
}

func TestARefusalIsSaidUntilItIsHeard(t *testing.T) {
	b := newOutsideBox(t)
	a, raw := b.asks(30, Request{Session: "codex-one", Memory: 7 << 30, CPUs: 1})
	file, err := home.File(ledgerName)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Folder(file); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(file + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if !b.s.round([]asker{a}, func(string) {}) {
		t.Error("nothing left to say, and it was not heard")
	}
	f.Close()
	b.round(a)
	var r *Refusal
	if _, err := b.e.Await(30, raw, time.Minute, nil); !errors.As(err, &r) {
		t.Errorf("%v", err)
	}
}

func TestNoWaitStillLetsAGrantLand(t *testing.T) {
	b := newOutsideBox(t)
	a, raw := b.asks(30, Request{Session: "codex-one", Memory: 1 << 30, CPUs: 1})
	q := &queued{}
	if err := b.s.admit(a, q); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.e.ask(&q.g, q.pl); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b.e.Sleep = func(d time.Duration) {
		b.now = b.now.Add(d)
		b.round(a)
	}
	if _, err := b.e.Await(30, raw, 0, nil); err != nil {
		t.Error(err)
	}
}
