package scope

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

const (
	askFirst = 50 * time.Millisecond
	askEvery = time.Second
)

// Caller names who asks: the session's id and its agent's kind. An agent that
// was started by another has the ids of both in its environment, so the nearest
// one decides which counts.
func (e Entrance) Caller(getenv func(string) string) (session, agent string) {
	above, kind, found := e.nearest(0)
	envs := []string{"HOBB_SESSION", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"}
	if kind == "codex" {
		envs = []string{"HOBB_SESSION", "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID"}
	}
	for _, name := range envs {
		if id := getenv(name); Valid(id) {
			return id, kind
		}
	}
	if found {
		return fmt.Sprintf("%s-%08d", kind, above), kind
	}
	return fmt.Sprintf("shell-%08d", os.Getppid()), ""
}

// nearest is the agent the process below runs under, 0 meaning this process.
func (e Entrance) nearest(below int32) (pid int32, kind string, ok bool) {
	pidToRead := below
	if pidToRead == 0 {
		pidToRead = int32(os.Getpid())
	}
	snap, err := e.snapshot(pidToRead)
	if err != nil {
		return 0, "", false
	}
	if below == 0 {
		below = snap.Self()
	}
	p, kind, ok := engine.AgentAncestor(snap, below)
	return p.Pid, kind, ok
}

// Start waits for r's turn and moves pid, the caller itself, into a scope of its
// own. waiting is told once, when the job cannot start at once. A *Refusal means
// the command must not run; after any other error it should run as it is.
func (e Entrance) Start(pid int32, r Request, waiting func(Budget)) (Job, error) {
	if !Valid(r.Session) {
		return Job{}, errors.New("a session id is 8 to 64 letters, digits and dashes")
	}
	// All ledger reads during this launch belong to the same boot.
	e.Boot = sync.OnceValue(e.Boot)
	group, err := e.Cgroup(pid)
	if err != nil {
		return Job{}, err
	}
	if l, err := e.peek(); err == nil {
		for _, g := range l.Grants {
			if !g.Enter && e.ownScope(g.Scope, g.ID, g.Session) && (group == g.Scope || strings.HasPrefix(group, g.Scope+"/")) {
				if r.Strict {
					if err := e.nestedLimits(g, r); err != nil {
						return Job{}, err
					}
				}
				j := e.job(g)
				j.Nested = true
				return j, nil
			}
		}
	}
	g, pl, err := e.prepare(pid, 0, newName(r.Session), group, r)
	if err != nil {
		return Job{}, err
	}
	if err := e.wait(&g, pl, r.Wait, waiting); err != nil {
		return Job{}, err
	}
	return e.land(g, pl)
}

// ownScope reports whether scope is a live hobb scope of this slice named after
// its grant and session. A ledger entry that only resembles one grants nothing.
func (e Entrance) ownScope(scope, id, session string) bool {
	if scope == "" || !path.IsAbs(scope) || scope != path.Clean(scope) || path.Base(scope) != id || path.Base(path.Dir(scope)) != e.Slice {
		return false
	}
	got, ok := Session(scope)
	return ok && got == session
}

// prepare checks what r asks for the process pid, in cgroup group, and makes it
// a grant to queue under id. below is the process whose agent counts, 0 for this one.
func (e Entrance) prepare(pid, below int32, id, group string, r Request) (Grant, place, error) {
	if err := e.free(group, pid, below); err != nil {
		return Grant{}, place{}, err
	}
	pl, err := e.place()
	if err != nil {
		return Grant{}, place{}, err
	}
	if most := min(pl.max, less(pl.total, keepFree(pl.total))); r.Memory > most {
		return Grant{}, place{}, &Refusal{fmt.Sprintf("%s can never fit here: one job can have %s at most", Size(r.Memory), Size(most))}
	}
	if r.CPUs > e.CPUs {
		return Grant{}, place{}, &Refusal{fmt.Sprintf("%d cpus can never fit here: this machine has %d", r.CPUs, e.CPUs)}
	}
	start, alive := e.Born(pid)
	if !alive {
		return Grant{}, place{}, fmt.Errorf("no process %d", pid)
	}
	g := Grant{ID: id, Session: r.Session, Agent: r.Agent, Label: r.Label, Sized: r.Memory > 0,
		CPUs: r.CPUs, Pid: pid, Start: start, Boot: e.Boot(), At: e.Now(), For: r.For}
	g.Memory, g.Cap = e.limits(r, pl.max)
	return g, pl, nil
}

func (e Entrance) limits(r Request, plMax uint64) (memory, cap uint64) {
	if r.Memory > 0 {
		memory = r.Memory
	} else {
		// A guess must never kill a job: it is held, but is not the cap.
		memory = min(e.MinRoom, plMax)
		if r.Strict && r.Max > 0 {
			memory = min(memory, r.Max)
		}
	}
	cap = memory
	if r.Memory == 0 {
		cap = ScopeMax(plMax)
	}
	if r.Max > 0 {
		cap = max(memory, min(r.Max, plMax))
	}
	return memory, cap
}

// land moves the process of a grant just given into its scope.
func (e Entrance) land(g Grant, pl place) (Job, error) {
	if err := e.move(pl, g.ID, g.Pid, uint64(min(g.CPUs*100, 10000)), g.Cap); err != nil {
		e.forget(g)
		return Job{}, err
	}
	return e.job(g), nil
}

func (e Entrance) job(g Grant) Job { return Job{Grant: g, dir: filepath.Join(e.CgroupRoot, g.Scope)} }

// nestedLimits rejects a nested run that asks for limits other than the ones
// its existing scope already holds. A nested run cannot change them.
func (e Entrance) nestedLimits(g Grant, r Request) error {
	wantCap := uint64(0)
	ok := r.CPUs == g.CPUs
	switch {
	case r.Memory == 0 && r.Max == 0:
		// No memory limit was asked for.
	default:
		plMax := uint64(math.MaxUint64)
		if pl, err := e.place(); err == nil {
			plMax = pl.max
		}
		_, wantCap = e.limits(r, plMax)
		if r.Memory == 0 {
			ok = ok && g.Cap == wantCap
		} else {
			ok = ok && r.Memory == g.Memory && g.Cap == wantCap
		}
	}
	if ok {
		return nil
	}
	return fmt.Errorf("nested job asks for memory %s, cap %s, %d cpus, but its scope has memory %s, cap %s, %d cpus: %w",
		Size(r.Memory), Size(wantCap), r.CPUs, Size(g.Memory), Size(g.Cap), g.CPUs, ErrLeft)
}

// free is nil for a process that may be moved. One in a service, or in a unit
// other than its agent's, belongs there: outside it would escape that unit's
// limits and outlive its stop.
func (e Entrance) free(group string, pid, below int32) error {
	if slices.Contains(strings.Split(group, "/"), e.Slice) {
		return nil
	}
	if agent, _, ok := e.nearest(below); ok {
		theirs, err := e.Cgroup(agent)
		if err != nil {
			return err
		}
		if theirs != group {
			return fmt.Errorf("it has a unit of its own, %s: %w", path.Base(group), ErrLeft)
		}
		return nil
	}
	if strings.HasSuffix(group, ".service") && !e.detached(group, pid) {
		return fmt.Errorf("it belongs to %s: %w", path.Base(group), ErrLeft)
	}
	return nil
}

// detached reports whether pid is an agent's although no agent is above it: a
// loop left in the background loses its parent, but keeps the session's id and
// stays in the group its agent is in.
func (e Entrance) detached(group string, pid int32) bool {
	if len(e.Sessions(pid)) == 0 {
		return false
	}
	snap, err := e.snapshot(0)
	return err == nil && slices.ContainsFunc(snap.Processes(), func(p model.ProcInfo) bool {
		theirs, err := e.Cgroup(p.Pid)
		return err == nil && theirs == group && engine.AgentKind(snap, p) != ""
	})
}

// wait queues g until it is granted, and fills in when it was and its scope.
func (e Entrance) wait(g *Grant, pl place, patience time.Duration, waiting func(Budget)) error {
	told, pause := false, askFirst
	for end := e.Now().Add(patience); ; {
		granted, err := e.ask(g, pl)
		late := !e.Now().Before(end)
		switch {
		case granted:
			return nil
		case errors.Is(err, errBusy) && late:
			// Others hold promises we could not read, so going ahead is no answer.
			e.forget(*g)
			return &Refusal{err.Error()}
		case err != nil && !errors.Is(err, errBusy):
			e.forget(*g)
			return err
		case late:
			e.forget(*g)
			b, _, _ := e.budgetAt(pl, 0, false)
			return &Refusal{fmt.Sprintf("no room for %s and %d cpus within %s; %s and %d cpus are free",
				Size(g.Memory), g.CPUs, patience, Size(b.Memory), b.Cores)}
		}
		if !told && err == nil && waiting != nil {
			told = true
			if b, _, err := e.budgetAt(pl, 0, false); err == nil {
				waiting(b)
			}
		}
		e.Sleep(min(pause, end.Sub(e.Now())))
		pause = min(2*pause, askEvery)
	}
}

// errTaken says that another process has the id.
var errTaken = errors.New("another process made this request")

// ask looks once, and takes the place when it is g's turn. A place that g's
// process was given before is that place, not a second one.
func (e Entrance) ask(g *Grant, pl place) (granted bool, err error) {
	err = e.locked(func(l *ledger) (bool, error) {
		for _, h := range l.Grants {
			if h.ID == g.ID && !h.by(*g) {
				return false, errTaken
			} else if h.ID == g.ID {
				granted, *g = true, h
				return false, nil
			}
		}
		if slices.ContainsFunc(l.Waiting, func(w Waiter) bool { return w.ID == g.ID && !w.by(*g) }) {
			return false, errTaken
		}
		r, err := e.room(*l, pl)
		if err != nil {
			return false, err
		}
		now := e.Now()
		at := slices.IndexFunc(l.Waiting, func(w Waiter) bool { return w.ID == g.ID })
		if at < 0 {
			at = len(l.Waiting)
			l.Waiting = append(l.Waiting, Waiter{Grant: *g})
		}
		l.Waiting[at].Seen = now
		held := map[string]int{}
		for _, h := range l.Grants {
			if !h.Enter {
				held[h.Session]++
			}
		}
		starts := next(l.Waiting, held, l.Served, r, now)
		if !slices.Contains(starts, g.ID) {
			return true, nil
		}
		me, order := l.Waiting[at], turn(held, l.Served)
		l.Waiting = slices.Delete(l.Waiting, at, at+1)
		for i := range l.Waiting {
			w := &l.Waiting[i]
			if slices.Contains(starts, w.ID) || order(*w, me) > 0 && !w.At.Before(me.At) {
				continue
			}
			if w.Passed++; w.PassedAt.IsZero() {
				w.PassedAt = now
			}
		}
		got := *g
		got.At, got.Scope = now, pl.scope(e.Slice, g.ID)
		l.Grants = append(l.Grants, got)
		if l.Served == nil {
			l.Served = map[string]time.Time{}
		}
		l.Served[g.Session] = now
		granted, *g = true, got
		return true, nil
	})
	return granted && err == nil, err
}

// by reports whether g and o are of the same process.
func (g Grant) by(o Grant) bool { return g.Pid == o.Pid && g.Start == o.Start && g.Boot == o.Boot }

// forget takes old off the ledger, granted or waiting. If it cannot, the entry
// ends with its process.
func (e Entrance) forget(old Grant) {
	_ = e.locked(func(l *ledger) (bool, error) {
		l.Grants = slices.DeleteFunc(l.Grants, func(g Grant) bool { return g.ID == old.ID && g.by(old) })
		l.Waiting = slices.DeleteFunc(l.Waiting, func(w Waiter) bool { return w.ID == old.ID && w.by(old) })
		return true, nil
	})
}

// Failed says that j's command failed or was stopped. What it left running keeps
// the memory it uses, but no longer the rest of the promise or the cores. After
// a command that ended well the promise stays: it may have left work behind on
// purpose.
func (e Entrance) Failed(j Job) {
	_ = e.locked(func(l *ledger) (bool, error) {
		at := slices.IndexFunc(l.Grants, func(g Grant) bool { return g.ID == j.ID && g.by(j.Grant) })
		if at < 0 {
			return false, nil
		}
		l.Grants[at].Failed = true
		return true, nil
	})
}

// Budget is what may be used now. It measures the CPU for look; 0 goes by what
// was granted alone.
func (e Entrance) Budget(look time.Duration) (Budget, error) {
	b, _, err := e.budget(look, false)
	return b, err
}

// BudgetWithCPU reads the granted jobs' CPU time without waiting.
func (e Entrance) BudgetWithCPU() (Budget, time.Duration, error) {
	return e.budget(0, true)
}

func (e Entrance) budget(look time.Duration, readCPU bool) (Budget, time.Duration, error) {
	pl, err := e.place()
	if errors.Is(err, ErrNoManager) {
		pl, err = e.placeAt(usualRoot()) // in a sandbox; looking needs no more
	}
	if err != nil {
		return Budget{}, 0, err
	}
	return e.budgetAt(pl, look, readCPU)
}

// A queued launch already knows its slice. Read current usage and the
// ledger again without asking systemd to resolve the same manager root.
func (e Entrance) budgetAt(pl place, look time.Duration, readCPU bool) (Budget, time.Duration, error) {
	l, err := e.peek()
	if err != nil {
		return Budget{}, 0, err
	}
	r, err := e.room(l, pl)
	if err != nil {
		return Budget{}, 0, err
	}
	b := Budget{Memory: r.Memory, Total: pl.total, Cores: r.CPUs, CPUs: e.CPUs, Holding: []Use{}, Waiting: []Use{}}
	if look > 0 {
		if others, ok := e.otherCores(l, pl, look); ok {
			b.Cores = max(0, b.Cores-int(math.Round(others)))
		}
	}
	managed, held := uint64(0), map[string]int{}
	for _, g := range l.Grants {
		used := e.used(g)
		managed += used
		if !g.Enter {
			held[g.Session]++
			b.Holding = append(b.Holding, use(g, used))
		}
	}
	if n, err := sliceUse(pl.dir); err == nil {
		b.Unreserved = less(n, managed)
	}
	slices.SortFunc(l.Waiting, turn(held, l.Served))
	for _, w := range l.Waiting {
		b.Waiting = append(b.Waiting, use(w.Grant, 0))
	}
	var cpu time.Duration
	if readCPU {
		cpu = e.cpuUsed(l)
	}
	return b, cpu, nil
}

// Used is the memory the job's scope holds, without what the kernel can drop.
func (j Job) Used() (uint64, error) {
	if j.dir == "" {
		return 0, ErrLeft
	}
	return sliceUse(j.dir)
}

// Killed is how many of the job's processes the kernel killed for memory.
func (j Job) Killed() uint64 {
	if j.dir == "" {
		return 0
	}
	f, err := os.Open(filepath.Join(j.dir, "memory.events"))
	if err != nil {
		return 0
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		if v, ok := strings.CutPrefix(s.Text(), "oom_kill "); ok {
			n, _ := strconv.ParseUint(v, 10, 64)
			return n
		}
	}
	return 0
}

// cpuUsed is the CPU time of all jobs that were granted cores.
func (e Entrance) cpuUsed(l ledger) time.Duration {
	var all time.Duration
	for _, g := range l.Grants {
		if g.CPUs == 0 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.CgroupRoot, g.Scope, "cpu.stat"))
		if err != nil {
			continue
		}
		first, _, _ := strings.Cut(string(b), "\n")
		if n, err := strconv.ParseInt(strings.TrimPrefix(first, "usage_usec "), 10, 64); err == nil {
			all += time.Duration(n) * time.Microsecond
		}
	}
	return all
}

