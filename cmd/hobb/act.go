package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/act"
	"github.com/Erioluwa-dev/hobb/internal/actionlog"
	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/label"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/notice"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

const actionsMax = 1 << 20 // bytes of actions.jsonl before it is set aside

// action is one thing hobb did by itself. Text must not hold command
// lines, prompts or environment values.
type action = actionlog.Action

// sight is what one round of watch saw.
type sight struct {
	report activity.Report
	advice govern.Advice
	// readings are the machine's health, read whether or not ok.
	readings []health.Reading
	ok       bool // the report and the advice were read
}

// duty is one kind of thing done unasked.
type duty interface{ round(*actor, sight) }

// actor is what the duties share: saying what was done. In a dry run nothing
// is written or posted, and each duty must change nothing.
type actor struct {
	out, errs io.Writer
	log       string
	post      func(notice.Note) error
	now       func() time.Time
	dry       bool
	duties    []duty
	release   func()
	said      map[string]string
}

func (a *actor) round(s sight) {
	for _, d := range a.duties {
		d.round(a, s)
	}
}

// fail says once, until it changes, that what failed; nil forgets it.
func (a *actor) fail(what string, err error) {
	if err == nil {
		delete(a.said, what)
		return
	}
	if a.said == nil {
		a.said = map[string]string{}
	}
	if a.said[what] != err.Error() {
		a.said[what] = err.Error()
		fmt.Fprintf(a.errs, "warning: %s: %v\n", what, err)
	}
}

// record prints an act and keeps it for hobb actions.
func (a *actor) record(kind, session, text string) {
	line, err := json.Marshal(action{Time: a.now(), Type: "action", Action: kind, Session: session, Text: text})
	if err != nil {
		a.fail("act not recorded", err)
		return
	}
	_, err = fmt.Fprintf(a.out, "%s\n", line)
	a.fail("act not printed", err)
	if a.dry {
		return
	}
	if st, err := os.Stat(a.log); err == nil && st.Size()+int64(len(line))+1 > actionsMax {
		a.fail("actions log not rotated", os.Rename(a.log, a.log+".1"))
	}
	a.fail("act not kept", home.Append(a.log, line))
}

// tell leaves a notice for the session.
func (a *actor) tell(session, text string) { a.tellOnce(session, "", text) }

// tellOnce is tell for a matter that key names, so that it is told once.
func (a *actor) tellOnce(session, key, text string) {
	if !a.dry && session != "" {
		a.fail("session not told", a.post(notice.Note{Session: session, Key: key, Text: text}))
	}
}

// cpuDuty makes the job that keeps the CPU short yield, and takes that off
// again. internal/act decides when.
type cpuDuty struct {
	// again looks at everything anew: the watch loop's own look may hold
	// details from up to a minute ago.
	again   func() (activity.Report, error)
	machine *act.Machine
	state   string // file that keeps what must outlive a restart
	saved   []byte
	list    func() ([]govern.Record, error)
	apply   func(activity.Session, activity.Job, uint64) (govern.Record, error)
	undo    func(string) ([]string, error)
	// own says a job is hobb's to leave alone: it or its service is in it.
	own func([]activity.Member) bool
	// A dry run remembers what it would have done.
	pretend map[string]govern.Record
	lifted  map[string]bool
}

func newCPUDuty(state string) *cpuDuty {
	var s act.State
	// An unreadable history starts over; act.New takes the zero value.
	if err := loadJSON(state, &s); err != nil {
		s = act.State{}
	}
	saved, _ := json.Marshal(s) // cannot fail for a State
	return &cpuDuty{machine: act.New(s), state: state, saved: saved,
		again: func() (activity.Report, error) { return activity.Take(0, 3*time.Hour, func(string) {}) },
		list:  govern.ListAuto, apply: govern.ApplyAuto, undo: govern.UndoAuto,
		own:     func([]activity.Member) bool { return false },
		pretend: map[string]govern.Record{}, lifted: map[string]bool{}}
}

type target struct {
	session activity.Session
	job     activity.Job
}

