package govern

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"golang.org/x/sys/unix"
)

const (
	niceTarget    = 15
	niceMaxPasses = 10
)

type niceKey struct {
	pid   int32
	tid   int32
	start uint64
}

// UndoNiceReport summarises what undoNice restored, skipped, or found still live.
type UndoNiceReport struct {
	Restored []Target
	Left     []string
	Complete bool
}

// niceSys abstracts /proc and priority syscalls so recycled PIDs, non-settling
// thread births, and mid-flight changes can be tested deterministically.
type niceSys struct {
	procRoot string
	getNice  func(tid int32) (int, error)
	setNice  func(tid int32, nice int) error
	procBorn func(pid int32) (uint64, bool)
	taskTids func(pid int32) ([]int32, error)
	taskBorn func(pid, tid int32) (uint64, bool)
	below    func(roots []activity.Member) ([]activity.Member, error)
	parent   func(pid int32) int32
	// grouped lists the processes in the groups and sessions of leaders.
	grouped func(leaders []activity.Member) ([]activity.Member, error)
	// exited reports a thread known to have run its last, which still answers
	// for its priority until it is reaped.
	exited func(pid, tid int32) bool

	// since and leaders are of the record being undone: only a process born
	// since then can have inherited the value.
	since   uint64
	leaders []activity.Member
}

func realNiceSys() niceSys {
	s := niceSys{
		procRoot: "/proc",
		getNice:  rawGetNice,
		setNice:  rawSetNice,
		below:    activity.Below,
		parent:   activity.Parent,
		grouped:  activity.Grouped,
	}
	s.procBorn = func(pid int32) (uint64, bool) {
		return readBorn(filepath.Join(s.procRoot, strconv.Itoa(int(pid)), "stat"))
	}
	s.taskTids = func(pid int32) ([]int32, error) {
		return listTids(filepath.Join(s.procRoot, strconv.Itoa(int(pid)), "task"))
	}
	s.taskBorn = func(pid, tid int32) (uint64, bool) {
		return readBorn(filepath.Join(s.procRoot, strconv.Itoa(int(pid)), "task", strconv.Itoa(int(tid)), "stat"))
	}
	s.exited = func(pid, tid int32) bool {
		b, err := os.ReadFile(filepath.Join(s.procRoot, strconv.Itoa(int(pid)), "task", strconv.Itoa(int(tid)), "stat"))
		end := bytes.LastIndexByte(b, ')')
		if err != nil || end < 0 {
			return false
		}
		f := strings.Fields(string(b[end+1:]))
		return len(f) > 0 && (f[0] == "Z" || f[0] == "X")
	}
	return s
}

// rawGetNice calls Linux's raw getpriority syscall, which returns 20 - nice
// (range 1..40) so negative nice values never collide with errno returns.
func rawGetNice(tid int32) (int, error) {
	r0, _, e1 := unix.Syscall(unix.SYS_GETPRIORITY, uintptr(unix.PRIO_PROCESS), uintptr(tid), 0)
	if e1 != 0 {
		return 0, e1
	}
	return 20 - int(r0), nil
}

func rawSetNice(tid int32, nice int) error {
	return unix.Setpriority(unix.PRIO_PROCESS, int(tid), nice)
}

// readBorn extracts field 22 (starttime in clock ticks) from a /proc stat file.
func readBorn(path string) (uint64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return 0, false
	}
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return 0, false
	}
	born, err := strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return born, true
}

func listTids(taskDir string) ([]int32, error) {
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return nil, nil
		}
		return nil, err
	}
	tids := make([]int32, 0, len(entries))
	for _, e := range entries {
		v, err := strconv.ParseInt(e.Name(), 10, 32)
		if err != nil {
			continue
		}
		tids = append(tids, int32(v))
	}
	slices.Sort(tids)
	return tids, nil
}

func goneErr(err error) bool {
	return errors.Is(err, syscall.ESRCH) || errors.Is(err, fs.ErrNotExist)
}

// lower lists the threads at or below the target, with the values they have now.
func (s niceSys) lower(members []activity.Member) ([]Target, error) {
	out := []Target{}
	for _, m := range members {
		if born, ok := s.procBorn(m.Pid); !ok || born != m.StartTicks {
			continue
		}
		tids, err := s.taskTids(m.Pid)
		if err != nil {
			return nil, err
		}
		for _, tid := range tids {
			cur, err := s.getNice(tid)
			if goneErr(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("getpriority tid %d: %w", tid, err)
			}
			if cur <= niceTarget {
				out = append(out, target(m, tid, cur))
			}
		}
	}
	return out, nil
}

func hasKey(m map[niceKey]int, k niceKey) bool { _, ok := m[k]; return ok }