// lookSample stores only counters, never a budget or a ledger. Each budget
// reads the ledger again before it can use a sample.
type lookSample struct {
	key       string
	at        time.Time
	idle, all uint64
	granted   []time.Duration
}

var recentLook struct {
	sync.Mutex
	history []lookSample
}

const (
	// The range of ages at which an earlier sample is worth comparing with.
	sampleMin = 300 * time.Millisecond
	sampleMax = 500 * time.Millisecond
	// The least time between two kept samples. It is at most half the range
	// above, so frequent calls always leave one inside it, and it bounds the
	// history to six samples.
	sampleGap = 100 * time.Millisecond
)

// remember is the history, oldest first, after a look. It drops samples that
// are too old or were taken under other grants, and skips current when it is
// too close to the newest kept, so quick calls do not push out older ones.
func remember(history []lookSample, current lookSample) []lookSample {
	if n := len(history); n > 0 {
		newest := history[n-1]
		// Concurrent callers can finish out of order.
		if !current.at.After(newest.at) {
			return history
		}
		if newest.key != current.key {
			return []lookSample{current}
		}
	}
	history = slices.DeleteFunc(history, func(s lookSample) bool { return current.at.Sub(s.at) > sampleMax })
	if n := len(history); n > 0 && current.at.Sub(history[n-1].at) < sampleGap {
		return history
	}
	return append(history, current)
}

