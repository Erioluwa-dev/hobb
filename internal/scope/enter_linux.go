package scope

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

// Snapshot is the process table Enter looks for the agent in.
type Snapshot = engine.Snapshot

const (
	lookEvery    = 500 * time.Millisecond
	moveEvery    = 5 * time.Millisecond
	movePatience = time.Second
	// A started job shows its memory within seconds; until then its place is
	// reserved.
	reservationTTL = 15 * time.Second
)

// Entrance is what Enter needs from the machine. New fills in the real one.
type Entrance struct {
	Slice      string
	Systemd    Systemd
	CgroupRoot string
	// Cgroup is a process's cgroup v2 path.
	Cgroup    func(pid int32) (string, error)
	Memory    func() (total, available uint64, err error)
	Processes func() (Snapshot, error)
	// Sessions are the ids of the agent sessions a process was started from.
	Sessions func(pid int32) []string
	// Born is a live process's start, in clock ticks since boot; Boot names the
	// boot. A pid alone may have been given to another process since.
	Born  func(pid int32) (ticks uint64, alive bool)
	Boot  func() string
	CPUs  int
	Now   func() time.Time
	Sleep func(time.Duration)
	// MinAvailable and MinRoom are what a start needs free, on the machine and
	// under the slice's cap.
	MinAvailable, MinRoom uint64
}

// New talks to the system manager as root and to the user's own otherwise.
func New() Entrance {
	return Entrance{
		Slice: Slice, Systemd: Busctl(os.Geteuid() != 0, runBusctl), CgroupRoot: "/sys/fs/cgroup",
		Cgroup: cgroupOf, Memory: health.Memory, Sessions: activity.SessionIDs,
		Born: born, Boot: bootID, CPUs: runtime.NumCPU(),
		Now: time.Now, Sleep: time.Sleep, MinAvailable: minAvailable, MinRoom: minRoom,
	}
}

// Of is the session whose scope the process is in.
func Of(pid int32) (string, bool) {
	c, err := cgroupOf(pid)
	if err != nil {
		return "", false
	}
	return Session(c)
}

// Enter moves the shell pid, which must be the caller's parent, into a scope of
// its own in the slice. With too little memory it waits, at most wait, and then
// returns a *Refusal. After any other error the command should simply run.
func (e Entrance) Enter(pid int32, session string, wait time.Duration) error {
	if !Valid(session) {
		return errors.New("a session id is 8 to 64 letters, digits and dashes")
	}
	if pid <= 1 {
		return fmt.Errorf("no shell to move: %w", ErrLeft)
	}
	if err := e.movable(pid); err != nil {
		return err
	}
	pl, err := e.place()
	if err != nil {
		return err
	}
	name := newName(session)
	if err := e.admit(pid, pl, pl.scope(e.Slice, name), session, wait); err != nil {
		return err
	}
	return e.move(pl, name, pid, 0, ScopeMax(pl.max))
}

// place is where heavy jobs go: the slice, its folder and its cap.
type place struct {
	root, dir string
	total     uint64
	max       uint64
	unset     bool // the slice has no cap yet
}

// scope is a job's cgroup as /proc writes it: the system manager calls its own
// root "", and /proc starts every path with "/".
func (p place) scope(slice, name string) string { return path.Join("/", p.root, slice, name) }

func (e Entrance) place() (place, error) {
	root, err := e.Systemd.Root()
	if err != nil {
		return place{}, fmt.Errorf("%w: %w", ErrNoManager, err)
	}
	return e.placeAt(root)
}

// usualRoot is where the service manager of this user has its slices.
func usualRoot() string {
	if uid := os.Geteuid(); uid != 0 {
		return fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service", uid, uid)
	}
	return ""
}

func (e Entrance) placeAt(root string) (place, error) {
	total, _, err := e.Memory()
	if err != nil {
		return place{}, err
	}
	most, ok := SliceMax(total)
	if !ok || most < e.MinRoom {
		return place{}, fmt.Errorf("this machine is too small to hold heavy jobs apart: %w", ErrLeft)
	}
	pl := place{root: root, dir: filepath.Join(e.CgroupRoot, root, e.Slice), total: total, max: most, unset: true}
	// A limit the slice already has stays: its owner may have changed it.
	if n, err := number(filepath.Join(pl.dir, "memory.max")); err == nil {
		pl.max, pl.unset = n, false
	}
	if pl.max < e.MinRoom {
		return place{}, fmt.Errorf("%s is capped below what one start asks for: %w", e.Slice, ErrLeft)
	}
	return pl, nil
}

func newName(session string) string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // never fails
	return Name(session, binary.LittleEndian.Uint32(b[:]))
}

