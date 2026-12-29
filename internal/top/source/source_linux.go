//go:build linux

package source

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/actionlog"
	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/label"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"github.com/Erioluwa-dev/hobb/internal/top"
)

type Source struct {
	sampler     *activity.Sampler
	units       *health.UnitCache
	tracker     health.Tracker
	warn        func(string)
	total, idle uint64
	stats       [2]fileStat
	events      []top.Event
	cached      bool
	eventErr    error
	cpuBusy     map[string]bool
	first       bool
	managed     time.Duration
	managedAt   time.Time
	watchScanAt time.Time
	watchOn     bool
}
type fileStat struct {
	size   int64
	mod    time.Time
	exists bool
}

func New(warn func(string)) *Source {
	return &Source{sampler: activity.NewSampler(), units: health.NewUnitCache(), warn: warn}
}
func (s *Source) Look() (top.Look, error) {
	l := top.Look{Time: time.Now(), CPUs: runtime.NumCPU()}
	sample := time.Duration(0)
	if !s.first {
		s.first = true
		s.total, s.idle, _ = cpuStat()
		sample = scope.Look
		_, s.managed, _ = scope.New().BudgetWithCPU()
		s.managedAt = time.Now()
	}
	problem := func(v string) {
		l.Problems = append(l.Problems, v)
		if s.warn != nil {
			s.warn(v)
		}
	}
	dir, err := home.Dir()
	if err != nil {
		problem("state: " + err.Error())
	} else {
		l.Watcher = s.watcher(dir, problem)
		ev, err := s.readEvents(filepath.Join(dir, "actions.jsonl"))
		if err != nil {
			problem("actions: " + err.Error())
		}
		l.Events = ev
	}
	rep, err := s.sampler.Take(sample, 3*time.Hour, problem)
	if err != nil {
		problem("agents: " + err.Error())
	}
	total, idle, err := cpuStat()
	if err != nil {
		problem("cpu: " + err.Error())
	} else {
		if total > s.total && s.total != 0 {
			l.CPUBusy = float64(total-s.total-(idle-s.idle)) / float64(total-s.total) * float64(l.CPUs)
		}
		s.total, s.idle = total, idle
	}
	totalMem, available, err := health.Memory()
	if err != nil {
		problem("memory: " + err.Error())
	} else {
		l.MemTotal = totalMem
		l.MemUsed = totalMem - min(totalMem, available)
	}
	h := health.ReadCached(&s.tracker, func(v string) {
		if v != health.NoPressure { // a fact about the machine, not an alert
			problem(v)
		}
	}, s.units)
	for _, d := range h.Disks {
		if d.Size > 0 {
			l.Disk = max(l.Disk, int((d.Size-d.Free)*100/d.Size))
		}
	}
	l.Alerts = alerts(h.Readings)
	b, used, err := scope.New().BudgetWithCPU()
	if err != nil {
		problem("budget: " + err.Error())
	} else {
		now := time.Now()
		b.Cores = freeCPUs(b.Cores, l.CPUBusy, used-s.managed, now.Sub(s.managedAt))
		s.managed, s.managedAt = used, now
		l.FreeMemory, l.FreeCPUs = b.Memory, b.Cores
		l.Holding = holds(b.Holding, rep)
		l.Waiting = holds(b.Waiting, rep)
	}
	l.Agents = s.agents(rep, b)
	return l, nil
}
func freeCPUs(cores int, busy float64, managed, elapsed time.Duration) int {
	used := 0.0
	if elapsed > 0 && managed > 0 {
		used = managed.Seconds() / elapsed.Seconds()
	}
	return max(0, cores-int(math.Round(max(0, busy-used))))
}

func alerts(readings []health.Reading) []top.Alert {
	var out []top.Alert
	var names []string
	critical := false
	for _, r := range readings {
		if r.Level == health.OK {
			continue
		}
		if strings.HasPrefix(r.Key, "unit:") {
			names = append(names, strings.TrimPrefix(r.Key, "unit:"))
			critical = critical || r.Level == health.Critical
			continue
		}
		out = append(out, top.Alert{Critical: r.Level == health.Critical, Short: r.Text, Text: r.Text})
	}
	if len(names) > 0 {
		slices.Sort(names)
		short := fmt.Sprintf("%d services failed", len(names))
		out = append([]top.Alert{{Critical: critical, Short: short, Text: short + ": " + strings.Join(names, ", ")}}, out...)
	}
	return out
}

