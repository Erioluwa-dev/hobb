package govern

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/home"
)

// lockPatience keeps the answer quick: a caller would rather decide itself.
const lockPatience = 200 * time.Millisecond

// A caller that stops asking has given up, and both lists are read and written
// on every call, so they stay small.
const (
	askingTTL   = 5 * time.Minute
	startedKept = time.Hour
	askingCap   = 200
	startedCap  = 1000
)

type lease struct {
	Token string `json:"token"`
	ID    string `json:"id"`
	Pid   int32  `json:"pid"`
	Start uint64 `json:"start_ticks"`
	Boot  string `json:"boot_id"`
	// Up is when it was given, since boot: the time of day can be set back.
	Up time.Duration `json:"up"`
}

// state is admit.json. Of a file of an older shape only what still fits is read.
type state struct {
	Leases  []lease          `json:"leases,omitempty"`
	Asking  map[string]asker `json:"asking,omitempty"` // by hashed caller
	Started startedList      `json:"started,omitempty"`
}

type asker struct{ First, Last int64 } // Unix nanoseconds

type started struct {
	At     int64 // Unix nanoseconds
	Waited time.Duration
}

// Both lists are kept as strings of number pairs: full ones written as JSON
// objects take over a millisecond to read on every call.
func appendPair(b []byte, x, y int64) []byte {
	b = strconv.AppendInt(b, x, 36)
	b = append(b, ':')
	return strconv.AppendInt(b, y, 36)
}

func parsePair(s string) (x, y int64, ok bool) {
	first, second, _ := strings.Cut(s, ":")
	x, errX := strconv.ParseInt(first, 36, 64)
	y, errY := strconv.ParseInt(second, 36, 64)
	return x, y, errX == nil && errY == nil
}

func (a asker) MarshalText() ([]byte, error) { return appendPair(nil, a.First, a.Last), nil }

// UnmarshalText leaves zeros for what it cannot read, which prune drops.
func (a *asker) UnmarshalText(b []byte) error {
	if x, y, ok := parsePair(string(b)); ok {
		*a = asker{x, y}
	}
	return nil
}

type startedList []started

func (l startedList) MarshalText() ([]byte, error) {
	var b []byte
	for _, e := range l {
		b = append(appendPair(b, e.At, int64(e.Waited)), ' ')
	}
	return b, nil
}

// UnmarshalText skips what it cannot read: the history is not worth an error.
func (l *startedList) UnmarshalText(b []byte) error {
	for pair := range strings.FieldsSeq(string(b)) {
		if at, waited, ok := parsePair(pair); ok {
			*l = append(*l, started{at, time.Duration(waited)})
		}
	}
	return nil
}

// hashed keeps a caller's id, which may say what it works on, off the disk.
func hashed(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:8])
}

func (s *state) prune(now time.Time) {
	for k, w := range s.Asking {
		// Abs: after a large step back nothing else would ever drop it.
		if now.Sub(time.Unix(0, w.Last)).Abs() >= askingTTL {
			delete(s.Asking, k)
		}
	}
	s.Started = slices.DeleteFunc(s.Started, func(e started) bool { return now.Sub(time.Unix(0, e.At)) >= startedKept })
}

// waiting notes that key asked and got no start. Over the cap the one silent
// longest goes: it is the least likely to still be there.
func (s *state) waiting(key string, first, now int64) {
	if s.Asking == nil {
		s.Asking = map[string]asker{}
	}
	s.Asking[key] = asker{first, now}
	for len(s.Asking) > askingCap {
		oldest := key
		for k, w := range s.Asking {
			if w.Last < s.Asking[oldest].Last {
				oldest = k
			}
		}
		delete(s.Asking, oldest)
	}
}

// admitter hands out a few leases at a time for this user on this machine.
type admitter struct {
	machine func() (Machine, error)
	now     func() time.Time
	up      func() time.Duration
	boot    func() string
	born    func(pid int32) (uint64, bool)
	write   func(path string, b []byte) error
}

func realAdmitter() admitter {
	return admitter{ReadMachine, time.Now, activity.Uptime, readBootID, realNiceSys().procBorn, home.Write}
}

