package health

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAlertsFireOnceHoldAndResolve(t *testing.T) {
	r := Rule{Warn: 85, Crit: 95, Clear: 82, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	steps := []struct {
		at   time.Duration
		v    float64
		want string
	}{
		{0, 50, ""}, {15 * time.Second, 90, ""}, {30 * time.Second, 50, ""}, // a blip
		{60 * time.Second, 90, ""}, {90 * time.Second, 90, "warning"}, {105 * time.Second, 91, ""},
		{120 * time.Second, 84, ""}, {200 * time.Second, 84, ""}, // below warn, above clear: no flapping
		{215 * time.Second, 97, ""}, {245 * time.Second, 97, "critical"},
		{6 * time.Hour, 97, ""}, {7 * time.Hour, 97, "critical"},
		{7*time.Hour + time.Minute, 40, ""}, {7*time.Hour + 2*time.Minute, 40, "ok"}, {8 * time.Hour, 40, ""},
	}
	for _, s := range steps {
		got := ""
		for _, a := range tr.Update(t0.Add(s.at), []Reading{reading("disk", s.v, r, "x")}) {
			got += a.Level.String()
		}
		if got != s.want {
			t.Fatalf("at %v value %v: got %q, want %q", s.at, s.v, got, s.want)
		}
	}
	if len(tr.Entries) != 0 {
		t.Fatalf("left over: %v", tr.Entries)
	}
}

func TestFailedSourcesPreserveAlertsAndTimers(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var unit, bottleneck Tracker
	t0 := time.Unix(0, 0)
	unitReading := reading("unit:service", 1, eventRule, "service failed")
	bottleneckReading := reading("bottleneck", 6, r, "job is slow")
	unit.UpdateSources(t0, []Reading{unitReading}, []string{"unit:"}, false)
	bottleneck.UpdateSources(t0, []Reading{bottleneckReading}, []string{"bottleneck"}, false)
	unit.UpdateSources(t0.Add(30*time.Second), []Reading{unitReading}, []string{"unit:"}, false)
	bottleneck.UpdateSources(t0.Add(30*time.Second), []Reading{bottleneckReading}, []string{"bottleneck"}, false)
	for _, s := range []struct {
		tracker *Tracker
		key     string
		prefix  string
	}{{&unit, "unit:service", "unit:"}, {&bottleneck, "bottleneck", "bottleneck"}} {
		if s.tracker.Entries[s.key].Sent == OK {
			t.Fatalf("%s did not alert before failure", s.key)
		}
		if alerts := s.tracker.UpdateSources(t0.Add(time.Hour+30*time.Second), nil, nil, false); len(alerts) != 0 {
			t.Fatalf("failed %s source changed alert: %+v", s.key, alerts)
		}
		if s.tracker.Entries[s.key] == nil || s.tracker.Entries[s.key].Sent == OK {
			t.Fatalf("failed %s source cleared alert", s.key)
		}
		if alerts := s.tracker.UpdateSources(t0.Add(time.Hour+45*time.Second), []Reading{{Key: s.key, Value: 0, Level: OK, rule: r}}, []string{s.prefix}, false); len(alerts) != 0 {
			t.Fatalf("%s source emitted premature recovery: %+v", s.key, alerts)
		}
	}
}

func TestFailedSourceReturnsStillBadWithoutRepeating(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	rd := reading("sensor:x", 6, r, "x")
	tr.UpdateSources(t0, []Reading{rd}, []string{"sensor:"}, false)
	if a := tr.UpdateSources(t0.Add(30*time.Second), []Reading{rd}, []string{"sensor:"}, false); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("initial alert: %+v", a)
	}
	if a := tr.UpdateSources(t0.Add(time.Hour+30*time.Second), nil, nil, false); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateSources(t0.Add(time.Hour+45*time.Second), []Reading{rd}, []string{"sensor:"}, false); len(a) != 0 {
		t.Fatalf("still-bad source repeated alert: %+v", a)
	}
}

