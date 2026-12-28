package govern

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/label"
)

// NewRecord builds a pending record with the current boot ID and a safe label
// derived from command.
func NewRecord(id, session, command string, pid int32, start uint64, weight, quota int, at time.Time) Record {
	return Record{
		ID:      id,
		State:   RecordPending,
		BootID:  readBootID(),
		Pid:     pid,
		Start:   start,
		Label:   label.From(command),
		Session: session,
		Weight:  weight,
		Quota:   quota,
		At:      at,
		Targets: []Target{},
	}
}

func readBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func recordsPath() (string, error) {
	return home.File("limits.json")
}

// alone runs fn while no other hobb limits or undoes.
func alone(fn func()) error {
	path, err := recordsPath()
	if err != nil {
		return err
	}
	if err := home.Folder(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path+".change", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // also unlocks
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	fn()
	return nil
}

// withRecords holds one exclusive flock over reading, changing and saving
// limits.json so concurrent callers never drop each other's updates.
func withRecords(fn func([]Record) ([]Record, error)) error {
	path, err := recordsPath()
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
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)

	all, err := loadRecords(path)
	if err != nil {
		return err
	}
	next, err := fn(slices.Clone(all))
	if err != nil {
		return err
	}
	if next == nil {
		next = []Record{}
	}
	return saveJSON(path, next)
}

// readRecords reads limits.json under a shared flock so it never sees a state
// outside the lock discipline. It creates nothing, as a dry run lists limits
// too: with no lock file there is no writer to wait for, and one that starts
// now replaces limits.json whole.
func readRecords() ([]Record, error) {
	path, err := recordsPath()
	if err != nil {
		return nil, err
	}
	lf, err := os.Open(path + ".lock")
	if errors.Is(err, fs.ErrNotExist) {
		return loadRecords(path)
	}
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_SH); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	return loadRecords(path)
}

func loadRecords(path string) ([]Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	var all []Record
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// Versions before the first release kept other fields, the command line
	// among them. Their limits ended with that boot; the next save drops them.
	return slices.DeleteFunc(all, func(r Record) bool { return r.ID == "" }), nil
}

func saveJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return home.Write(path, append(b, '\n'))
}

// writePending records r as pending before the first system change is made. It
// refuses a second limit on the same job: undo must keep the values from
// before the first. Records that gone reports are cleared on the way.
func writePending(r Record, gone func(Record) bool) error {
	r.State = RecordPending
	if r.BootID == "" {
		r.BootID = readBootID()
	}
	if r.Targets == nil {
		r.Targets = []Target{}
	}
	return withRecords(func(all []Record) ([]Record, error) {
		if gone != nil {
			all = slices.DeleteFunc(all, gone)
		}
		if slices.ContainsFunc(all, func(o Record) bool { return o.ID == r.ID }) {
			return nil, errLimited(r.ID)
		}
		return append(all, r), nil
	})
}

func errLimited(id string) error {
	return fmt.Errorf("it is limited already; take that off first: hobb limit --undo %s", id)
}

// updateRecord replaces the record with r's id.
func updateRecord(r Record) error {
	return withRecords(func(all []Record) ([]Record, error) {
		i := slices.IndexFunc(all, func(o Record) bool { return o.ID == r.ID })
		if i < 0 {
			return nil, fmt.Errorf("record %q not found", r.ID)
		}
		all[i] = r
		return all, nil
	})
}

// removeRecord deletes a record by id once undo is complete or nothing it names exists.
func removeRecord(id string) error {
	return withRecords(func(all []Record) ([]Record, error) {
		return slices.DeleteFunc(all, func(o Record) bool { return o.ID == id }), nil
	})
}