// Admit answers for the process pid, which the lease dies with.
func Admit(pid int32, id string) (Admission, error) { return realAdmitter().admit(pid, id) }

// ReleaseLease ends the lease, if it is the one that holds.
func ReleaseLease(token string) (Release, error) { return realAdmitter().release(token) }

func (a admitter) admit(pid int32, id string) (Admission, error) {
	born, ok := a.born(pid)
	if !ok {
		return Admission{}, fmt.Errorf("no process %d", pid)
	}
	m, err := a.machine()
	if err != nil {
		return Admission{}, err
	}
	out, room := wait("starting"), Room(m)
	if !room.OK {
		out = wait(room.Short)
	}
	asked := false
	err = a.withState(func(s *state) bool {
		asked = true
		now, boot, up := a.now(), a.boot(), a.up()
		s.prune(now)
		// Another process or boot with the same id is another asker.
		key := hashed(fmt.Sprintf("%q %d %d %q", id, pid, born, boot))
		first := now.UnixNano()
		if w, ok := s.Asking[key]; ok {
			first = w.First
		}
		s.Leases = slices.DeleteFunc(s.Leases, func(l lease) bool { return !a.holds(l, up, boot) })
		held := len(s.Leases)
		// The memory of those still starting is not taken yet, but it will be.
		if !room.OK || held >= starting(m.CPUs) || m.unpromised() < uint64(held+1)*roomMemory {
			s.waiting(key, first, now.UnixNano())
			return true
		}
		l := lease{Token: rand.Text(), ID: hashed(id), Pid: pid, Start: born, Boot: boot, Up: up}
		s.Leases = append(s.Leases, l)
		out = start(l.Token)
		delete(s.Asking, key)
		s.Started = append(s.Started, started{now.UnixNano(), time.Duration(max(0, now.UnixNano()-first))})
		s.Started = s.Started[max(0, len(s.Started)-startedCap):]
		return true
	})
	// A start needs its lease on disk. A wait is already decided, and noting
	// how long it lasts must not turn it into an error.
	if err != nil && (out.Decision == "start" || room.OK && !asked) {
		return Admission{}, err
	}
	out.Degraded = m.Degraded
	return out, nil
}

func (a admitter) release(token string) (Release, error) {
	out := Release{V: admitVersion}
	err := a.withState(func(s *state) bool {
		up, boot := a.up(), a.boot()
		s.Leases = slices.DeleteFunc(s.Leases, func(l lease) bool {
			ours := l.Token == token && a.holds(l, up, boot)
			out.Released = out.Released || ours
			return ours
		})
		return out.Released
	})
	return out, err
}

func (a admitter) holds(l lease, up time.Duration, boot string) bool {
	age := up - l.Up
	born, ok := a.born(l.Pid)
	return age >= 0 && age < leaseTTL && ok && born == l.Start && l.Boot == boot
}

// Starts lists the starts after since, for history. It takes no lock and changes
// nothing: the file is only ever replaced whole.
func Starts(since time.Time) ([]Start, error) {
	path, err := home.File("admit.json")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Start
	for _, e := range decodeState(b).Started {
		if at := time.Unix(0, e.At).UTC(); at.After(since) {
			out = append(out, Start{At: at, Waited: max(0, e.Waited)})
		}
	}
	return out, nil
}

func decodeState(b []byte) state {
	var s state
	if json.Unmarshal(b, &s) != nil {
		return state{}
	}
	return s
}

// withState shows fn the state on file and saves it when fn says so, all under
// one lock.
func (a admitter) withState(fn func(*state) bool) error {
	path, err := home.File("admit.json")
	if err != nil {
		return err
	}
	if err := home.Folder(path); err != nil {
		return err
	}
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close() // also unlocks
	for end := time.Now().Add(lockPatience); ; time.Sleep(2 * time.Millisecond) {
		err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		if time.Now().After(end) {
			return errors.New("admit.json stayed locked")
		}
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// It holds seconds of state: better a new one than no answer.
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	st := decodeState(b)
	if !fn(&st) {
		return nil
	}
	if b, err = json.Marshal(st); err != nil {
		return err
	}
	return a.write(path, b)
}