func (d *cpuDuty) round(a *actor, s sight) {
	look := act.Look{Now: a.now(), OK: s.ok, Short: slices.Contains(s.advice.Short, "cpu")}
	var records []govern.Record
	if look.OK {
		var err error
		records, err = d.list()
		a.fail("limits not read", err)
		// Without them every limit of ours would look like a person took it off.
		look.OK = err == nil
	}
	if a.dry {
		records = slices.DeleteFunc(records, func(r govern.Record) bool { return d.lifted[r.ID] })
		for _, r := range d.pretend {
			records = append(records, r)
		}
	}
	starts := map[int32]uint64{}
	members := map[int32][]activity.Member{}
	for _, u := range s.report.Uses {
		starts[u.Pid] = u.StartTicks
		if u.Job != 0 {
			members[u.Job] = append(members[u.Job], u.Member)
		}
	}
	held := map[act.Job]govern.Record{}
	for _, r := range records {
		if r.State == govern.RecordLeftover {
			continue
		}
		j := act.Job{Session: r.Session, Pid: r.Pid, Start: r.Start}
		held[j] = r
		start, running := starts[r.Pid]
		look.Limits = append(look.Limits, act.Limit{ID: r.ID, Job: j,
			Pending: r.State == govern.RecordPending, Ended: !running || start != r.Start})
	}
	targets := d.culprits(s, starts, members)
	for j := range targets {
		look.Culprits = append(look.Culprits, j)
	}
	slices.SortFunc(look.Culprits, func(x, y act.Job) int { return int(x.Pid - y.Pid) })

	decision := d.machine.Next(look)
	for _, u := range decision.Undo {
		d.lift(a, u, held[u.Job])
	}
	for _, j := range decision.Limit {
		d.limit(a, j, targets[j])
	}
	d.save(a)
}

// culprits are the jobs the advice would limit, less those never limited
// unasked: an agent itself, hobb, work of no known session, and work that
// only a command line ties to one.
func (d *cpuDuty) culprits(s sight, starts map[int32]uint64, members map[int32][]activity.Member) map[act.Job]target {
	agents := map[int32]bool{}
	for _, se := range s.report.Sessions {
		agents[se.Pid] = true
	}
	out := map[act.Job]target{}
	for _, i := range s.advice.Items {
		if i.Resource != "cpu" || i.Session == "" || !strings.HasPrefix(i.Command, "hobb limit ") {
			continue
		}
		m := members[i.Pid]
		if len(m) == 0 || agents[i.Pid] || d.own(m) ||
			slices.ContainsFunc(m, func(m activity.Member) bool { return agents[m.Pid] }) {
			continue
		}
		for _, se := range s.report.Sessions {
			for _, j := range se.Jobs {
				if se.ID == i.Session && j.Pid == i.Pid && j.Proven {
					out[act.Job{Session: se.ID, Pid: j.Pid, Start: starts[j.Pid]}] = target{se, j}
				}
			}
		}
	}
	return out
}

// confirmed finds j in a fresh report, unless it now is or holds an agent.
func confirmed(rep activity.Report, j act.Job) (target, bool) {
	same := false
	for _, u := range rep.Uses {
		if u.Pid == j.Pid && u.StartTicks == j.Start {
			same = true
		}
		if u.Pid != j.Pid && u.Job != j.Pid {
			continue
		}
		if slices.ContainsFunc(rep.Sessions, func(se activity.Session) bool { return se.Pid == u.Pid }) {
			return target{}, false
		}
	}
	for _, se := range rep.Sessions {
		for _, job := range se.Jobs {
			if same && se.ID == j.Session && job.Pid == j.Pid && job.Proven {
				return target{se, job}, true
			}
		}
	}
	return target{}, false
}

func (d *cpuDuty) limit(a *actor, j act.Job, t target) {
	name := fmt.Sprintf("job %d (%s)", j.Pid, label.From(t.job.Command))
	if a.dry {
		d.pretend[fmt.Sprintf("job-%d", j.Pid)] = govern.Record{ID: fmt.Sprintf("job-%d", j.Pid), State: govern.RecordApplied,
			Session: j.Session, Pid: j.Pid, Start: j.Start, Label: label.From(t.job.Command), Auto: true}
		d.machine.Limited(j, a.now())
		a.record("limit", j.Session, "would limit "+name+": it has kept the CPU short for 5 minutes")
		return
	}
	since := activity.Ticks()
	rep, err := d.again()
	if err != nil {
		d.machine.Refused(j)
		a.fail("could not limit "+name, err)
		return
	}
	t, ok := confirmed(rep, j)
	if !ok {
		d.machine.Refused(j) // so that it does not hold up another job
		return
	}
	switch _, err := d.apply(t.session, t.job, since); {
	case errors.Is(err, govern.ErrNotAutomatic):
		d.machine.Leave(j, a.now())
	case err != nil:
		d.machine.Refused(j)
		a.fail("could not limit "+name, err)
	default:
		a.fail("could not limit "+name, nil)
		d.machine.Limited(j, a.now())
		text := "hobb made " + name + " yield the CPU: it runs at full speed when the machine is free and gets a small share while other work waits. " +
			"This lasts until the job ends; hobb may take it off sooner, once the CPU has been free for 5 minutes. Nothing is lost."
		a.record("limit", j.Session, text)
		a.tell(j.Session, text)
	}
}