func target(m activity.Member, tid int32, before int) Target {
	return Target{Pid: m.Pid, Tid: tid, Start: m.StartTicks, Before: strconv.Itoa(before), Set: strconv.Itoa(niceTarget)}
}

// raiseNice raises the nice value to 15 for every thread of the given processes,
// never lowering a nice value that is already >= 15. It touches only members
// (never walking down into sessions started below) and repeats until a pass
// finds no new thread, up to 10 passes.
func raiseNice(members []activity.Member) ([]Target, error) {
	return realNiceSys().raise(members)
}

func (s niceSys) raise(members []activity.Member) (targets []Target, err error) {
	seen := map[niceKey]bool{}
	// unsure is set by a priority we wrote and could neither confirm nor take
	// back; it is listed with the targets so that undo can find it.
	var unsure error
	defer func() { err = errors.Join(err, unsure) }()
	// slow are the threads that had our value before we wrote it anywhere. Any
	// other that has it was started meanwhile and inherited it; before is what
	// its process had.
	slow, before := map[niceKey]bool{}, map[niceKey]int{}
	for _, m := range members {
		tids, err := s.taskTids(m.Pid)
		if err != nil {
			return nil, err
		}
		for _, tid := range tids {
			if n, err := s.getNice(tid); err == nil && n == niceTarget {
				slow[niceKey{pid: m.Pid, tid: tid, start: m.StartTicks}] = true
			}
		}
	}

	for range niceMaxPasses {
		changedInPass := false
		for _, m := range members {
			if born, ok := s.procBorn(m.Pid); !ok || born != m.StartTicks {
				continue
			}
			tids, err := s.taskTids(m.Pid)
			if err != nil {
				return targets, err
			}
			for _, tid := range tids {
				tBorn, ok := s.taskBorn(m.Pid, tid)
				if !ok {
					continue
				}
				key := niceKey{pid: m.Pid, tid: tid, start: m.StartTicks}
				if seen[key] {
					continue
				}
				if born, ok := s.procBorn(m.Pid); !ok || born != m.StartTicks {
					break
				}
				cur, err := s.getNice(tid)
				if err != nil {
					if goneErr(err) {
						continue
					}
					return targets, fmt.Errorf("getpriority tid %d: %w", tid, err)
				}
				if cur >= niceTarget {
					seen[key] = true
					if cur == niceTarget {
						if was, ok := before[niceKey{pid: m.Pid, start: m.StartTicks}]; ok && !slow[key] {
							cur = was
						}
						targets = append(targets, target(m, tid, cur))
					}
					continue
				}
				// Re-check process and thread identity right before setpriority.
				if born, ok := s.procBorn(m.Pid); !ok || born != m.StartTicks {
					break
				}
				if tb, ok := s.taskBorn(m.Pid, tid); !ok || tb != tBorn {
					continue
				}
				if err := s.setNice(tid, niceTarget); err != nil {
					if goneErr(err) {
						continue
					}
					return targets, fmt.Errorf("setpriority tid %d: %w", tid, err)
				}
				changedInPass = true
				// Re-check identity right after setpriority; restore cur if recycled.
				pBornAfter, pOK := s.procBorn(m.Pid)
				tBornAfter, tOK := s.taskBorn(m.Pid, tid)
				if !pOK || pBornAfter != m.StartTicks || !tOK || tBornAfter != tBorn {
					// It exited, its PID was recycled mid-call or it cannot be read; if
					// a live thread now occupies tid, put its previous nice value back.
					if err := s.setNice(tid, cur); err != nil && !goneErr(err) {
						t := target(m, tid, cur)
						if pOK {
							t.Start = pBornAfter
						}
						targets = append(targets, t)
						seen[key] = true
						unsure = fmt.Errorf("could not tell whose tid %d was slowed, nor restore it: %w", tid, err)
					}
					if !pOK || pBornAfter != m.StartTicks {
						break
					}
					continue
				}
				seen[key] = true
				if k := (niceKey{pid: m.Pid, start: m.StartTicks}); tid == m.Pid || !hasKey(before, k) {
					before[k] = cur
				}
				targets = append(targets, target(m, tid, cur))
			}
		}
		if !changedInPass {
			return targets, nil
		}
	}
	return targets, fmt.Errorf("threads did not settle after %d passes", niceMaxPasses)
}

// tree is everything below roots, and below what is left of the groups they led.
func (s niceSys) tree(roots []activity.Member) ([]activity.Member, error) {
	if s.grouped != nil && len(s.leaders) > 0 {
		more, err := s.grouped(s.leaders)
		if err != nil {
			return nil, err
		}
		roots = append(slices.Clone(roots), more...)
	}
	return s.below(roots)
}

