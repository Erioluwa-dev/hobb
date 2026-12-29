package govern

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"golang.org/x/sys/unix"
)

// ReadMachine takes the few readings advice and admission go by.
func ReadMachine() (Machine, error) {
	promised := scope.New().Outstanding() // first: see scope's room
	m, err := readMachine(health.Pressure, health.Load)
	m.Promised = promised
	return m, err
}

func readMachine(pressure func(resource, line, window string) (float64, error), load func() (float64, error)) (Machine, error) {
	m := Machine{CPUs: runtime.NumCPU()}
	var err error
	if m.MemoryTotal, m.MemoryFree, err = health.Memory(); err != nil {
		return m, err
	}
	var errs [3]error
	m.CPUNow, errs[0] = pressure("cpu", "some", "avg10")
	m.CPUMinute, errs[1] = pressure("cpu", "some", "avg60")
	m.MemoryStall, errs[2] = pressure("memory", "full", "avg60")
	if err := errors.Join(errs[:]...); err != nil {
		l, lerr := load()
		if lerr != nil {
			return m, errors.Join(err, lerr)
		}
		m.CPUNow, m.CPUMinute, m.MemoryStall = 0, 0, 0
		m.Load, m.Degraded = l/float64(m.CPUs), "no pressure readings here; going by load and free memory"
	}
	return m, nil
}

var errQuota = errors.New("a quota needs a job with a service of its own; this one shares its service or login with other work")

// limiter makes jobs yield where they are. A job is never moved: out of its
// service it would escape that service's own caps and outlive its stop.
type limiter struct {
	service serviceSys
	nice    niceSys
	alive   func(activity.Member) bool
	boot    func() string
	leaders func([]activity.Member) []activity.Member
	// restorable: we may set a nice value back to this one.
	restorable func(nice int) bool
}

func realLimiter() limiter {
	return limiter{realServiceSys(), realNiceSys(), activity.Alive, readBootID, activity.Leaders, mayLowerNice}
}

func (l limiter) at(since uint64) limiter {
	l.service.since = since
	return l
}

// Plan says how the job would be made to yield, and changes nothing.
// since is activity.Ticks from before the job was looked up.
func Plan(s activity.Session, j activity.Job, since uint64, weight, quota int) (Record, error) {
	r, _, err := realLimiter().at(since).plan(s.ID, j.Command, j.Pid, j.Members(), weight, quota)
	return r, err
}

// Apply plans afresh and makes the job yield.
func Apply(s activity.Session, j activity.Job, since uint64, weight, quota int) (Record, error) {
	return realLimiter().at(since).apply(s.ID, j.Command, j.Pid, j.Members(), weight, quota)
}

// ApplyAuto is Apply for a limit nobody asked for: the default weight, no
// quota, and on record as automatic from before the first change.
func ApplyAuto(s activity.Session, j activity.Job, since uint64) (Record, error) {
	if !j.Proven {
		return Record{}, ErrUnproven
	}
	return realLimiter().at(since).applyAuto(s.ID, j.Command, j.Pid, j.Members())
}

// ListAuto returns the automatic limits of List. One in state RecordLeftover
// has been tried already.
func ListAuto() ([]Record, error) {
	all, err := List()
	return slices.DeleteFunc(all, func(r Record) bool { return !r.Auto }), err
}

// UndoAuto takes off a limit hobb set by itself. It returns
// ErrNotAutomatic for a person's, and ErrLeftover, with what was left the
// first time, when someone else's changes stay.
func UndoAuto(id string) ([]string, error) { return realLimiter().undoAuto(id) }

// Undo takes a limit off and returns what it left alone because someone else
// has changed it since.
func Undo(id string) ([]string, error) { return realLimiter().undo(id) }

// List returns the limits that still hold something, half-made ones included.
func List() ([]Record, error) {
	all, err := readRecords()
	return slices.DeleteFunc(all, realLimiter().gone), err
}

// plan picks the way: the job's own service when it is exactly that, nice
// values otherwise.
func (l limiter) plan(session, command string, pid int32, members []activity.Member, weight, quota int) (Record, []activity.Member, error) {
	members, err := l.living(pid, members)
	if err != nil {
		return Record{}, nil, err
	}
	r := NewRecord(fmt.Sprintf("job-%d", pid), session, command, pid, members[0].StartTicks, 0, 0, time.Now())
	r.BootID, r.Ticks = l.boot(), activity.Ticks()
	all, err := readRecords()
	if err != nil {
		return Record{}, nil, err
	}
	if old, ok := l.automatic(all, members); ok {
		r, err := l.takeover(old, members, weight, quota)
		return r, members, err
	}
	if i := slices.IndexFunc(all, func(o Record) bool { return o.Pid == pid && o.Start == r.Start && !l.gone(o) }); i >= 0 {
		return Record{}, nil, errLimited(all[i].ID)
	}
	target, err := l.service.plan(members, weight, quota)
	switch {
	case err != nil:
		return Record{}, nil, err
	case target.Unit != "":
		if target.Before == target.Set {
			return Record{}, nil, fmt.Errorf("%s is held to that or less already (%s)", target.Unit, target.Before)
		}
		r.ID, r.Unit, r.InvocationID = target.Unit, target.Unit, target.InvocationID
		r.Weight, r.Quota, r.Targets = weight, quota, []Target{target}
	case quota > 0:
		return Record{}, nil, errQuota
	default:
		if r.Targets, err = l.nice.lower(members); err != nil {
			return Record{}, nil, err
		}
		if l.leaders != nil {
			r.Leaders = l.leaders(members)
		}
		if r.raised() == 0 {
			return Record{}, nil, fmt.Errorf("it yields already: every thread has nice %d or higher", niceTarget)
		}
		for _, t := range r.Targets {
			if before, err := strconv.Atoi(t.Before); err != nil || t.Before != t.Set && !l.restorable(before) {
				return Record{}, nil, errors.New("this user may slow the job but not undo that, so it is not done; run it as root")
			}
		}
	}
	return r, members, nil
}