func TestFailedSourceReturnsClearedAfterHour(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	rd := reading("sensor:x", 6, r, "x")
	tr.UpdateSources(t0, []Reading{rd}, []string{"sensor:"}, false)
	tr.UpdateSources(t0.Add(30*time.Second), []Reading{rd}, []string{"sensor:"}, false)
	if a := tr.UpdateSources(t0.Add(time.Hour+30*time.Second), nil, nil, false); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	cleared := reading("sensor:x", 0, r, "x")
	if a := tr.UpdateSources(t0.Add(time.Hour+45*time.Second), []Reading{cleared}, []string{"sensor:"}, false); len(a) != 0 {
		t.Fatalf("premature recovery: %+v", a)
	}
	if a := tr.UpdateSources(t0.Add(time.Hour+75*time.Second), []Reading{cleared}, []string{"sensor:"}, false); len(a) != 1 || a[0].Level != OK {
		t.Fatalf("recovery after hold: %+v", a)
	}
}

func TestFailedSourcePreservesPendingTimer(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	rd := reading("sensor:x", 6, r, "x")
	tr.UpdateSources(t0, []Reading{rd}, []string{"sensor:"}, false)
	if a := tr.UpdateSources(t0.Add(20*time.Second), nil, nil, false); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateSources(t0.Add(30*time.Second), []Reading{rd}, []string{"sensor:"}, false); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("pending timer was changed by outage: %+v", a)
	}
}

func TestWarningHoldCrossesCriticalFluctuationsAndCriticalStepsDown(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	for _, s := range []struct {
		sec  int
		v    float64
		want []Level
	}{{0, 9, nil}, {15, 11, nil}, {30, 9, []Level{Warning}}, {45, 11, nil}, {60, 11, nil}, {75, 11, []Level{Critical}}, {90, 6, nil}, {105, 11, nil}, {120, 6, nil}, {150, 6, []Level{Warning}}} {
		a := tr.Update(t0.Add(time.Duration(s.sec)*time.Second), []Reading{reading("x", s.v, r, "x")})
		if len(a) != len(s.want) || (len(a) > 0 && a[0].Level != s.want[0]) {
			t.Fatalf("at %d: %+v", s.sec, a)
		}
	}
}

