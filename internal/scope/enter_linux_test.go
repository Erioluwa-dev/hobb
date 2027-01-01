package scope_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const (
	gib   = uint64(1) << 30
	shell = int32(300)
	self  = int32(400)
	agent = int32(200)
	own   = "/system.slice/agent.service"
)

type processes []model.ProcInfo

func (p processes) Processes() []model.ProcInfo { return p }
func (p processes) Detail(int32) model.Detail   { return model.Detail{} }
func (p processes) Ports() map[int32][]uint32   { return nil }
func (p processes) Self() int32                 { return self }

// box is a machine that exists only in memory and a temporary folder.
type box struct {
	t         *testing.T
	cgroups   map[int32]string
	available uint64
	total     uint64
	now       time.Time
	calls     []string
	fail      map[string]error
	stuck     bool // the move never lands
	onSleep   func()
	dead      map[int32]bool
	roots     int
}

// Root is empty, as the system manager answers; the paths in /proc start with "/".
func (b *box) Root() (string, error) {
	b.roots++
	return "", b.fail["root"]
}

func (b *box) LimitSlice(name string, weight, max uint64) error {
	b.calls = append(b.calls, fmt.Sprintf("limit %s %d %d", name, weight, max))
	return b.fail["limit"]
}

func (b *box) StartScope(name, slice string, pid int32, weight, max uint64) error {
	call := fmt.Sprintf("start %s %d %d", slice, pid, max)
	if weight > 0 {
		call += fmt.Sprintf(" weight %d", weight)
	}
	b.calls = append(b.calls, call)
	if b.fail["start"] == nil && !b.stuck {
		b.cgroups[pid] = "/" + slice + "/" + name
	}
	return b.fail["start"]
}

func newBox(t *testing.T) (*box, scope.Entrance) {
	t.Setenv(home.Env, t.TempDir())
	b := &box{t: t, total: 8 * gib, available: 5 * gib, now: time.Unix(1000, 0), fail: map[string]error{},
		cgroups: map[int32]string{shell: own, agent: own, self: own}}
	root := t.TempDir()
	e := scope.New()
	e.Systemd = b
	e.CgroupRoot = root
	e.Cgroup = func(pid int32) (string, error) {
		if c, ok := b.cgroups[pid]; ok {
			return c, nil
		}
		return "", os.ErrNotExist
	}
	e.Memory = func() (uint64, uint64, error) { return b.total, b.available, b.fail["memory"] }
	e.Processes = func() (scope.Snapshot, error) {
		return processes{
			{Pid: agent, Name: "claude", PPid: 1}, {Pid: shell, Name: "bash", PPid: agent}, {Pid: self, Name: "hobb", PPid: shell},
		}, b.fail["processes"]
	}
	e.Born = func(pid int32) (uint64, bool) { return uint64(pid), !b.dead[pid] }
	e.Boot = func() string { return "boot" }
	e.Sessions = func(int32) []string { return nil }
	e.CPUs = 4
	e.Now = func() time.Time { return b.now }
	e.Sleep = func(d time.Duration) {
		b.now = b.now.Add(d)
		if b.onSleep != nil {
			b.onSleep()
		}
	}
	return b, e
}

func (b *box) slice(e scope.Entrance, files map[string]string) {
	dir := filepath.Join(e.CgroupRoot, scope.Slice)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		b.t.Fatal(err)
	}
	for name, v := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			b.t.Fatal(err)
		}
	}
}

func TestEnterMovesTheShell(t *testing.T) {
	b, e := newBox(t)
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
	max := 8*gib - 8*gib/5
	want := []string{fmt.Sprintf("limit hobb.slice 20 %d", max), fmt.Sprintf("start hobb.slice %d %d", shell, max/4*3)}
	if !slices.Equal(b.calls, want) {
		t.Errorf("calls %q, want %q", b.calls, want)
	}
	if got, ok := scope.Session(b.cgroups[shell]); !ok || got != id {
		t.Errorf("cgroup %q", b.cgroups[shell])
	}
}

