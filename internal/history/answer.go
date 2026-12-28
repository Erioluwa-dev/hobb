package history

import (
	"cmp"
	"math"
	"slices"
	"time"
)

const (
	enoughSecs = 3600 // measured, before anything is said about shares
	enoughDays = 7    // daily points, before a disk is forecast
	enoughJobs = 20   // finished, before a kind of job is described
	// A disk that fills later than this gets no date: the line says nothing that
	// far out, and the sum would pass what a time.Duration holds.
	farDays = 3650
)

// Answers is what the kept numbers can say. What they cannot is left out.
type Answers struct {
	Days          int       `json:"days"`
	MeasuredHours float64   `json:"measured_hours"`
	GapHours      float64   `json:"gap_hours"`
	Projects      []Project `json:"projects"`
	// Rest is the CPU share of everything that is not an agent's.
	Rest  float64    `json:"rest_cpu_share"`
	Disks []Forecast `json:"disks"`
	Jobs  []JobNeed  `json:"jobs"`
	// CPUWait is nil when the kernel does not say how long work waits.
	CPUWait *CPUWait `json:"cpu_wait"`
	Kills   uint64   `json:"oom_kills"`
	Starts  Starts   `json:"starts"`
}

type Project struct {
	Name      string  `json:"name"`
	Share     float64 `json:"cpu_share"`
	CoreHours float64 `json:"core_hours"`
	Peak      uint64  `json:"peak_bytes"`
}

// Forecast has FullOn only when the disk grew steadily enough to tell.
type Forecast struct {
	Name   string     `json:"name"`
	Points int        `json:"daily_points"`
	Free   uint64     `json:"free_bytes"`
	FullOn *time.Time `json:"full_on,omitempty"`
}

type JobNeed struct {
	Kind     string `json:"kind"`
	Count    int    `json:"count"`
	MedianMB int    `json:"median_peak_mb"`
	P95MB    int    `json:"p95_peak_mb"`
}

type CPUWait struct {
	Hours float64 `json:"hours"`
	Share float64 `json:"share"`
}

type Starts struct {
	Count      int   `json:"count"`
	Waited     int   `json:"waited"`
	MedianMSec int64 `json:"median_wait_ms"`
}

// Enough says whether anything can be said about shares and waiting.
func (a Answers) Enough() bool { return a.MeasuredHours*3600 >= enoughSecs }

// Answer sums the days. name turns a hash into a name, or into a text for none.
func Answer(days []Period, name func(hash string) string) Answers {
	var all Period
	points := map[string][]Space{}
	ends := map[string][]int64{}
	for _, d := range days {
		all.add(d)
		for k, s := range d.Disks {
			points[k], ends[k] = append(points[k], s), append(ends[k], d.End)
		}
	}
	a := Answers{Days: len(days), MeasuredHours: all.Secs / 3600, GapHours: all.Gap / 3600, Kills: all.Kills,
		Projects: []Project{}, Disks: []Forecast{}, Jobs: []JobNeed{}}
	total := 0.0
	for _, u := range all.Use {
		total += u.CPU
	}
	// Projects nobody can name any more are one line.
	byName := map[string]Project{}
	for k, u := range all.Use {
		if k == "" {
			a.Rest = share(u.CPU, total)
			continue
		}
		n := name(k)
		p := byName[n]
		p.Name = n
		p.Share, p.CoreHours, p.Peak = p.Share+share(u.CPU, total), p.CoreHours+u.CPU/3600, max(p.Peak, u.Peak)
		byName[p.Name] = p
	}
	for _, p := range byName {
		a.Projects = append(a.Projects, p)
	}
	slices.SortFunc(a.Projects, func(x, y Project) int {
		return cmp.Or(cmp.Compare(y.CoreHours, x.CoreHours), cmp.Compare(x.Name, y.Name))
	})
	for k, ps := range points {
		f := Forecast{Name: name(k), Points: len(ps), Free: ps[len(ps)-1].Free}
		if left, ok := daysLeft(ps, ends[k]); ok {
			at := time.Unix(ends[k][len(ps)-1], 0).Add(time.Duration(left * 24 * float64(time.Hour))).UTC()
			f.FullOn = &at
		}
		a.Disks = append(a.Disks, f)
	}
	slices.SortFunc(a.Disks, func(x, y Forecast) int { return cmp.Compare(x.Name, y.Name) })
	for kind, peaks := range all.Jobs {
		if len(peaks) >= enoughJobs {
			slices.Sort(peaks)
			a.Jobs = append(a.Jobs, JobNeed{kind, len(peaks), at(peaks, 0.5), at(peaks, 0.95)})
		}
	}
	slices.SortFunc(a.Jobs, func(x, y JobNeed) int { return cmp.Or(cmp.Compare(y.P95MB, x.P95MB), cmp.Compare(x.Kind, y.Kind)) })
	if all.WaitOf > 0 {
		a.CPUWait = &CPUWait{all.Waited / 3600, all.Waited / all.WaitOf}
	}
	a.Starts = Starts{Count: all.Starts, Waited: all.Held}
	if len(all.WaitsMS) > 0 {
		slices.Sort(all.WaitsMS)
		a.Starts.MedianMSec = at(all.WaitsMS, 0.5)
	}
	return a
}

func share(part, total float64) float64 {
	if total == 0 {
		return 0
	}
	return part / total
}

// at is the nearest-rank percentile of sorted values.
func at[T any](sorted []T, q float64) T {
	return sorted[max(0, int(math.Ceil(q*float64(len(sorted))))-1)]
}

// daysLeft fits a line through the free space of each day. It answers only for
// a disk of one size that got fuller along that line, not for one that jumps.
func daysLeft(ps []Space, ends []int64) (float64, bool) {
	n := float64(len(ps))
	if len(ps) < enoughDays || slices.ContainsFunc(ps, func(s Space) bool { return s.Size != ps[0].Size }) {
		return 0, false
	}
	var mx, my float64
	for i, p := range ps {
		mx, my = mx+float64(ends[i]-ends[0])/86400/n, my+float64(p.Free)/n
	}
	var xx, xy, yy float64
	for i, p := range ps {
		x, y := float64(ends[i]-ends[0])/86400-mx, float64(p.Free)-my
		xx, xy, yy = xx+x*x, xy+x*y, yy+y*y
	}
	if xx == 0 || yy == 0 {
		return 0, false
	}
	slope, fit := xy/xx, xy*xy/(xx*yy)
	left := float64(ps[len(ps)-1].Free) / -slope
	if slope >= 0 || fit < 0.8 || left > farDays {
		return 0, false
	}
	return left, true
}