func TestHeldWarningFiresBeforeCriticalHold(t *testing.T) {
	r := Rule{Warn: 90, Crit: 95, Clear: 85, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	for _, s := range []struct {
		at   time.Duration
		v    float64
		want Level
	}{{0, 96, OK}, {15 * time.Second, 94, OK}, {30 * time.Second, 96, Warning}} {
		a := tr.Update(t0.Add(s.at), []Reading{reading("memory", s.v, r, "memory")})
		if s.want == OK && len(a) != 0 {
			t.Fatalf("at %s: unexpected alerts %+v", s.at, a)
		}
		if s.want != OK && (len(a) != 1 || a[0].Level != s.want) {
			t.Fatalf("at %s: got %+v, want %s", s.at, a, s.want)
		}
	}
}

func TestCriticalStepsDownBelowWarningAndDiskUsesHysteresis(t *testing.T) {
	t.Run("below warning", func(t *testing.T) {
		r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
		var tr Tracker
		t0 := time.Unix(0, 0)
		tr.Update(t0, []Reading{reading("x", 11, r, "x")})
		if a := tr.Update(t0.Add(30*time.Second), []Reading{reading("x", 11, r, "x")}); len(a) != 1 || a[0].Level != Critical {
			t.Fatalf("critical alert: %+v", a)
		}
		tr.Update(t0.Add(45*time.Second), []Reading{reading("x", 4, r, "x")})
		if a := tr.Update(t0.Add(75*time.Second), []Reading{reading("x", 4, r, "x")}); len(a) != 1 || a[0].Level != Warning {
			t.Fatalf("step down: %+v", a)
		}
		for _, s := range []struct {
			at time.Duration
			v  float64
		}{{90 * time.Second, 4}, {120 * time.Second, 1}, {135 * time.Second, 4}, {150 * time.Second, 1}} {
			if a := tr.Update(t0.Add(s.at), []Reading{reading("x", s.v, r, "x")}); len(a) != 0 {
				t.Fatalf("at %s value %.0f: unexpected alert %+v", s.at, s.v, a)
			}
		}
		if a := tr.Update(t0.Add(180*time.Second), []Reading{reading("x", 1, r, "x")}); len(a) != 1 || a[0].Level != OK {
			t.Fatalf("clear after hold: %+v", a)
		}
	})

	t.Run("disk hysteresis and warning reminder", func(t *testing.T) {
		r := Rule{Warn: 85, Crit: 95, Clear: 82}
		var tr Tracker
		t0 := time.Unix(0, 0)
		if a := tr.Update(t0, []Reading{reading("disk", 96, r, "disk")}); len(a) != 1 || a[0].Level != Critical {
			t.Fatalf("critical alert: %+v", a)
		}
		for _, s := range []struct {
			at time.Duration
			v  float64
		}{{time.Minute, 94}, {2 * time.Minute, 96}, {3 * time.Minute, 94}} {
			if a := tr.Update(t0.Add(s.at), []Reading{reading("disk", s.v, r, "disk")}); len(a) != 0 {
				t.Fatalf("at %s: premature step down %+v", s.at, a)
			}
		}
		if a := tr.Update(t0.Add(8*time.Minute), []Reading{reading("disk", 94, r, "disk")}); len(a) != 1 || a[0].Level != Warning {
			t.Fatalf("step down after hysteresis: %+v", a)
		}
		if a := tr.Update(t0.Add(remind+8*time.Minute), []Reading{reading("disk", 94, r, "disk")}); len(a) != 1 || a[0].Level != Warning || !a[0].Repeat {
			t.Fatalf("warning reminder: %+v", a)
		}
	})
}

func TestBottleneckReplacementSurvivesEmptyIdentityRounds(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	for _, s := range []struct {
		at   time.Duration
		id   string
		now  bool
		want string
	}{{0, "A", true, ""}, {5 * time.Minute, "A", true, "A"}, {5*time.Minute + 15*time.Second, "", false, ""}, {5*time.Minute + 30*time.Second, "A", true, ""}, {5*time.Minute + 45*time.Second, "", false, ""}, {6 * time.Minute, "B", true, ""}, {11 * time.Minute, "B", true, "B"}} {
		a := tr.Update(t0.Add(s.at), []Reading{Bottleneck(s.now, "job", s.id)})
		if s.want == "" {
			if len(a) != 0 {
				t.Fatalf("at %s identity %q: unexpected alerts %+v", s.at, s.id, a)
			}
			continue
		}
		if len(a) != 1 || a[0].Level != Warning || tr.Entries["bottleneck"].Identity != s.want {
			t.Fatalf("at %s identity %q: alerts %+v, stored identity %q", s.at, s.id, a, tr.Entries["bottleneck"].Identity)
		}
	}
}

func TestOldStateKeepsPendingHoldAndOpenAlert(t *testing.T) {
	r := Rule{Warn: 85, Crit: 95, Clear: 82, Hold: 30 * time.Second}
	t0 := time.Unix(1_700_000_000, 0)
	var pending Tracker
	if err := json.Unmarshal([]byte(`{"entries":{"disk":{"sent":"ok","sent_at":"2023-11-14T22:13:20Z","pending":"warning","pended_at":"2023-11-14T22:13:20Z","text":"disk"}}}`), &pending); err != nil {
		t.Fatal(err)
	}
	if a := pending.Update(t0.Add(20*time.Second), []Reading{reading("disk", 90, r, "disk")}); len(a) != 0 {
		t.Fatalf("pending alert fired early: %+v", a)
	}
	if a := pending.Update(t0.Add(30*time.Second), []Reading{reading("disk", 90, r, "disk")}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("pending hold restarted: %+v", a)
	}

	var open Tracker
	if err := json.Unmarshal([]byte(`{"entries":{"disk":{"sent":"critical","sent_at":"2023-11-14T22:13:20Z","pending":"critical","pended_at":"2023-11-14T22:13:20Z","text":"disk"}}}`), &open); err != nil {
		t.Fatal(err)
	}
	if a := open.Update(t0.Add(7*time.Hour), []Reading{reading("disk", 96, r, "disk")}); len(a) != 0 {
		t.Fatalf("old open alert repeated or recovered: %+v", a)
	}
	if open.Entries["disk"] == nil || open.Entries["disk"].Sent != Critical {
		t.Fatalf("old open alert was lost: %+v", open.Entries["disk"])
	}
}

func TestThresholdHoldsSurviveRestart(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	t0 := time.Unix(0, 0)
	var tr Tracker
	tr.Update(t0, []Reading{reading("x", 9, r, "x")})
	tr.Update(t0.Add(15*time.Second), []Reading{reading("x", 11, r, "x")})
	b, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &tr); err != nil {
		t.Fatal(err)
	}
	if a := tr.Update(t0.Add(30*time.Second), []Reading{reading("x", 9, r, "x")}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("restart during hold: %+v", a)
	}
}

