package scope

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

const (
	ledgerName   = "budget.json"
	lockPatience = 500 * time.Millisecond
	// servedKept is how long a session's last turn counts.
	servedKept = time.Hour
)

// errBusy says another process held the ledger all the time we could wait.
var errBusy = errors.New("the budget is locked by another process")

// ledger is budget.json: everything promised on this machine, and who waits.
// It never holds a command line, a path of the user's or an argument.
type ledger struct {
	Grants  []Grant              `json:"grants,omitempty"`
	Waiting []Waiter             `json:"waiting,omitempty"`
	Served  map[string]time.Time `json:"served,omitempty"` // by session
	Answers []answer             `json:"answers,omitempty"`
}

// locked shows fn the ledger without what is over, and saves it when fn says
// so, all under one lock.
func (e Entrance) locked(fn func(*ledger) (save bool, err error)) error {
	file, err := home.File(ledgerName)
	if err != nil {
		return err
	}
	if err := home.Folder(file); err != nil {
		return err
	}
	f, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // also unlocks
	for end := time.Now().Add(lockPatience); ; time.Sleep(2 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		if time.Now().After(end) {
			return errBusy
		}
	}
	l, err := e.read(file)
	if err != nil {
		return err
	}
	save, err := fn(&l)
	if err != nil || !save {
		return err
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return home.Write(file, b)
}

// peek is the ledger as it is now, without the lock: the file is only ever
// replaced whole.
func (e Entrance) peek() (ledger, error) {
	file, err := home.File(ledgerName)
	if err != nil {
		return ledger{}, err
	}
	return e.read(file)
}

func (e Entrance) read(file string) (ledger, error) {
	var l ledger
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return l, err
	}
	// One that cannot be read is no reason to stop all work: the next save
	// replaces it.
	if err != nil || json.Unmarshal(b, &l) != nil {
		return ledger{}, nil
	}
	now, boot := e.Now(), e.Boot()
	if boot == "" {
		return ledger{}, errors.New("cannot tell which boot this is, so nor what is still promised")
	}
	l.Grants = slices.DeleteFunc(l.Grants, func(g Grant) bool { return !e.holds(g, boot, now) })
	l.Waiting = slices.DeleteFunc(l.Waiting, func(w Waiter) bool { return w.Boot != boot || !e.same(w.Grant) })
	l.Answers = slices.DeleteFunc(l.Answers, func(a answer) bool { return !e.same(Grant{Pid: a.Pid, Start: a.Start}) })
	for i := range l.Waiting {
		l.Waiting[i].tend(now)
	}
	for id, at := range l.Served {
		if now.Sub(at).Abs() >= servedKept {
			delete(l.Served, id)
		}
	}
	return l, nil
}

func (e Entrance) same(g Grant) bool {
	born, alive := e.Born(g.Pid)
	return alive && born == g.Start
}

// holds reports whether g still has its place. A job's lasts until its scope is
// empty: what it started may outlive the process that asked.
func (e Entrance) holds(g Grant, boot string, now time.Time) bool {
	if g.Boot != boot {
		return false
	}
	if g.Enter {
		// Abs: after the clock is set back an old one must still expire.
		return now.Sub(g.At).Abs() < reservationTTL && e.same(g)
	}
	return e.same(g) || e.populated(g.Scope)
}

func (e Entrance) populated(scope string) bool {
	b, err := os.ReadFile(filepath.Join(e.CgroupRoot, scope, "cgroup.events"))
	return err == nil && scope != "" && bytes.Contains(b, []byte("populated 1"))
}

// used is what g's scope holds already, and so is in the slice's and the
// machine's numbers. 0 when it cannot be told.
func (e Entrance) used(g Grant) uint64 {
	if g.Scope == "" {
		return 0
	}
	n, err := sliceUse(filepath.Join(e.CgroupRoot, g.Scope))
	if err != nil {
		return 0
	}
	return n
}

// outstanding is what was promised and is not in use yet.
func (e Entrance) outstanding(l ledger) uint64 {
	var n uint64
	for _, g := range l.Grants {
		if !g.Failed {
			n += g.Memory - min(e.used(g), g.Memory)
		}
	}
	return n
}

// Outstanding is the memory promised to heavy jobs that they have not taken
// yet, 0 when that cannot be told. It takes no lock.
func (e Entrance) Outstanding() uint64 {
	l, err := e.peek()
	if err != nil {
		return 0
	}
	return e.outstanding(l)
}

// reserve looks and takes a place for enter under one lock, so that two starts
// at the same moment cannot both have the last room. If the ledger cannot be
// kept it only looks.
func (e Entrance) reserve(pid int32, pl place, scope, session string) (short string, err error) {
	looked := false
	lerr := e.locked(func(l *ledger) (bool, error) {
		looked = true
		l.Grants = slices.DeleteFunc(l.Grants, func(g Grant) bool { return g.Enter && g.Pid == pid })
		now, others, first := e.Now(), e.outstanding(*l), ""
		// Nor may this pass a job that everyone else has to wait for.
		if r, rerr := e.room(*l, pl); rerr == nil {
			for _, w := range l.Waiting {
				if w.closed(now) && !w.silent(now) && r.possible(w) {
					others += w.Memory
					first += fmt.Sprintf(", %d MiB of it for %s, which is next in line", w.Memory>>20, cmp.Or(w.Label, "a job"))
				}
			}
		}
		if short, err = e.lacking(pl.dir, pl.max, others); err != nil || short != "" {
			if short != "" {
				short += first
			}
			return false, nil
		}
		for i := range l.Waiting {
			// These are small and many, so the time alone counts, not the times.
			if w := &l.Waiting[i]; w.PassedAt.IsZero() {
				w.PassedAt = now
			}
		}
		born, _ := e.Born(pid)
		l.Grants = append(l.Grants, Grant{ID: path.Base(scope), Session: session, Memory: e.MinRoom, Pid: pid,
			Start: born, Boot: e.Boot(), Scope: scope, At: now, Enter: true})
		return true, nil
	})
	if lerr != nil && !looked {
		return e.lacking(pl.dir, pl.max, e.Outstanding())
	}
	return short, err // a place that was not saved only makes the next start see less
}

// room is what one more job could have now.
func (e Entrance) room(l ledger, pl place) (room, error) {
	// First what is not taken yet: a job that grows meanwhile is then counted
	// twice, and never not at all.
	keep, promised, cpus := keepFree(pl.total), e.outstanding(l), 0
	_, available, err := e.Memory()
	if err != nil {
		return room{}, err
	}
	use, err := sliceUse(pl.dir)
	if err != nil {
		return room{}, err
	}
	for _, g := range l.Grants {
		if !g.Failed {
			cpus += g.CPUs
		}
	}
	return room{
		Memory:  min(less(available, keep+promised), less(pl.max, use+promised)),
		Most:    min(less(available+use, keep), pl.max),
		CPUs:    max(0, e.CPUs-cpus),
		AllCPUs: e.CPUs,
	}, nil
}

func less(a, b uint64) uint64 { return a - min(a, b) }

// born is a process's start in clock ticks. One that has ended but was not
// waited for yet is not alive.
func born(pid int32) (uint64, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(int(pid)) + "/stat")
	if err != nil {
		return 0, false
	}
	// The name before the last ")" may hold anything.
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return 0, false
	}
	n, err := strconv.ParseUint(f[19], 10, 64)
	return n, err == nil
}

func bootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
