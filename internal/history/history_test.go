package history

import (
	"math"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

var testKey = []byte("0123456789abcdef0123456789abcdef")

// repo is the project of a folder one level below it.
func repo(cwd string) string { return filepath.Dir(cwd) }

func rec() *Recorder { return NewRecorder(testKey, repo, 90*time.Second, time.Time{}) }

func later(secs float64) time.Time { return t0.Add(time.Duration(secs * float64(time.Second))) }

// proc is a process born at born seconds after t0.
func proc(pid int32, born float64, ticks uint64, cwd string) activity.Use {
	return activity.Use{
		Member:  activity.Member{Pid: pid, StartTicks: uint64(int64(100000 + born*100))},
		Started: later(born), Ticks: ticks, Cwd: cwd,
	}
}

func look(secs float64, uses ...activity.Use) Sample {
	return Sample{Time: later(secs), Boot: "one", Uses: uses}
}

func minute(t *testing.T, r *Recorder, s Sample) Period {
	t.Helper()
	p, ok := r.Add(s)
	if !ok {
		t.Fatalf("no minute at %v", s.Time)
	}
	return p
}

func cpu(p Period, project string) float64 {
	if project != "" {
		project = Hash(testKey, project)
	}
	return p.Use[project].CPU
}

func total(p Period) (sum float64) {
	for _, u := range p.Use {
		sum += u.CPU
	}
	return sum
}

func TestCPUFromDifferencesByProject(t *testing.T) {
	r := rec()
	a, b := proc(1, -3600, 1000, "/r/x/one"), proc(2, -3600, 500, "/r/x/two")
	c, none := proc(3, -3600, 0, "/r/y/one"), proc(4, -3600, 70, "")
	a.Private, b.Private = 10<<20, 20<<20
	if _, ok := r.Add(look(0, a, b, c, none)); ok {
		t.Fatal("a minute from one look")
	}
	a.Ticks, b.Ticks, c.Ticks, none.Ticks = 1600, 900, 100, 270
	born := proc(5, 30, 250, "/r/y/one")
	unseen := proc(6, -600, 99999, "/r/y/one")
	p := minute(t, r, look(60, a, b, c, none, born, unseen))
	if got := cpu(p, "/r/x"); got != 10 {
		t.Errorf("x: %v core-seconds, want 10", got)
	}
	if got := cpu(p, "/r/y"); got != 3.5 {
		t.Errorf("y: %v core-seconds, want 3.5", got)
	}
	if got := cpu(p, ""); got != 2 {
		t.Errorf("no agent: %v core-seconds, want 2", got)
	}
	if total(p) != 15.5 {
		t.Errorf("every process once: %v", total(p))
	}
	if got := p.Use[Hash(testKey, "/r/x")].Peak; got != 30<<20 {
		t.Errorf("peak %d", got)
	}
	if p.Secs != 60 || p.Gap != 0 {
		t.Errorf("secs %v gap %v", p.Secs, p.Gap)
	}
}

// The boot time the kernel gives is in whole seconds, so a start time can read
// almost a second early.
func TestBornJustAfterALook(t *testing.T) {
	r := rec()
	r.Add(look(0))
	p := minute(t, r, look(60, proc(1, -0.5, 200, "")))
	if total(p) != 2 {
		t.Errorf("%v core-seconds, want 2", total(p))
	}
}

func TestProjectAskedOncePerFolder(t *testing.T) {
	asked := 0
	r := NewRecorder(testKey, func(c string) string { asked++; return c }, 90*time.Second, time.Time{})
	r.Add(look(0, proc(1, 0, 0, "/a"), proc(2, 0, 0, "/a"), proc(3, 0, 0, "/a"), proc(4, 0, 0, "/b")))
	if asked != 2 {
		t.Errorf("asked %d times for 2 folders", asked)
	}
}

func TestRecycledPid(t *testing.T) {
	r := rec()
	r.Add(look(0, proc(1, -100, 100, ""), proc(2, -100, 900, "")))
	p := minute(t, r, look(60, proc(1, 20, 300, ""), proc(2, 20, 100, "")))
	if total(p) != 4 {
		t.Errorf("%v core-seconds, want all 4 of the new processes", total(p))
	}
}

func TestRebootAndKills(t *testing.T) {
	r := rec()
	s := look(0, proc(1, -100, 100, ""))
	s.Kills = 5
	r.Add(s)
	s = look(60, proc(1, -100, 700, ""))
	s.Kills = 7
	if p := minute(t, r, s); p.Kills != 2 || total(p) != 6 {
		t.Errorf("before: kills %d cpu %v", p.Kills, total(p))
	}
	s = look(120, proc(1, -100, 900, ""))
	s.Boot, s.Kills = "two", 3
	if p := minute(t, r, s); p.Kills != 3 || total(p) != 0 || p.Gap != 60 || p.Secs != 0 {
		t.Errorf("reboot: %+v", p)
	}
	s = look(180, proc(1, -100, 950, ""))
	s.Boot, s.Kills = "two", 4
	if p := minute(t, r, s); p.Kills != 1 || total(p) != 0.5 {
		t.Errorf("after: kills %d cpu %v", p.Kills, total(p))
	}
}

func TestGapIsNotSpread(t *testing.T) {
	r := rec()
	wait := 50.0
	s := look(0, proc(1, -100, 100, ""))
	s.Kills = 1
	r.Add(s)
	s = look(600, proc(1, -100, 60000, ""), proc(2, 100, 500, ""))
	s.Kills, s.Waiting = 4, &wait
	p := minute(t, r, s)
	if p.Gap != 600 || p.Secs != 0 || total(p) != 0 || p.Kills != 3 || p.WaitOf != 0 {
		t.Errorf("gap: %+v", p)
	}
	s = look(660, proc(1, -100, 60100, ""))
	s.Kills, s.Waiting = 4, &wait
	p = minute(t, r, s)
	if total(p) != 1 || p.WaitOf != 60 || p.Waited != 30 || p.Kills != 0 {
		t.Errorf("after: %+v", p)
	}
}

func TestGapSinceTheLastMinuteOnFile(t *testing.T) {
	r := NewRecorder(testKey, repo, 90*time.Second, later(-300))
	if p := minute(t, r, look(0, proc(1, -100, 100, ""))); p.Gap != 300 || total(p) != 0 {
		t.Errorf("%+v", p)
	}
}

func TestClockGoingBack(t *testing.T) {
	r := rec()
	r.Add(look(0, proc(1, -100, 100, "")))
	if p, ok := r.Add(look(-3600, proc(1, -100, 500, ""))); ok {
		t.Errorf("a minute from a clock going back: %+v", p)
	}
	p := minute(t, r, look(-3540, proc(1, -100, 600, "")))
	if p.Secs != 60 || p.Gap != 0 || total(p) != 1 {
		t.Errorf("%+v", p)
	}
}

// A clock from time.Now also carries a monotonic reading, which stands still
// while the machine sleeps. The wall clock says how long nobody looked.
func TestSleepIsAGap(t *testing.T) {
	start := time.Now()
	woke := start.Add(time.Hour)
	// Take the hour back from the monotonic reading only.
	(*struct {
		wall uint64
		ext  int64
		loc  *time.Location
	})(unsafe.Pointer(&woke)).ext -= int64(time.Hour - time.Minute)
	if woke.Sub(start) != time.Minute || woke.Round(0).Sub(start.Round(0)) != time.Hour {
		t.Fatal("the fake sleep does not work with this Go")
	}
	r := rec()
	r.Add(Sample{Time: start})
	p := minute(t, r, Sample{Time: woke})
	if math.Abs(p.Gap-3600) > 1 || p.Secs != 0 {
		t.Errorf("gap %v secs %v", p.Gap, p.Secs)
	}
}

// task is a process of the job led by pid root.
func task(pid, root int32, born float64, command string, mb uint64) activity.Use {
	u := proc(pid, born, 0, "/r/x/one")
	u.Job, u.Command, u.Private = root, command, mb<<20
	return u
}

func TestJobPeakOnlyWhenSeenWhole(t *testing.T) {
	r := rec()
	old := task(9, 9, -100, "gcc a.c", 900)
	r.Add(look(0, old))
	sh := task(1, 1, 10, "bash -c x", 500)
	minute(t, r, look(60, old, sh, task(2, 1, 11, "gcc a.c", 10)))
	// Less in total than a minute ago, but now the program it is about.
	sh = task(1, 1, 10, "bash -c x", 100)
	p := minute(t, r, look(120, sh, task(3, 1, 70, "go test ./...", 200), task(4, 1, 70, "git status", 3)))
	if len(p.Jobs) != 0 {
		t.Errorf("finished a job seen only in part: %v", p.Jobs)
	}
	p = minute(t, r, look(180))
	if len(p.Jobs) != 1 || len(p.Jobs["go test"]) != 1 || p.Jobs["go test"][0] != 510 {
		t.Errorf("jobs %v, want go test with the peak of the job", p.Jobs)
	}
	if p = minute(t, r, look(240)); len(p.Jobs) != 0 {
		t.Errorf("recorded twice: %v", p.Jobs)
	}
}

func TestJobCutByAGap(t *testing.T) {
	r := rec()
	r.Add(look(0))
	j := task(1, 1, 10, "make", 50)
	minute(t, r, look(60, j))
	minute(t, r, look(6000, j))
	if p := minute(t, r, look(6060)); len(p.Jobs) != 0 {
		t.Errorf("%v", p.Jobs)
	}
}

func TestStartsAllCounted(t *testing.T) {
	r := rec()
	r.Add(look(0))
	var days []Period
	for i := 1; i <= 2; i++ {
		s := look(float64(60 * i))
		for range 700 {
			s.Starts = append(s.Starts, time.Second)
		}
		s.Starts = append(s.Starts, 0)
		days = append(days, minute(t, r, s))
	}
	got := Answer(days, func(h string) string { return h }).Starts
	if got != (Starts{Count: 1402, Waited: 1400, MedianMSec: 1000}) {
		t.Errorf("%+v", got)
	}
}