func (d *cpuDuty) lift(a *actor, u act.Undo, r govern.Record) {
	name := fmt.Sprintf("job %d (%s)", u.Job.Pid, r.Label)
	if a.dry {
		delete(d.pretend, u.ID)
		d.lifted[u.ID] = true
		d.machine.Undone(u.Job, a.now())
		a.record("undo", u.Job.Session, "would take the limit off "+name+": "+u.Why)
		return
	}
	what := "could not take the limit off " + name
	_, err := d.undo(u.ID)
	text := "hobb took its limit off " + name + " because " + u.Why + ". Nothing is lost."
	switch {
	case errors.Is(err, govern.ErrNotAutomatic):
		d.machine.Leave(u.Job, a.now())
		return
	case errors.Is(err, govern.ErrLeftover):
		text = "hobb took its limit off " + name + " because " + u.Why +
			", except for what someone else has changed since, which is left alone. Nothing is lost."
	case err != nil:
		a.fail(what, err) // the next look tries again
		return
	}
	a.fail(what, nil)
	d.machine.Undone(u.Job, a.now())
	a.record("undo", u.Job.Session, text)
	a.tell(u.Job.Session, text)
}

func (d *cpuDuty) save(a *actor) {
	if a.dry {
		return
	}
	b, err := json.Marshal(d.machine.State())
	if err == nil && !bytes.Equal(b, d.saved) {
		if err = home.Write(d.state, b); err == nil {
			d.saved = b
		}
	}
	a.fail("what was limited is not saved", err)
}

// ownProcesses says whether a job holds hobb, something that started it,
// or anything of the service hobb runs as.
func ownProcesses(procs []model.ProcInfo, self int32, cgroup func(int32) string) func([]activity.Member) bool {
	mine := kill.Protected(procs, self)
	service := cgroup(self)
	if !strings.HasSuffix(service, ".service") {
		service = "" // a login session or scope is shared with the agents
	}
	return func(members []activity.Member) bool {
		return slices.ContainsFunc(members, func(m activity.Member) bool {
			if mine[m.Pid] {
				return true
			}
			group := cgroup(m.Pid)
			return service != "" && (group == service || strings.HasPrefix(group, service+"/"))
		})
	}
}

// cgroupOf is "" where there are no cgroups to read.
func cgroupOf(pid int32) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
}

// startActing takes the right to act and sets up the duties. It returns nil,
// having said why, when watch must carry on without acting.
func startActing(every time.Duration, dry bool, stdout, stderr io.Writer) *actor {
	a, err := newActor(every, dry, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "warning: watching without acting: %v\n", err)
		return nil
	}
	return a
}

func newActor(every time.Duration, dry bool, stdout, stderr io.Writer) (*actor, error) {
	var paths [5]string
	for i, name := range []string{"act.lock", "act.json", "actions.jsonl", "notices.jsonl", "oom.json"} {
		p, err := home.File(name)
		if err != nil {
			return nil, err
		}
		paths[i] = p
	}
	lock, state, log, notices, kills := paths[0], paths[1], paths[2], paths[3], paths[4]
	procs, err := platform.List()
	if err != nil {
		return nil, fmt.Errorf("cannot tell which processes are hobb's own: %w", err)
	}
	release := func() {}
	if !dry {
		held, ok, err := act.Lock(lock)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("another hobb watch --act is running; stop it to act from this one")
		}
		release = held
	}
	cpu := newCPUDuty(state)
	cpu.machine.Gap = 3 * every
	cpu.own = ownProcesses(procs, int32(os.Getpid()), cgroupOf)
	return &actor{out: stdout, errs: stderr, log: log, dry: dry, release: release, now: time.Now,
		post:   func(n notice.Note) error { return notice.Post(notices, n) },
		duties: []duty{newMemoryDuty(kills), cpu}}, nil
}

type actionLog struct {
	all []action
	bad int // lines that could not be read
}

// readActions reads the older file, then the current one, so the newest is last.
func readActions(path string) (actionLog, error) {
	l, err := actionlog.Read(path)
	return actionLog{all: l.All, bad: l.Bad}, err
}

func actionsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("actions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	days := fs.Int("days", 0, "only the last n days; 0 is all that is kept")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *days < 0 {
		fmt.Fprintf(stderr, "actions takes --days <n> (0 or more) and --json\n%s", usage)
		return 2
	}
	path, err := home.File("actions.jsonl")
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	l, err := readActions(path)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	if l.bad > 0 {
		fmt.Fprintf(stderr, "warning: %d unreadable entries in %s\n", l.bad, path)
	}
	if *days > 0 {
		from := time.Now().AddDate(0, 0, -*days)
		l.all = slices.DeleteFunc(l.all, func(a action) bool { return a.Time.Before(from) })
	}
	switch {
	case *asJSON:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(append([]action{}, l.all...))
	case len(l.all) == 0:
		_, err = fmt.Fprintln(stdout, "hobb has done nothing by itself")
	default:
		for _, a := range l.all {
			if _, err = fmt.Fprintf(stdout, "%s  %-7s  %s  %s\n", a.Time.Local().Format("2006-01-02 15:04"), a.Action, model.ShortID(a.Session), a.Text); err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}