func (l limiter) living(pid int32, members []activity.Member) ([]activity.Member, error) {
	members = slices.DeleteFunc(slices.Clone(members), func(m activity.Member) bool { return !l.alive(m) })
	if len(members) == 0 || members[0].Pid != pid {
		return nil, errors.New("the job has ended")
	}
	return members, nil
}

// automatic finds the limit hobb set by itself on this job, or on the
// service that is now this job's.
func (l limiter) automatic(all []Record, members []activity.Member) (Record, bool) {
	i := slices.IndexFunc(all, func(r Record) bool {
		return r.Auto && !l.gone(r) && (r.Pid == members[0].Pid && r.Start == members[0].StartTicks ||
			r.Unit != "" && r.Unit == filepath.Base(l.service.ownService(members)))
	})
	if i < 0 {
		return Record{}, false
	}
	return all[i], true
}

// takeover says what a person's limit in place of the automatic one would be,
// going by the values from before it. It changes nothing.
func (l limiter) takeover(old Record, members []activity.Member, weight, quota int) (Record, error) {
	r := old
	r.Auto = false
	if old.Unit == "" {
		if quota > 0 {
			return Record{}, errQuota
		}
		return r, nil
	}
	now, err := l.service.plan(members, weight, quota)
	if err != nil {
		return Record{}, err
	}
	if now.Unit != old.Unit {
		return Record{}, errLimited(old.ID)
	}
	now.Before = old.Targets[0].Before
	now.Set = strings.Join(parseProps(now.Before).tighter(weight, quota).props(), " ")
	if now.Before == now.Set {
		return Record{}, fmt.Errorf("%s is held to that or less without this limit (%s); to take it off: hobb limit --undo %s --yes", now.Unit, now.Before, old.ID)
	}
	r.Weight, r.Quota, r.Targets = weight, quota, []Target{now}
	return r, nil
}

// apply and undo each run alone: an undo between the pending record and the
// change would remove the record of a change still to come.
func (l limiter) apply(session, command string, pid int32, members []activity.Member, weight, quota int) (r Record, err error) {
	if lerr := alone(func() {
		// A person wins over an automatic limit: it comes off first, so the new
		// one records the values from before both.
		if err = l.makeWay(session, command, pid, members, weight, quota); err == nil {
			r, err = l.applyAlone(session, command, pid, members, weight, quota, false)
		}
	}); lerr != nil {
		return Record{}, lerr
	}
	return r, err
}

func (l limiter) applyAuto(session, command string, pid int32, members []activity.Member) (r Record, err error) {
	if lerr := alone(func() { r, err = l.applyAlone(session, command, pid, members, Weight, 0, true) }); lerr != nil {
		return Record{}, lerr
	}
	return r, err
}

// makeWay takes the automatic limit off a job a person is about to limit, once
// it is known that theirs can be set.
func (l limiter) makeWay(session, command string, pid int32, members []activity.Member, weight, quota int) error {
	members, err := l.living(pid, members)
	if err != nil {
		return err
	}
	all, err := readRecords()
	if err != nil {
		return err
	}
	old, ok := l.automatic(all, members)
	if !ok {
		return nil
	}
	if _, _, err := l.plan(session, command, pid, members, weight, quota); err != nil {
		return err
	}
	if _, err := l.undoAlone(old.ID); err != nil {
		return err
	}
	// What someone else changed stays, and is what the new limit starts from.
	return removeRecord(old.ID)
}

func (l limiter) undoAuto(id string) (left []string, err error) {
	if lerr := alone(func() { left, err = l.undoAutoAlone(id) }); lerr != nil {
		return nil, lerr
	}
	return left, err
}

// undoAutoAlone checks under the lock that the limit is still automatic, then
// undoes it as a person's undo would, but only once.
func (l limiter) undoAutoAlone(id string) ([]string, error) {
	all, err := readRecords()
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(r Record) bool { return r.ID == id }); i >= 0 {
		if !all[i].Auto {
			return nil, ErrNotAutomatic
		}
		if all[i].State == RecordLeftover && !l.gone(all[i]) {
			return nil, ErrLeftover
		}
	}
	left, err := l.undoAlone(id)
	if err == nil && len(left) > 0 {
		err = ErrLeftover
	}
	return left, err
}

