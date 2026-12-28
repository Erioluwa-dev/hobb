// Package history keeps what is needed to say later where CPU time and memory
// went. It stores numbers only: projects and disks as keyed hashes, jobs as one
// of a few kinds, and never a command line, path, branch or session.
package history

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/label"
)

// hz is USER_HZ, the unit of process CPU time.
const hz = 100

// keepValues caps the single values one period holds for one question. The
// latest stay: they say more about what comes next.
const keepValues = 1000

// Sample is one look at the machine.
type Sample struct {
	Time time.Time
	Boot string // the counters below restart with it
	Uses []activity.Use
	// Waiting is the percentage of the last minute in which work waited for
	// CPU; nil when the kernel does not say.
	Waiting *float64
	Kills   uint64 // out-of-memory kills since boot
	Disks   []Disk
	Starts  []time.Duration // how long each start since the last sample had waited
}

type Disk struct {
	Mount      string
	Size, Free uint64
}

// Period sums what was measured in a minute or in a day.
type Period struct {
	End     int64            `json:"t"`
	Secs    float64          `json:"s"`
	Gap     float64          `json:"gap,omitempty"` // seconds nobody looked
	Use     map[string]Use   `json:"use,omitempty"` // by project hash; "" is not an agent's
	WaitOf  float64          `json:"wait_of,omitempty"`
	Waited  float64          `json:"waited,omitempty"` // seconds of WaitOf that work waited for CPU
	Kills   uint64           `json:"oom,omitempty"`
	Disks   map[string]Space `json:"disks,omitempty"`
	Jobs    map[string][]int `json:"jobs,omitempty"` // peak MB of finished jobs, by kind
	Starts  int              `json:"starts,omitempty"`
	Held    int              `json:"held,omitempty"`     // of Starts, those that had to wait
	WaitsMS []int64          `json:"waits_ms,omitempty"` // how long the latest of them did
}

type Use struct {
	CPU  float64 `json:"c"` // core-seconds
	Peak uint64  `json:"m"` // bytes
}

type Space struct {
	Size uint64 `json:"size"`
	Free uint64 `json:"free"`
}

func (p *Period) add(q Period) {
	p.End, p.Secs, p.Gap = max(p.End, q.End), p.Secs+q.Secs, p.Gap+q.Gap
	p.WaitOf, p.Waited, p.Kills = p.WaitOf+q.WaitOf, p.Waited+q.Waited, p.Kills+q.Kills
	for k, u := range q.Use {
		p.use(k, u)
	}
	for k, d := range q.Disks {
		if p.Disks == nil {
			p.Disks = map[string]Space{}
		}
		p.Disks[k] = d // the later one
	}
	for k, peaks := range q.Jobs {
		p.job(k, peaks...)
	}
	p.Starts, p.Held = p.Starts+q.Starts, p.Held+q.Held
	p.WaitsMS = latest(append(p.WaitsMS, q.WaitsMS...))
}

func (p *Period) use(project string, u Use) {
	if u == (Use{}) {
		return
	}
	if p.Use == nil {
		p.Use = map[string]Use{}
	}
	o := p.Use[project]
	p.Use[project] = Use{o.CPU + u.CPU, max(o.Peak, u.Peak)}
}

func (p *Period) job(kind string, peaks ...int) {
	if p.Jobs == nil {
		p.Jobs = map[string][]int{}
	}
	p.Jobs[kind] = latest(append(p.Jobs[kind], peaks...))
}

func latest[T any](s []T) []T { return s[max(0, len(s)-keepValues):] }

type job struct {
	peak    uint64
	kind    string
	largest uint64 // the memory of the program that gave kind
	// whole: seen from its start, so the peak is the job's and not the rest of one.
	whole bool
}

// Recorder turns samples into minutes. It touches nothing but its arguments.
type Recorder struct {
	key     []byte
	project func(cwd string) string
	maxGap  time.Duration

	last  Sample
	since time.Time // the last gap, or the first sample
	ticks map[activity.Member]uint64
	jobs  map[activity.Member]*job
	cur   Period
}

// NewRecorder goes on after ended, the end of the last minute on file, zero for
// none. project gives the folder of the project a working directory is part of.
func NewRecorder(key []byte, project func(cwd string) string, maxGap time.Duration, ended time.Time) *Recorder {
	return &Recorder{key: key, project: project, maxGap: maxGap, last: Sample{Time: ended}}
}