// recentCores compares current with the newest sample it can be compared with.
func recentCores(history []lookSample, current lookSample) (float64, bool) {
	for _, previous := range slices.Backward(history) {
		if others, ok := sampledCores(previous, current); ok {
			return others, true
		}
	}
	return 0, false
}

func (e Entrance) lookSample(l ledger, pl place) (lookSample, error) {
	key, err := json.Marshal(struct {
		Root, CgroupRoot, Slice string
		Grants                  []Grant
	}{pl.root, e.CgroupRoot, e.Slice, l.Grants})
	if err != nil {
		return lookSample{}, err
	}
	idle, all, err := cpuTicks()
	if err != nil {
		return lookSample{}, err
	}
	var granted []time.Duration
	for _, g := range l.Grants {
		if g.CPUs == 0 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.CgroupRoot, g.Scope, "cpu.stat"))
		if err != nil {
			return lookSample{}, err
		}
		first, _, _ := strings.Cut(string(b), "\n")
		value, ok := strings.CutPrefix(first, "usage_usec ")
		n, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil || n < 0 {
			return lookSample{}, errors.New("invalid granted CPU counter")
		}
		granted = append(granted, time.Duration(n)*time.Microsecond)
	}
	return lookSample{string(key), time.Now(), idle, all, granted}, nil
}