func cpuStat() (uint64, uint64, error) {
	b, e := os.ReadFile("/proc/stat")
	if e != nil {
		return 0, 0, e
	}
	lines := strings.SplitN(string(b), "\n", 2)
	f := strings.Fields(lines[0])
	if len(f) < 5 || f[0] != "cpu" {
		return 0, 0, fmt.Errorf("invalid /proc/stat")
	}
	var total, idle uint64
	for i, v := range f[1:] {
		if i >= 8 {
			break
		}
		n, e := strconv.ParseUint(v, 10, 64)
		if e != nil {
			return 0, 0, e
		}
		total += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return total, idle, nil
}
func (s *Source) watcher(dir string, problem func(string)) top.Watcher {
	var w top.Watcher
	if st, e := os.Stat(filepath.Join(dir, "watch.json")); e == nil {
		w.Seen = st.ModTime()
	} else if !os.IsNotExist(e) {
		problem("watch: " + e.Error())
	}
	if w.Seen.IsZero() {
		return w
	}
	if time.Since(w.Seen) <= 60*time.Second {
		w.On = true
		return w
	}
	if s.watchScanAt.IsZero() || time.Since(s.watchScanAt) >= 30*time.Second {
		s.watchOn = scanWatcher()
		s.watchScanAt = time.Now()
	}
	w.On = s.watchOn
	return w
}

// The watch command can run without acting and therefore holds no lock.
var scanWatcher = func() bool {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		if _, e := strconv.Atoi(entry.Name()); e != nil {
			continue
		}
		b, e := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if e != nil {
			continue
		}
		args := strings.Split(string(b), "\x00")
		if len(args) > 1 && filepath.Base(args[0]) == "hobb" && args[1] == "watch" {
			return true
		}
	}
	return false
}

func holds(uses []scope.Use, rep activity.Report) []top.Hold {
	var out []top.Hold
	for _, u := range uses {
		name := u.Agent
		for _, a := range rep.Sessions {
			if a.ID == u.Session {
				name = cmp.Or(a.Name, filepath.Base(a.Cwd), a.Agent, u.Agent)
				break
			}
		}
		out = append(out, top.Hold{Agent: name, Job: label.From(u.Label), Memory: u.Memory, CPUs: u.CPUs, Since: u.Since})
	}
	return out
}
func agents(rep activity.Report, b scope.Budget) []top.Agent { return New(nil).agents(rep, b) }