// move puts pid into a new scope and waits until it is there. A cpuWeight of 0
// leaves the default.
func (e Entrance) move(pl place, name string, pid int32, cpuWeight, memoryMax uint64) error {
	if pl.unset {
		// Setting it again is harmless, so starts that race need no care.
		if err := e.Systemd.LimitSlice(e.Slice, weight, pl.max); err != nil {
			return err
		}
	}
	if err := e.Systemd.StartScope(name, e.Slice, pid, cpuWeight, memoryMax); err != nil {
		return err
	}
	// The move happens after the call returns, and memory the command takes
	// before it lands is outside the cap. It must land in this slice, not just
	// under a familiar name.
	want := pl.scope(e.Slice, name)
	for end := e.Now().Add(movePatience); ; e.Sleep(moveEvery) {
		if c, err := e.Cgroup(pid); err == nil && c == want {
			return nil
		}
		if !e.Now().Before(end) {
			return fmt.Errorf("process %d has not arrived in %s", pid, name)
		}
	}
}

// movable is nil for a shell that sits with the agent that runs it. A shell
// somewhere else was given a unit of its own, whose limits and lifetime it must
// keep.
func (e Entrance) movable(pid int32) error {
	group, err := e.Cgroup(pid)
	if err != nil {
		return err
	}
	if slices.Contains(strings.Split(group, "/"), e.Slice) {
		return fmt.Errorf("already in %s: %w", e.Slice, ErrLeft)
	}
	snap, err := e.snapshot(0)
	if err != nil {
		return err
	}
	agent, _, ok := engine.AgentAncestor(snap, snap.Self())
	switch {
	case !ok:
		return fmt.Errorf("no agent runs this shell: %w", ErrLeft)
	case agent.Pid == pid:
		return fmt.Errorf("the parent is the agent itself: %w", ErrLeft)
	}
	theirs, err := e.Cgroup(agent.Pid)
	if err != nil {
		return err
	}
	if theirs != group {
		return fmt.Errorf("the shell has a unit of its own, %s: %w", path.Base(group), ErrLeft)
	}
	return nil
}

// admit waits for memory. CPU is never waited for: the slice's weight sees to it.
func (e Entrance) admit(pid int32, pl place, scope, session string, wait time.Duration) error {
	for end := e.Now().Add(wait); ; e.Sleep(min(lookEvery, end.Sub(e.Now()))) {
		short, err := e.reserve(pid, pl, scope, session)
		if err != nil || short == "" {
			return err
		}
		if !e.Now().Before(end) {
			return &Refusal{short}
		}
	}
}

// lacking says what is too little for one more start beside the memory still
// held for others.
func (e Entrance) lacking(dir string, sliceMax, others uint64) (string, error) {
	_, available, err := e.Memory()
	if err != nil {
		return "", err
	}
	if need := e.MinAvailable + others; available < need {
		return fmt.Sprintf("%d MiB of memory is available and %d MiB is needed", available>>20, need>>20), nil
	}
	used, err := sliceUse(dir)
	if err != nil {
		return "", err
	}
	room := sliceMax - min(used, sliceMax)
	if need := e.MinRoom + others; room < need {
		return fmt.Sprintf("heavy jobs have %d MiB left of their %d MiB and %d MiB is needed", room>>20, sliceMax>>20, need>>20), nil
	}
	return "", nil
}

// sliceUse is the memory charged to the slice that the kernel cannot drop.
func sliceUse(dir string) (uint64, error) {
	current, err := number(filepath.Join(dir, "memory.current"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil // no job has started the slice yet
	}
	if err != nil {
		return 0, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	var cache uint64
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 2 && (f[0] == "inactive_file" || f[0] == "active_file") {
			n, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				return 0, err
			}
			cache += n
		}
	}
	return current - min(cache, current), nil
}

func number(file string) (uint64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

// InSlice reports whether pid runs in Slice. An error means it cannot be told.
func InSlice(pid int32) (bool, error) {
	c, err := cgroupOf(pid)
	if err != nil {
		return false, err
	}
	return sliced(c), nil
}

func cgroupOf(pid int32) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return p, nil
		}
	}
	return "", errors.New("no cgroup v2 here")
}

// table is the process table without what Enter does not need: ports, and the
// details of every process but the few on the way up.
type table []model.ProcInfo

// A zero PID requests the complete table for detached and service jobs.
func (e Entrance) snapshot(pid int32) (Snapshot, error) {
	if e.Processes != nil {
		return e.Processes()
	}
	if pid > 0 {
		if chain, err := platform.Parents(pid); err == nil {
			return table(chain), nil
		}
	}
	all, err := platform.List()
	return table(all), err
}

func (t table) Processes() []model.ProcInfo { return t }
func (table) Ports() map[int32][]uint32     { return nil }
func (table) Self() int32                   { return int32(os.Getpid()) }

// Detail has the command line, which tells an agent run by node or bun.
func (table) Detail(pid int32) model.Detail {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return model.Detail{}
	}
	return model.Detail{Cmdline: strings.ReplaceAll(strings.TrimRight(string(b), "\x00"), "\x00", " ")}
}
