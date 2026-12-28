package history

import (
	"testing"
	"time"
)

func same(h string) string { return h }

// disk gives one day per free value, growing fuller by the day.
func disk(sizes []uint64, free ...uint64) []Period {
	var out []Period
	for i, f := range free {
		size := uint64(1 << 50)
		if sizes != nil {
			size = sizes[i]
		}
		out = append(out, Period{End: t0.AddDate(0, 0, i).Unix(), Disks: map[string]Space{"d": {size, f}}})
	}
	return out
}

func TestDiskForecast(t *testing.T) {
	const G = 1 << 30
	steady := []uint64{100 * G, 90 * G, 80 * G, 70 * G, 60 * G, 50 * G, 40 * G}
	got := Answer(disk(nil, steady...), same).Disks[0]
	if got.Points != 7 || got.Free != 40*G || got.FullOn == nil {
		t.Fatalf("%+v", got)
	}
	if want := t0.AddDate(0, 0, 10); got.FullOn.Sub(want).Abs() > time.Minute {
		t.Errorf("full on %v, want %v", got.FullOn, want)
	}
	grown := []uint64{200 * G, 200 * G, 200 * G, 200 * G, 200 * G, 200 * G, 300 * G}
	for name, days := range map[string][]Period{
		"six points":   disk(nil, steady[:6]...),
		"changed size": disk(grown, steady...),
		"jumps":        disk(nil, 100*G, 40*G, 95*G, 30*G, 90*G, 20*G, 70*G),
		"one step":     disk(nil, 100*G, 100*G, 100*G, 100*G, 50*G, 50*G, 50*G),
		"emptying":     disk(nil, 40*G, 50*G, 60*G, 70*G, 80*G, 90*G, 100*G),
		"unchanged":    disk(nil, G, G, G, G, G, G, G),
		// Centuries away: more than a time.Duration holds.
		"barely": disk(nil, 1000*G+6e6, 1000*G+5e6, 1000*G+4e6, 1000*G+3e6, 1000*G+2e6, 1000*G+1e6, 1000*G),
	} {
		if f := Answer(days, same).Disks[0]; f.FullOn != nil {
			t.Errorf("%s: a date, %v", name, f.FullOn)
		}
	}
}

func TestJobNeeds(t *testing.T) {
	var peaks []int
	for i := 20; i > 0; i-- {
		peaks = append(peaks, i*10)
	}
	days := []Period{
		{Jobs: map[string][]int{"make": peaks[:10], "git": peaks[:19]}},
		{Jobs: map[string][]int{"make": peaks[10:]}},
	}
	got := Answer(days, same).Jobs
	if len(got) != 1 || got[0] != (JobNeed{"make", 20, 100, 190}) {
		t.Errorf("%+v", got)
	}
}

func TestEnoughAndShares(t *testing.T) {
	days := []Period{{Secs: 3599, Gap: 7200, Kills: 2, Use: map[string]Use{
		"a": {3600, 5}, "gone1": {1800, 9}, "gone2": {900, 4}, "": {900, 1},
	}}}
	name := func(h string) string {
		if h == "a" {
			return "alpha"
		}
		return "unknown project"
	}
	a := Answer(days, name)
	if a.Enough() {
		t.Error("enough before an hour")
	}
	if a.CPUWait != nil || a.GapHours != 2 || a.Kills != 2 || a.Days != 1 {
		t.Errorf("%+v", a)
	}
	want := []Project{{"alpha", 0.5, 1, 5}, {"unknown project", 0.375, 0.75, 9}}
	if len(a.Projects) != 2 || a.Projects[0] != want[0] || a.Projects[1] != want[1] || a.Rest != 0.125 {
		t.Errorf("%+v rest %v", a.Projects, a.Rest)
	}
	days = append(days, Period{Secs: 1, WaitOf: 100, Waited: 25})
	a = Answer(days, name)
	if !a.Enough() {
		t.Error("not enough after an hour")
	}
	if a.CPUWait == nil || a.CPUWait.Share != 0.25 {
		t.Errorf("%+v", a.CPUWait)
	}
}