func TestEnterKeepsTheLimitsASliceHas(t *testing.T) {
	b, e := newBox(t)
	b.slice(e, map[string]string{"memory.max": fmt.Sprintf("%d\n", 4*gib), "memory.current": "0\n"})
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
	if want := []string{fmt.Sprintf("start hobb.slice %d %d", shell, 3*gib)}; !slices.Equal(b.calls, want) {
		t.Errorf("calls %q, want %q", b.calls, want)
	}
}

func TestEnterLeavesAlone(t *testing.T) {
	for name, set := range map[string]func(*box, *scope.Entrance){
		"already inside":  func(b *box, _ *scope.Entrance) { b.cgroups[shell] = "/hobb.slice/hobb-x.scope" },
		"own service":     func(b *box, _ *scope.Entrance) { b.cgroups[shell] = "/system.slice/render.service" },
		"own run scope":   func(b *box, _ *scope.Entrance) { b.cgroups[shell] = "/system.slice/run-r1.scope" },
		"parent is agent": func(_ *box, e *scope.Entrance) { e.Processes = agentIsParent },
		"no agent": func(_ *box, e *scope.Entrance) {
			e.Processes = func() (scope.Snapshot, error) {
				return processes{{Pid: shell, Name: "bash", PPid: 1}, {Pid: self, Name: "hobb", PPid: shell}}, nil
			}
		},
		"tiny machine": func(b *box, _ *scope.Entrance) { b.total = 2 * gib },
	} {
		b, e := newBox(t)
		set(b, &e)
		before := b.cgroups[shell]
		if err := e.Enter(shell, id, time.Second); !errors.Is(err, scope.ErrLeft) {
			t.Errorf("%s: %v", name, err)
		}
		if len(b.calls) != 0 || b.cgroups[shell] != before {
			t.Errorf("%s: touched %q", name, b.calls)
		}
	}
}

func agentIsParent() (scope.Snapshot, error) {
	return processes{{Pid: shell, Name: "claude", PPid: 1}, {Pid: self, Name: "hobb", PPid: shell}}, nil
}

func TestEnterRefusesAfterWaiting(t *testing.T) {
	for name, set := range map[string]func(*box, scope.Entrance){
		"machine": func(b *box, _ scope.Entrance) { b.available = gib },
		"slice": func(b *box, e scope.Entrance) {
			b.slice(e, map[string]string{"memory.max": "4294967296", "memory.current": "4000000000", "memory.stat": "inactive_file 100\n"})
		},
	} {
		b, e := newBox(t)
		set(b, e)
		start := b.now
		var r *scope.Refusal
		if err := e.Enter(shell, id, 10*time.Second); !errors.As(err, &r) || !strings.Contains(r.Short, "MiB") {
			t.Fatalf("%s: %v", name, err)
		}
		if waited := b.now.Sub(start); waited < 10*time.Second || waited > 11*time.Second {
			t.Errorf("%s: waited %v", name, waited)
		}
		if len(b.calls) != 0 {
			t.Errorf("%s: %q", name, b.calls)
		}
	}
}

func TestFileCacheIsRoom(t *testing.T) {
	b, e := newBox(t)
	b.slice(e, map[string]string{"memory.max": "4294967296", "memory.current": "4000000000",
		"memory.stat": "anon 1\ninactive_file 2000000000\nactive_file 1000000000\n"})
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
}