// undoNice restores threads from targets (and any later children of those
// processes that inherited hobb's nice value) only when they still hold
// the value hobb set. Anything changed to another value is left alone and
// reported in Left.
func undoNice(bootID string, root activity.Member, targets []Target) (UndoNiceReport, error) {
	return realNiceSys().undo(readBootID(), bootID, root, targets)
}

func (s niceSys) undo(currentBoot, recordBoot string, root activity.Member, targets []Target) (UndoNiceReport, error) {
	if recordBoot != "" && currentBoot != "" && recordBoot != currentBoot {
		return UndoNiceReport{Complete: true}, nil
	}

	type procSpec struct {
		member activity.Member
		before int
		set    int
	}
	var roots []activity.Member
	rootSeen := map[niceKey]bool{}
	procDefaults := map[int32]procSpec{}

	if root.Pid != 0 {
		k := niceKey{pid: root.Pid, start: root.StartTicks}
		rootSeen[k] = true
		roots = append(roots, root)
	}

	type threadGoal struct {
		pid      int32
		tid      int32
		start    uint64
		before   int
		set      int
		explicit bool
	}
	var goals []threadGoal
	goalSeen := map[niceKey]bool{}

	defaultBefore := 0
	defaultSet := niceTarget
	haveDefault := false

	for _, t := range targets {
		if t.Pid == 0 {
			continue
		}
		tid := t.Tid
		if tid == 0 {
			tid = t.Pid
		}
		before, err1 := strconv.Atoi(t.Before)
		set, err2 := strconv.Atoi(t.Set)
		if err1 != nil || err2 != nil {
			continue
		}
		if !haveDefault && before != set {
			defaultBefore, defaultSet, haveDefault = before, set, true
		}
		rk := niceKey{pid: t.Pid, start: t.Start}
		if !rootSeen[rk] {
			rootSeen[rk] = true
			roots = append(roots, activity.Member{Pid: t.Pid, StartTicks: t.Start})
		}
		if _, exists := procDefaults[t.Pid]; !exists || tid == t.Pid {
			procDefaults[t.Pid] = procSpec{
				member: activity.Member{Pid: t.Pid, StartTicks: t.Start},
				before: before,
				set:    set,
			}
		}
		gk := niceKey{pid: t.Pid, tid: tid, start: t.Start}
		if !goalSeen[gk] {
			goalSeen[gk] = true
			goals = append(goals, threadGoal{
				pid:      t.Pid,
				tid:      tid,
				start:    t.Start,
				before:   before,
				set:      set,
				explicit: true,
			})
		}
	}

	if len(roots) == 0 {
		return UndoNiceReport{Complete: true}, nil
	}
	if !haveDefault {
		// Pending record crashed before targets were populated: any live root or
		// descendant holding niceTarget is restored to 0.
		defaultBefore, defaultSet = 0, niceTarget
	}

	// inherits says what a process nobody recorded had before: what the nearest
	// recorded process above it had, since that is what it would have inherited.
	inherits := func(m activity.Member) (before, set int, ok bool) {
		if spec, known := procDefaults[m.Pid]; known && spec.member.StartTicks == m.StartTicks {
			return spec.before, spec.set, true
		}
		if m.StartTicks <= s.since {
			return 0, 0, false // it had its value before the limit
		}
		if s.parent != nil {
			for pid, n := s.parent(m.Pid), 0; pid > 1 && n < 64; pid, n = s.parent(pid), n+1 {
				if spec, known := procDefaults[pid]; known {
					return spec.before, spec.set, true
				}
				if born, ok := s.procBorn(pid); ok && born <= s.since {
					return 0, 0, false // below something the limit left out, as an inner session
				}
			}
		}
		return defaultBefore, defaultSet, true
	}

	liveTree, err := s.tree(roots)
	if err != nil {
		return UndoNiceReport{}, err
	}
	slices.SortFunc(liveTree, func(a, b activity.Member) int {
		if a.Pid != b.Pid {
			return int(a.Pid - b.Pid)
		}
		if a.StartTicks < b.StartTicks {
			return -1
		}
		if a.StartTicks > b.StartTicks {
			return 1
		}
		return 0
	})

	for _, m := range liveTree {
		before, set, ok := inherits(m)
		if !ok {
			continue
		}
		tids, err := s.taskTids(m.Pid)
		if err != nil {
			return UndoNiceReport{}, err
		}
		for _, tid := range tids {
			gk := niceKey{pid: m.Pid, tid: tid, start: m.StartTicks}
			if goalSeen[gk] {
				continue
			}
			goalSeen[gk] = true
			goals = append(goals, threadGoal{
				pid:      m.Pid,
				tid:      tid,
				start:    m.StartTicks,
				before:   before,
				set:      set,
				explicit: false,
			})
		}
	}

	var rep UndoNiceReport
	anyMismatch := false

	// unsure is set by a thread that may still hold our value and cannot be told
	// apart; the error keeps the record.
	var unsure error
	held := func(tid int32) {
		unsure = fmt.Errorf("tid %d may still be slowed and cannot be identified; undo again", tid)
	}

	// Repeat passes in case a live descendant forks a child while we undo.
	settled := false
	for range niceMaxPasses {
		changedInPass := false
		for i := range goals {
			g := goals[i]
			born, pOK := s.procBorn(g.pid)
			if pOK && born != g.start {
				continue
			}
			tBorn, tOK := s.taskBorn(g.pid, g.tid)
			if !pOK || !tOK {
				// Gone, unless the thread still answers with our value.
				ended := s.exited != nil && s.exited(g.pid, g.tid)
				if cur, err := s.getNice(g.tid); !ended && !goneErr(err) && g.before != g.set && (err != nil || cur == g.set) {
					held(g.tid)
				}
				continue
			}
			cur, err := s.getNice(g.tid)
			if err != nil {
				if goneErr(err) {
					continue
				}
				return rep, fmt.Errorf("getpriority tid %d: %w", g.tid, err)
			}
			if cur != g.set {
				// A process we never touched, such as an inner session's, is no news.
				if g.explicit && cur != g.before {
					msg := fmt.Sprintf("pid %d (tid %d) has nice %d, not %d; left alone", g.pid, g.tid, cur, g.set)
					if !slices.Contains(rep.Left, msg) {
						rep.Left = append(rep.Left, msg)
					}
					anyMismatch = true
				}
				continue
			}
			if g.before == g.set {
				continue
			}
			// Re-check identity right before restoring.
			born, pOK = s.procBorn(g.pid)
			if pOK && born != g.start {
				continue
			}
			if tb, ok := s.taskBorn(g.pid, g.tid); !pOK || !ok {
				held(g.tid)
				continue
			} else if tb != tBorn {
				continue
			}
			if err := s.setNice(g.tid, g.before); err != nil {
				if goneErr(err) {
					continue
				}
				// Without privilege nice cannot be lowered; the error keeps the record.
				return rep, fmt.Errorf("setpriority tid %d: %w", g.tid, err)
			}
			changedInPass = true
			// Re-check identity right after restoring; if recycled, put g.set back.
			pBornAfter, pOK := s.procBorn(g.pid)
			tBornAfter, tOK := s.taskBorn(g.pid, g.tid)
			if !pOK || pBornAfter != g.start || !tOK || tBornAfter != tBorn {
				// Put back on a thread that cannot be read, it is still ours to undo.
				if err := s.setNice(g.tid, g.set); err == nil && (!pOK || !tOK) {
					held(g.tid)
				}
				continue
			}
			rep.Restored = append(rep.Restored, Target{
				Pid:    g.pid,
				Tid:    g.tid,
				Start:  g.start,
				Before: strconv.Itoa(g.before),
				Set:    strconv.Itoa(g.set),
			})
		}

		// Check if any new live descendants or threads appeared during this pass.
		moreTree, err := s.tree(roots)
		if err != nil {
			return rep, err
		}
		addedGoal := false
		for _, m := range moreTree {
			before, set, ok := inherits(m)
			if !ok {
				continue
			}
			tids, err := s.taskTids(m.Pid)
			if err != nil {
				return rep, err
			}
			for _, tid := range tids {
				gk := niceKey{pid: m.Pid, tid: tid, start: m.StartTicks}
				if goalSeen[gk] {
					continue
				}
				goalSeen[gk] = true
				addedGoal = true
				goals = append(goals, threadGoal{
					pid:      m.Pid,
					tid:      tid,
					start:    m.StartTicks,
					before:   before,
					set:      set,
					explicit: false,
				})
			}
		}
		if !changedInPass && !addedGoal {
			settled = true
			break
		}
	}
	if !settled {
		return rep, fmt.Errorf("processes did not settle after %d passes; undo again", niceMaxPasses)
	}

	if unsure != nil {
		return rep, unsure
	}

	rep.Complete = !anyMismatch
	return rep, nil
}

// mayLowerNice says whether this process can set a nice value down to nice.
// Raising needs no right, so without this check a limit could be for good.
func mayLowerNice(nice int) bool {
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NICE, &lim) == nil && lim.Cur <= 40 && nice >= 20-int(lim.Cur) || lim.Cur > 40 {
		return true
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	return unix.Capget(&hdr, &caps[0]) == nil && caps[0].Effective&(1<<unix.CAP_SYS_NICE) != 0
}