// Add counts one sample. It returns a minute when one is full.
func (r *Recorder) Add(s Sample) (Period, bool) {
	// The monotonic clock stands still in sleep, which would hide the gap.
	s.Time = s.Time.Round(0)
	elapsed := s.Time.Sub(r.last.Time)
	if r.ticks == nil || s.Boot != r.last.Boot || elapsed <= 0 || elapsed > r.maxGap {
		// What happened in between is not known, so it is not spread over it.
		if !r.last.Time.IsZero() && elapsed > 0 {
			r.cur.Gap += elapsed.Seconds()
		}
		if r.ticks != nil && s.Boot != r.last.Boot {
			r.cur.Kills += s.Kills
		} else if r.ticks != nil && s.Kills > r.last.Kills {
			r.cur.Kills += s.Kills - r.last.Kills
		}
		r.since, r.jobs = s.Time, map[activity.Member]*job{}
		r.measure(s, false)
	} else {
		r.cur.Secs += elapsed.Seconds()
		if s.Kills > r.last.Kills {
			r.cur.Kills += s.Kills - r.last.Kills
		}
		if s.Waiting != nil {
			r.cur.WaitOf += elapsed.Seconds()
			r.cur.Waited += elapsed.Seconds() * *s.Waiting / 100
		}
		r.measure(s, true)
	}
	for _, d := range s.Disks {
		if r.cur.Disks == nil {
			r.cur.Disks = map[string]Space{}
		}
		r.cur.Disks[Hash(r.key, d.Mount)] = Space{d.Size, d.Free}
	}
	for _, w := range s.Starts {
		r.cur.Starts++
		if w > 0 {
			r.cur.Held++
			r.cur.WaitsMS = latest(append(r.cur.WaitsMS, w.Milliseconds()))
		}
	}
	r.last = s
	if r.cur.Secs+r.cur.Gap < 60 {
		return Period{}, false
	}
	out := r.cur
	out.End = s.Time.Unix()
	r.cur = Period{}
	return out, true
}

// measure adds the CPU time since the last sample, when counted says there is
// one to compare with, and the memory held now.
func (r *Recorder) measure(s Sample, counted bool) {
	ticks := make(map[activity.Member]uint64, len(s.Uses))
	starts := make(map[int32]uint64, len(s.Uses))
	for _, u := range s.Uses {
		starts[u.Pid] = u.StartTicks
	}
	byProject := map[string]Use{}
	type running struct {
		root    activity.Use
		bytes   uint64
		largest uint64
		kind    string
	}
	jobs := map[activity.Member]*running{}
	// Finding a project reads the disk, and many processes share a folder.
	hashes := map[string]string{"": ""}
	for _, u := range s.Uses {
		ticks[u.Member] = u.Ticks
		var used uint64
		if before, ok := r.ticks[u.Member]; counted && ok && u.Ticks > before {
			used = u.Ticks - before
		} else if counted && !ok && u.Started.After(r.last.Time.Add(-time.Second)) {
			// The kernel's boot time is in whole seconds, so a start can read early.
			used = u.Ticks
		}
		project, ok := hashes[u.Cwd]
		if !ok {
			project = Hash(r.key, r.project(u.Cwd))
			hashes[u.Cwd] = project
		}
		sum := byProject[project]
		byProject[project] = Use{sum.CPU + float64(used)/hz, sum.Peak + u.Private}
		if u.Job == 0 {
			continue
		}
		root := activity.Member{Pid: u.Job, StartTicks: starts[u.Job]}
		j := jobs[root]
		if j == nil {
			j = &running{kind: label.Shell}
			jobs[root] = j
		}
		if u.Member == root {
			j.root = u
		}
		j.bytes += u.Private
		// A tool call runs in a shell; what it is about is the largest program in it.
		if kind := label.Kind(u.Command); kind != label.Shell && (j.kind == label.Shell || u.Private > j.largest) {
			j.kind, j.largest = kind, u.Private
		}
	}
	for project, u := range byProject {
		r.cur.use(project, u)
	}
	for root, j := range r.jobs {
		if jobs[root] == nil {
			if j.whole {
				r.cur.job(j.kind, int(j.peak>>20))
			}
			delete(r.jobs, root)
		}
	}
	for root, now := range jobs {
		j := r.jobs[root]
		if j == nil {
			j = &job{whole: now.root.Started.After(r.since), kind: label.Shell}
			r.jobs[root] = j
		}
		j.peak = max(j.peak, now.bytes)
		if now.kind != label.Shell && (j.kind == label.Shell || now.largest > j.largest) {
			j.kind, j.largest = now.kind, now.largest
		}
	}
	r.ticks = ticks
}

// Hash stands for a path without telling it to someone who lacks the key.
func Hash(key []byte, path string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(path))
	return hex.EncodeToString(m.Sum(nil)[:12])
}

func day(p Period) time.Time { return time.Unix(p.End, 0).UTC().Truncate(24 * time.Hour) }

// rollup sums periods per UTC day, oldest first.
func rollup(ps []Period) []Period {
	byDay := map[time.Time]*Period{}
	for _, p := range ps {
		d := byDay[day(p)]
		if d == nil {
			d = &Period{}
			byDay[day(p)] = d
		}
		d.add(p)
	}
	out := make([]Period, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b Period) int { return int(a.End - b.End) })
	return out
}