func TestRoomAppearsWhileWaiting(t *testing.T) {
	b, e := newBox(t)
	b.available = gib
	start := b.now
	b.onSleep = func() {
		if b.now.Sub(start) >= 2*time.Second {
			b.available = 4 * gib
		}
	}
	if err := e.Enter(shell, id, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestTwoEntersCannotTakeTheLastRoom(t *testing.T) {
	b, e := newBox(t)
	b.available = 2 * gib // room for one start, not two
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
	const second = int32(301)
	b.cgroups[second] = own
	e.Processes = func() (scope.Snapshot, error) {
		return processes{{Pid: agent, Name: "claude", PPid: 1}, {Pid: second, Name: "bash", PPid: agent}, {Pid: self, Name: "hobb", PPid: second}}, nil
	}
	var r *scope.Refusal
	if err := e.Enter(second, id, 0); !errors.As(err, &r) {
		t.Fatalf("the second got in: %v", err)
	}
	b.now = b.now.Add(time.Minute) // the reservation expires
	if err := e.Enter(second, id, 0); err != nil {
		t.Fatal(err)
	}
}

func TestAReservationEndsWithItsShell(t *testing.T) {
	b, e := newBox(t)
	b.available = 2 * gib
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
	b.dead = map[int32]bool{shell: true}
	b.cgroups[shell] = own
	if err := e.Enter(shell, id, 0); err != nil {
		t.Fatal(err)
	}
}

func TestEnterFailsOpen(t *testing.T) {
	broken := errors.New("broken")
	for _, what := range []string{"root", "limit", "start", "memory", "processes", "cgroup", "stuck", "state"} {
		b, e := newBox(t)
		b.fail[what] = broken
		b.available = 5 * gib
		var r *scope.Refusal
		switch what {
		case "cgroup":
			delete(b.cgroups, shell)
		case "stuck":
			b.stuck = true
		case "state":
			// Without its state folder there is no reservation, but still a cap.
			file := filepath.Join(t.TempDir(), "f")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(home.Env, file)
			if err := e.Enter(shell, id, time.Second); err != nil {
				t.Errorf("state: %v", err)
			}
			continue
		}
		start := b.now
		err := e.Enter(shell, id, time.Minute)
		if err == nil || errors.As(err, &r) {
			t.Errorf("%s: %v", what, err)
		}
		if waited := b.now.Sub(start); waited > 2*time.Second {
			t.Errorf("%s: held the command %v", what, waited)
		}
	}
}

func TestEnterRefusesHostileIDs(t *testing.T) {
	b, e := newBox(t)
	for _, bad := range []string{"", "../x", "a;b c d e f", strings.Repeat("a", 65)} {
		if err := e.Enter(shell, bad, 0); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(b.calls) != 0 {
		t.Errorf("%q", b.calls)
	}
}

// What a start has used is in the slice's and the machine's numbers already, so
// only the rest of its reservation is still held for it.
func TestAStartHoldsOnlyWhatItHasNotUsed(t *testing.T) {
	const mib = uint64(1) << 20
	for _, tc := range []struct {
		name string
		// used by the first start's own scope, "" when it cannot be read
		used, cache      string
		available, slice uint64
		in               bool
	}{
		{"unknown holds it all", "", "", 2048*mib - 1, 0, false},
		{"unknown holds it all, and no more", "", "", 2048 * mib, 0, true},
		{"machine short of the rest", "805306368", "0", 1280*mib - 1, 0, false},
		{"machine has the rest", "805306368", "0", 1280 * mib, 0, true},
		{"slice short of the rest", "805306368", "0", 4096 * mib, 2816*mib + 1, false},
		{"slice has the rest", "805306368", "0", 4096 * mib, 2816 * mib, true},
		{"file cache is not use", "805306368", "805306368", 2048*mib - 1, 0, false},
		{"more than asked for holds nothing", "2147483648", "0", 1024 * mib, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, e := newBox(t)
			e.MinAvailable, e.MinRoom = gib, gib
			if err := e.Enter(shell, id, 0); err != nil {
				t.Fatal(err)
			}
			b.slice(e, map[string]string{"memory.max": "4294967296", "memory.current": fmt.Sprint(tc.slice)})
			if tc.used != "" {
				dir := filepath.Join(e.CgroupRoot, b.cgroups[shell])
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				for file, v := range map[string]string{"memory.current": tc.used, "memory.stat": "inactive_file " + tc.cache + "\n"} {
					if err := os.WriteFile(filepath.Join(dir, file), []byte(v), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			b.available = tc.available
			const second = int32(301)
			b.cgroups[second] = own
			e.Processes = func() (scope.Snapshot, error) {
				return processes{{Pid: agent, Name: "claude", PPid: 1}, {Pid: second, Name: "bash", PPid: agent}, {Pid: self, Name: "hobb", PPid: second}}, nil
			}
			var r *scope.Refusal
			err := e.Enter(second, id, 0)
			if tc.in && err != nil || !tc.in && !errors.As(err, &r) {
				t.Errorf("in=%v: %v", tc.in, err)
			}
		})
	}
}