func (l limiter) undo(id string) (left []string, err error) {
	if lerr := alone(func() { left, err = l.undoAlone(id) }); lerr != nil {
		return nil, lerr
	}
	return left, err
}

func (l limiter) applyAlone(session, command string, pid int32, members []activity.Member, weight, quota int, auto bool) (Record, error) {
	if auto {
		// An automatic limit takes over from nothing, itself included.
		all, err := readRecords()
		if err != nil {
			return Record{}, err
		}
		if living, err := l.living(pid, members); err != nil {
			return Record{}, err
		} else if old, ok := l.automatic(all, living); ok {
			return Record{}, errLimited(old.ID)
		}
	}
	r, members, err := l.plan(session, command, pid, members, weight, quota)
	if err != nil {
		return Record{}, err
	}
	r.Auto = auto
	// Recorded first, so a crash from here on leaves something undo can find.
	if err := writePending(r, l.gone); err != nil {
		return Record{}, err
	}
	if r.Unit != "" {
		if err = l.service.apply(members, r.Targets[0]); err != nil {
			// Nothing of ours to roll back, and what looks like our value may
			// be one a person has set since the plan.
			if errors.As(err, &unwritten{}) {
				return Record{}, errors.Join(err, removeRecord(r.ID))
			}
			// What was set may now hold back someone who joined the service.
			if left, uerr := l.service.undo(l.boot(), r.BootID, r.Targets[0]); uerr == nil && len(left) == 0 {
				return Record{}, errors.Join(err, removeRecord(r.ID))
			}
		}
	} else {
		// From the next tick on, so that a start time tells who can have
		// inherited the value and who had it before.
		for activity.Ticks() == r.Ticks {
			time.Sleep(time.Millisecond)
		}
		var raised []Target
		raised, err = l.nice.raise(members)
		if err != nil && !slices.ContainsFunc(raised, Target.changed) {
			// Nothing was written, so no undo may act on what was planned.
			return Record{}, errors.Join(err, removeRecord(r.ID))
		}
		if err == nil {
			r.Targets = raised
		} else {
			// Threads born since the plan are known only from raised.
			r.Targets = append(raised, slices.DeleteFunc(r.Targets, func(t Target) bool {
				return slices.ContainsFunc(raised, func(o Target) bool { return o.Pid == t.Pid && o.Tid == t.Tid && o.Start == t.Start })
			})...)
		}
	}
	if err != nil {
		return Record{}, errors.Join(fmt.Errorf("%w; take back what was done: hobb limit --undo %s", err, r.ID), updateRecord(r))
	}
	r.State = RecordApplied
	return r, updateRecord(r)
}

func (l limiter) undoAlone(id string) ([]string, error) {
	all, err := readRecords()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(r Record) bool { return r.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("nothing is limited as %q; see `hobb limit --list`", id)
	}
	r := all[i]
	var left []string
	if r.Unit != "" {
		left, err = l.service.undo(l.boot(), r.BootID, r.Targets[0])
	} else {
		var rep UndoNiceReport
		nice := l.nice
		nice.since, nice.leaders = r.Ticks, r.Leaders
		rep, err = nice.undo(l.boot(), r.BootID, activity.Member{Pid: r.Pid, StartTicks: r.Start}, r.Targets)
		left = rep.Left
	}
	if err != nil {
		return left, err // the record stays, so undo can be tried again
	}
	if len(left) > 0 && r.State != RecordLeftover {
		r.State = RecordLeftover // said once more by --list, forgotten by the next undo
		return left, updateRecord(r)
	}
	return left, removeRecord(id)
}

// gone reports that nothing the record names exists any more. When in doubt it
// is not gone.
func (l limiter) gone(r Record) bool {
	if boot := l.boot(); boot != "" && r.BootID != "" && boot != r.BootID {
		return true
	}
	if r.Unit != "" {
		// Not the job's end: a runtime setting outlives a service's restart.
		_, err := l.service.show(r.Unit)
		return errors.Is(err, errNoService)
	}
	if l.nice.grouped != nil && len(r.Leaders) > 0 {
		if left, err := l.nice.grouped(r.Leaders); err != nil || len(left) > 0 {
			return false
		}
	}
	return !l.alive(activity.Member{Pid: r.Pid, StartTicks: r.Start}) &&
		!slices.ContainsFunc(r.Targets, func(t Target) bool { return l.alive(activity.Member{Pid: t.Pid, StartTicks: t.Start}) })
}

// parseSpan reads systemd's "1s 500ms".
func parseSpan(v string) (time.Duration, error) {
	return time.ParseDuration(strings.ReplaceAll(v, " ", ""))
}

func cgroup(pid int32) string {
	b, err := readFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
}

// readFile reads a small proc or state file without os.ReadFile's fstat and
// poller registration.
func readFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var out []byte
	var chunk [4096]byte
	for {
		n, err := unix.Read(fd, chunk[:])
		if n > 0 {
			out = append(out, chunk[:n]...)
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, &fs.PathError{Op: "read", Path: path, Err: err}
		}
		if n == 0 {
			return out, nil
		}
	}
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}