func TestTrackerOldJSONLoads(t *testing.T) {
	var tr Tracker
	if err := json.Unmarshal([]byte(`{"entries":{"disk":{"sent":"critical","sent_at":"2024-01-01T00:00:00Z","pending":"critical","pended_at":"2024-01-01T00:00:00Z","text":"disk"}}}`), &tr); err != nil {
		t.Fatal(err)
	}
	if len(tr.Update(time.Now(), []Reading{reading("disk", 96, Rule{Warn: 85, Crit: 95, Clear: 82, Hold: 30 * time.Second}, "disk")})) != 0 {
		t.Fatal("restart repeated alert")
	}
}

func TestFailedMountSourcesPreserveAlertsAndTimers(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	t0 := time.Unix(0, 0)
	var tr Tracker
	rd := reading("disk:/mnt", 6, r, "disk")
	if a := tr.UpdateResult(t0, Result{Readings: []Reading{rd}, Sources: map[string]bool{"disk:*": true}}); len(a) != 0 {
		t.Fatalf("early alert: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(20*time.Second), Result{Sources: map[string]bool{"disk:*": true, "disk:/mnt": false}}); len(a) != 0 {
		t.Fatalf("failed stat changed timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(25*time.Second), Result{Sources: map[string]bool{"disk:*": false, "inodes:*": false}}); len(a) != 0 {
		t.Fatalf("failed mount list changed timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(30*time.Second), Result{Readings: []Reading{rd}, Sources: map[string]bool{"disk:*": true, "disk:/mnt": true}}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("failed stat restarted timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(time.Minute), Result{Sources: map[string]bool{"disk:*": false, "inodes:*": false}}); len(a) != 0 {
		t.Fatalf("failed mount list changed alert: %+v", a)
	}
	if tr.Entries["disk:/mnt"] == nil || tr.Entries["disk:/mnt"].Sent != Warning {
		t.Fatal("failed mount list cleared alert")
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute), Result{Sources: map[string]bool{"disk:*": true, "inodes:*": true}}); len(a) != 1 || a[0].Level != OK || a[0].Key != "disk:/mnt" {
		t.Fatalf("readable list did not clear gone mount: %+v", a)
	}
}

func TestReadResultSourceStatusOverridesCompleteMountList(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	r := Rule{Warn: 5, Crit: 10, Clear: 2}
	tr.Update(t0, []Reading{reading("disk:/failed", 6, r, "failed"), reading("disk:/gone", 6, r, "gone")})
	a := tr.UpdateResult(t0.Add(time.Second), Result{Sources: map[string]bool{
		"disk:*": true, "inodes:*": true, "disk:/failed": false,
	}})
	if len(a) != 1 || a[0].Key != "disk:/gone" || a[0].Level != OK {
		t.Fatalf("mount list result: %+v", a)
	}
	if tr.Entries["disk:/failed"] == nil || tr.Entries["disk:/failed"].Sent == OK {
		t.Fatal("failed stat cleared its alert")
	}
}

func TestBottleneckReplacementGetsNewHold(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	for _, s := range []struct {
		at   time.Duration
		id   string
		want bool
	}{{0, "session:1", false}, {5 * time.Minute, "session:1", true}, {5*time.Minute + 15*time.Second, "session:2", false}, {10*time.Minute + 14*time.Second, "session:2", false}, {10*time.Minute + 15*time.Second, "session:2", true}} {
		a := tr.Update(t0.Add(s.at), []Reading{Bottleneck(true, "job", s.id)})
		if (len(a) != 0) != s.want {
			t.Fatalf("at %s identity %s: %+v", s.at, s.id, a)
		}
	}
}

func TestReminderIsNotForACulpritThatJustCame(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.Update(t0, []Reading{Bottleneck(true, "job a", "a")})
	if a := tr.Update(t0.Add(5*time.Minute), []Reading{Bottleneck(true, "job a", "a")}); len(a) != 1 {
		t.Fatalf("%+v", a)
	}
	late := t0.Add(7 * time.Hour)
	if a := tr.Update(late, []Reading{Bottleneck(true, "job b", "b")}); len(a) != 0 {
		t.Fatalf("said at once: %+v", a)
	}
	if a := tr.Update(late.Add(5*time.Minute), []Reading{Bottleneck(true, "job b", "b")}); len(a) != 1 || a[0].Repeat || a[0].Text != "job b" {
		t.Fatalf("%+v", a)
	}
}

func TestVanishedReadingResolves(t *testing.T) {
	var tr Tracker
	now := time.Unix(0, 0)
	if a := tr.Update(now, []Reading{reading("unit:x", 1, eventRule, "service x has failed")}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("%+v", a)
	}
	if a := tr.Update(now, nil); len(a) != 1 || a[0].Level != OK {
		t.Fatalf("%+v", a)
	}
}

// UpdateSources keeps alerts from sources that could not be read this round.
// Prefixes identify groups such as disk:, pressure: and unit:.
func (t *Tracker) UpdateSources(now time.Time, readings []Reading, successful []string, complete bool) []Alert {
	sources := make(map[string]bool, len(successful))
	for _, source := range successful {
		sources[source] = true
	}
	return t.UpdateResult(now, Result{Readings: readings, Sources: sources, Complete: complete})
}

func TestBriefCalmDipDoesNotResetPendingBottleneckHold(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.Update(t0, []Reading{Bottleneck(true, "job a", "a")})
	if a := tr.Update(t0.Add(4*time.Minute), []Reading{Bottleneck(false, "calm")}); len(a) != 0 {
		t.Fatalf("calm dip alerted: %+v", a)
	}
	if a := tr.Update(t0.Add(4*time.Minute+15*time.Second), []Reading{Bottleneck(true, "job a", "a")}); len(a) != 0 {
		t.Fatalf("resumed too early: %+v", a)
	}
	if a := tr.Update(t0.Add(5*time.Minute), []Reading{Bottleneck(true, "job a", "a")}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("dip delayed the alert: %+v", a)
	}
}

func TestFlappingBottleneckStaysQuiet(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	for i := 0; i <= 20; i++ {
		at := t0.Add(time.Duration(i) * time.Minute)
		bad := i%2 == 0
		if a := tr.Update(at, []Reading{Bottleneck(bad, "job a", "a")}); len(a) != 0 {
			t.Fatalf("flapping alerted at %s: %+v", at.Sub(t0), a)
		}
	}
}

func TestLongReaderOutageRestartsPendingBottleneckHold(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.UpdateResult(t0, Result{Readings: []Reading{Bottleneck(true, "job a", "a")}, Sources: map[string]bool{"bottleneck": true}})
	if a := tr.UpdateResult(t0.Add(time.Hour), Result{Sources: map[string]bool{"bottleneck": true}, Readings: []Reading{Bottleneck(true, "job a", "a")}}); len(a) != 0 {
		t.Fatalf("alerted from an old sample: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(time.Hour+5*time.Minute), Result{Sources: map[string]bool{"bottleneck": true}, Readings: []Reading{Bottleneck(true, "job a", "a")}}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("hold did not restart: %+v", a)
	}
}

func TestLongReaderOutageWhileWarningOpenRestartsEscalation(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.UpdateResult(t0, Result{Readings: []Reading{reading("x", 6, r, "x")}, Sources: map[string]bool{"sensor:": true}})
	if a := tr.UpdateResult(t0.Add(30*time.Second), Result{Readings: []Reading{reading("x", 6, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("initial alert: %+v", a)
	}
	tr.UpdateResult(t0.Add(45*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}})
	if a := tr.UpdateResult(t0.Add(2*time.Minute), Result{Sources: map[string]bool{"sensor:": false}}); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute+15*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 0 {
		t.Fatalf("escalated from a stale timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute+45*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("escalation hold did not restart: %+v", a)
	}
}

func TestLongReaderOutageWhileCriticalOpenRestartsRecovery(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.UpdateResult(t0, Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}})
	if a := tr.UpdateResult(t0.Add(30*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("initial alert: %+v", a)
	}
	tr.UpdateResult(t0.Add(45*time.Second), Result{Readings: []Reading{reading("x", 6, r, "x")}, Sources: map[string]bool{"sensor:": true}})
	if a := tr.UpdateResult(t0.Add(2*time.Minute), Result{Sources: map[string]bool{"sensor:": false}}); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute+15*time.Second), Result{Readings: []Reading{reading("x", 6, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 0 {
		t.Fatalf("stepped down from a stale timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute+45*time.Second), Result{Readings: []Reading{reading("x", 6, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("step down hold did not restart: %+v", a)
	}
}

func TestLongReaderOutageResetsDiskRecoveryTimer(t *testing.T) {
	var tr Tracker
	t0 := time.Unix(0, 0)
	if a := tr.UpdateResult(t0, Result{Readings: []Reading{reading("disk", 96, spaceRule, "disk")}, Sources: map[string]bool{"disk:*": true}}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("initial alert: %+v", a)
	}
	tr.UpdateResult(t0.Add(time.Minute), Result{Readings: []Reading{reading("disk", 94, spaceRule, "disk")}, Sources: map[string]bool{"disk:*": true}})
	if a := tr.UpdateResult(t0.Add(2*time.Minute), Result{Sources: map[string]bool{"disk:*": false}}); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(7*time.Minute), Result{Readings: []Reading{reading("disk", 94, spaceRule, "disk")}, Sources: map[string]bool{"disk:*": true}}); len(a) != 0 {
		t.Fatalf("stepped down from a stale timer: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(12*time.Minute), Result{Readings: []Reading{reading("disk", 94, spaceRule, "disk")}, Sources: map[string]bool{"disk:*": true}}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("step down hold did not restart: %+v", a)
	}
}

func TestLongReaderOutagePreservesOpenCriticalAlert(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.UpdateResult(t0, Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}})
	if a := tr.UpdateResult(t0.Add(30*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("initial alert: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute), Result{Sources: map[string]bool{"sensor:": false}}); len(a) != 0 {
		t.Fatalf("during outage: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(2*time.Minute+15*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 0 {
		t.Fatalf("open alert replayed after outage: %+v", a)
	}
	if a := tr.UpdateResult(t0.Add(remind+2*time.Minute+15*time.Second), Result{Readings: []Reading{reading("x", 11, r, "x")}, Sources: map[string]bool{"sensor:": true}}); len(a) != 1 || a[0].Level != Critical || !a[0].Repeat {
		t.Fatalf("open alert reminder: %+v", a)
	}
}

func TestSparseValidReadingsKeepEscalationHold(t *testing.T) {
	r := Rule{Warn: 5, Crit: 10, Clear: 2, Hold: 30 * time.Second}
	var tr Tracker
	t0 := time.Unix(0, 0)
	tr.Update(t0, []Reading{reading("x", 6, r, "x")})
	if a := tr.Update(t0.Add(30*time.Second), []Reading{reading("x", 6, r, "x")}); len(a) != 1 || a[0].Level != Warning {
		t.Fatalf("initial alert: %+v", a)
	}
	tr.Update(t0.Add(45*time.Second), []Reading{reading("x", 11, r, "x")})
	if a := tr.Update(t0.Add(2*time.Minute+30*time.Second), []Reading{reading("x", 11, r, "x")}); len(a) != 1 || a[0].Level != Critical {
		t.Fatalf("sparse reading dropped escalation hold: %+v", a)
	}
}