func (e Entrance) otherCores(l ledger, pl place, look time.Duration) (float64, bool) {
	if look == Look {
		current, err := e.lookSample(l, pl)
		if err == nil {
			recentLook.Lock()
			others, ok := recentCores(recentLook.history, current)
			recentLook.history = remember(recentLook.history, current)
			recentLook.Unlock()
			if ok {
				return others, true
			}
		} else {
			recentLook.Lock()
			recentLook.history = nil
			recentLook.Unlock()
		}
	}
	before := e.cpuUsed(l)
	busy, err := busyCores(look)
	after := e.cpuUsed(l)
	if look == Look && err == nil {
		if sample, sampleErr := e.lookSample(l, pl); sampleErr == nil {
			recentLook.Lock()
			recentLook.history = remember(recentLook.history, sample)
			recentLook.Unlock()
		}
	}
	if err != nil {
		return 0, false
	}
	return max(0, busy-(after-before).Seconds()/look.Seconds()), true
}

// sampledCores is how many cores work outside the grants kept busy between two
// samples. It refuses samples that cannot be compared.
func sampledCores(previous, current lookSample) (float64, bool) {
	// A shorter interval is noisy and a longer one is out of date.
	elapsed := current.at.Sub(previous.at)
	if previous.key != current.key || elapsed < sampleMin || elapsed > sampleMax ||
		current.all <= previous.all || current.idle < previous.idle ||
		current.idle-previous.idle > current.all-previous.all {
		return 0, false
	}
	delta, ok := grantDelta(previous.granted, current.granted)
	if !ok {
		return 0, false
	}
	busy := float64(runtime.NumCPU()) * (1 - float64(current.idle-previous.idle)/float64(current.all-previous.all))
	return max(0, busy-delta.Seconds()/elapsed.Seconds()), true
}

func grantDelta(before, after []time.Duration) (time.Duration, bool) {
	if len(before) != len(after) {
		return 0, false
	}
	var delta time.Duration
	for i := range before {
		if after[i] < before[i] {
			return 0, false
		}
		delta += after[i] - before[i]
	}
	return delta, true
}

// busyCores is how many cores worked, on average, over look.
func busyCores(look time.Duration) (float64, error) {
	idle0, all0, err := cpuTicks()
	if err != nil {
		return 0, err
	}
	time.Sleep(look)
	idle1, all1, err := cpuTicks()
	if err != nil {
		return 0, err
	}
	if all1 <= all0 || idle1 < idle0 {
		return 0, errors.New("the CPU counters stood still")
	}
	return float64(runtime.NumCPU()) * (1 - float64(idle1-idle0)/float64(all1-all0)), nil
}

func cpuTicks() (idle, all uint64, err error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return 0, 0, errors.New("/proc/stat has no cpu line")
	}
	// user nice system idle iowait irq softirq steal; guest time is in user.
	for i, v := range f[1:9] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, 0, err
		}
		all += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return idle, all, nil
}