func (s *Source) agents(rep activity.Report, b scope.Budget) []top.Agent {
	previous := s.cpuBusy
	s.cpuBusy = make(map[string]bool)
	keys := make(map[string]bool)
	var out []top.Agent
	for _, a := range rep.Sessions {
		key := a.ID
		if key == "" {
			key = fmt.Sprintf("pid:%d", a.Pid)
		}
		base := key
		for n := 1; keys[key]; n++ {
			key = fmt.Sprintf("%s:%d", base, n)
		}
		keys[key] = true
		why := a.Why
		state := top.State(a.Status)
		switch state {
		case top.Busy, top.Shell, top.Idle, top.Waiting, top.Ended:
		default:
			state = top.Unknown
		}
		if state == top.Unknown {
			for _, r := range rep.Runs {
				if a.DamiRun != "" && a.DamiRun == r.Hub+"/"+r.ID && r.Status == "running" && !r.Dead {
					state = top.Busy
					why = "hub run " + r.ID + " is running"
					break
				}
			}
			if a.CPU > 5 {
				s.cpuBusy[key] = true
				if previous[key] && state == top.Unknown {
					state = top.Busy
					why = "using CPU now"
				}
			}
		}
		if state != top.Ended {
			for _, w := range b.Waiting {
				if w.Session != "" && w.Session == a.ID {
					state = top.Waiting
					why = "waiting for room"
					break
				}
			}
		}
		name := a.Name
		if name == "" && a.Cwd != "" {
			name = filepath.Base(filepath.Clean(a.Cwd))
		}
		quiet := time.Duration(-1)
		if a.LastActive != nil {
			quiet = max(0, rep.Time.Sub(*a.LastActive))
		}
		v := top.Agent{Key: key, ID: a.ID, Tool: a.Agent, Name: name, Folder: a.Cwd, State: state, Quiet: quiet, CPU: a.CPU, Memory: a.Private, Ports: a.Ports, Unused: a.Unused, Why: why}
		for _, j := range a.Jobs {
			covered := false
			for _, other := range a.Jobs {
				if other.Pid == j.Pid {
					continue
				}
				for _, member := range other.Members()[min(1, len(other.Members())):] {
					if member.Pid == j.Pid {
						covered = true
						break
					}
				}
				if covered {
					break
				}
			}
			if covered {
				continue
			}
			name := jobName(j.Command)
			if name == "unknown" && j.CPU <= 1 && j.Private <= 50*1024*1024 {
				continue
			}
			age := time.Duration(0)
			if !j.Started.IsZero() {
				age = max(0, rep.Time.Sub(j.Started))
			}
			v.Jobs = append(v.Jobs, top.Job{Pid: j.Pid, Name: name, CPU: j.CPU, Memory: j.Private, Ports: j.Ports, Age: age})
		}
		out = append(out, v)
	}
	rank := func(s top.State) int {
		switch s {
		case top.Busy:
			return 0
		case top.Waiting:
			return 1
		case top.Shell:
			return 2
		case top.Idle:
			return 3
		case top.Unknown:
			return 4
		default:
			return 5
		}
	}
	slices.SortFunc(out, func(a, b top.Agent) int {
		return cmp.Or(cmp.Compare(rank(a.State), rank(b.State)), cmp.Compare(b.CPU, a.CPU), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out
}

var shellEval = regexp.MustCompile(`(?:^|[;&]\s*)eval\s+'([^']+)'`)

func jobName(command string) string {
	if m := shellEval.FindStringSubmatch(command); m != nil {
		return label.From(m[1])
	}
	f := strings.Fields(command)
	if len(f) == 0 {
		return "unknown"
	}
	if (filepath.Base(f[0]) == "bash" || filepath.Base(f[0]) == "sh") && len(f) > 2 && f[1] == "-c" {
		f = f[2:]
		f[0] = strings.TrimLeft(f[0], "'\"")
		if f[0] == "source" || f[0] == "." {
			return "unknown"
		}
	}
	if len(f) > 1 && (filepath.Base(f[0]) == "bunx" || filepath.Base(f[0]) == "npx") {
		f = f[1:]
		if len(f) > 1 && f[0] == "next" && (f[1] == "start" || f[1] == "build" || f[1] == "dev") {
			return f[0] + " " + f[1]
		}
	}
	if len(f) > 1 && filepath.Base(f[0]) == "node" {
		path := strings.Trim(f[1], "\"'")
		base := filepath.Base(path)
		if regexp.MustCompile(`^[A-Za-z0-9._+-]+\.js$`).MatchString(base) {
			return "node " + base
		}
	}
	return label.From(strings.Join(f, " "))
}

var sentence = regexp.MustCompile(`\.\s`)

var archiveText = regexp.MustCompile(`^(?:hobb archived|would archive) the session in ([^:]+):.*?\. That frees ([0-9.]+ (?:MB|GB))\.`)
var memoryText = regexp.MustCompile(`^the kernel killed ([A-Za-z0-9._+-]+), which held ([0-9.]+ (?:MB|GB)) of memory, because the job's own memory cap ran out`)
var sessionID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F-]{27,}`)

func shortEvent(s string) string {
	if m := archiveText.FindStringSubmatch(s); m != nil {
		return "archived an idle session in " + m[1] + ", " + m[2] + " freed"
	}
	if m := memoryText.FindStringSubmatch(s); m != nil {
		return m[1] + " hit its memory cap at " + m[2]
	}
	if i := sentence.FindStringIndex(s); i != nil {
		s = s[:i[0]]
	}
	return sessionID.ReplaceAllString(strings.TrimSuffix(s, "."), "session")
}

func (s *Source) readEvents(path string) ([]top.Event, error) {
	var stats [2]fileStat
	for i, p := range []string{path + ".1", path} {
		st, e := os.Stat(p)
		if e != nil {
			if os.IsNotExist(e) {
				continue
			}
			return nil, e
		}
		stats[i] = fileStat{st.Size(), st.ModTime(), true}
	}
	if s.cached && stats == s.stats {
		return s.events, s.eventErr
	}
	l, e := actionlog.Read(path)
	if e != nil {
		return nil, e
	}
	var events []top.Event
	for i := len(l.All) - 1; i >= 0 && len(events) < 50; i-- {
		a := l.All[i]
		events = append(events, top.Event{Time: a.Time, Kind: a.Action, Text: shortEvent(a.Text)})
	}
	s.stats, s.events, s.cached = stats, events, true
	s.eventErr = nil
	if l.Bad > 0 {
		s.eventErr = fmt.Errorf("%d unreadable entries", l.Bad)
	}
	return events, s.eventErr
}
