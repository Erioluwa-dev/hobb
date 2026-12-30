// Package health reads the machine's vital signs and turns them into alerts
// that fire once, hold through noise, and say when they are over.
package health

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Level int

const (
	OK Level = iota
	Warning
	Critical
)

func (l Level) String() string { return [...]string{"ok", "warning", "critical"}[l] }

func (l Level) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

func (l *Level) UnmarshalText(b []byte) error {
	for _, k := range []Level{OK, Warning, Critical} {
		if k.String() == string(b) {
			*l = k
			return nil
		}
	}
	return fmt.Errorf("unknown level %q", b)
}

// Reading is one vital sign. Higher is worse.
type Reading struct {
	Key      string  `json:"key"`
	Value    float64 `json:"value"`
	Text     string  `json:"text"`
	Level    Level   `json:"level"`
	Identity string  `json:"identity,omitempty"`

	rule Rule
}

// Result records which sensors were read, including sensors with no alert.
// False means the reader failed; a successful wildcard covers missing items.
type Result struct {
	Readings []Reading
	Sources  map[string]bool
	Complete bool

	// What was read on the way, for those who keep numbers.
	Disks   []Disk
	Kills   uint64   // out-of-memory kills since boot
	CPUWait *float64 // percentage of the last minute in which work waited for CPU
}

// Disk is one device, under the first place it is mounted at.
type Disk struct {
	Mount      string
	Size, Free uint64 // bytes this user could fill, and still can
}

// Rule says when a reading is bad. Clear sits below Warn so a value hovering
// at the line does not flap; Hold is how long a level must last to count.
type Rule struct {
	Warn, Crit, Clear float64
	Hold              time.Duration
}

var (
	spaceRule = Rule{Warn: 85, Crit: 95, Clear: 82}
	memRule   = Rule{Warn: 90, Crit: 95, Clear: 85, Hold: 30 * time.Second}
	// Pressure is the share of time work stood still, so a machine that is
	// merely busy stays quiet.
	memPSI = Rule{Warn: 5, Crit: 20, Clear: 2, Hold: 30 * time.Second}
	ioPSI  = Rule{Warn: 25, Crit: 60, Clear: 15, Hold: 2 * time.Minute}
	cpuPSI = Rule{Warn: 80, Crit: 1000, Clear: 60, Hold: 10 * time.Minute}
	// An event is bad at once and over as soon as it is gone.
	eventRule = Rule{Warn: 1, Crit: 1, Clear: 0.5}
)

func reading(key string, v float64, r Rule, text string) Reading {
	return Reading{Key: key, Value: v, Text: text, Level: r.level(v), rule: r}
}

func (r Rule) level(v float64) Level {
	switch {
	case v >= r.Crit:
		return Critical
	case v >= r.Warn:
		return Warning
	}
	return OK
}

// Bottleneck is a reading that must last five minutes to count, both ways: a
// build that is slow for a moment is not worth a message.
func Bottleneck(now bool, text string, identity ...string) Reading {
	v := 0.0
	if now {
		v = 1
	}
	r := reading("bottleneck", v, Rule{Warn: 1, Crit: 1000, Clear: 0.5, Hold: 5 * time.Minute}, text)
	if len(identity) > 0 {
		r.Identity = identity[0]
	}
	return r
}

type Alert struct {
	Time  time.Time `json:"time"`
	Type  string    `json:"type"` // always "alert"
	Key   string    `json:"key"`
	Level Level     `json:"level"` // ok means resolved
	Text  string    `json:"text"`
	// Repeat marks a reminder of an alert that is still true.
	Repeat bool `json:"repeat,omitempty"`
}

// remind is how often a continuing alert is said again.
const remind = 6 * time.Hour

type entry struct {
	Sent      Level     `json:"sent"`
	SentAt    time.Time `json:"sent_at"`
	Pending   Level     `json:"pending"`
	PendedAt  time.Time `json:"pended_at"`
	Text      string    `json:"text"`
	WarnAt    time.Time `json:"warn_at,omitempty"`
	CritAt    time.Time `json:"crit_at,omitempty"`
	LowerAt   time.Time `json:"lower_at,omitempty"`
	CalmAt    time.Time `json:"calm_at,omitempty"`
	LastRead  time.Time `json:"last_read,omitempty"`
	FailedAt  time.Time `json:"failed_at,omitempty"`
	Identity  string    `json:"identity,omitempty"`
	Candidate string    `json:"candidate_identity,omitempty"`
	TimersSet bool      `json:"timers_set,omitempty"`
}

// Tracker remembers what was already said. Its fields are saved between runs,
// so a restart does not repeat every open alert.
type Tracker struct {
	Entries map[string]*entry `json:"entries"`
	OOM     uint64            `json:"oom_kills"`
	Boot    int64             `json:"boot"`
}

// Update returns the alerts worth sending now.
func (t *Tracker) Update(now time.Time, readings []Reading) []Alert {
	return t.UpdateResult(now, Result{Readings: readings, Complete: true})
}

// UpdateResult keeps alerts from sensors whose readers failed this round.
func (t *Tracker) UpdateResult(now time.Time, result Result) []Alert {
	if t.Entries == nil {
		t.Entries = map[string]*entry{}
	}
	var out []Alert
	seen := map[string]bool{}
	for _, r := range result.Readings {
		seen[r.Key] = true
		e := t.Entries[r.Key]
		if e == nil {
			if r.rule.level(r.Value) == OK {
				continue
			}
			e = &entry{}
			t.Entries[r.Key] = e
		}
		migrateEntry(e, now)
		restartLongPending(e, r, now)
		newIdentity := trackIdentity(e, r)
		trackThresholds(e, r, now)
		level, lowerHeld := stableLevel(e, r, now)
		if level != e.Pending {
			e.Pending, e.PendedAt = level, now
		}
		e.Text = r.Text
		if shouldAlert(e, r, level, newIdentity, lowerHeld, now) {
			out = append(out, Alert{Time: now, Type: "alert", Key: r.Key, Level: level, Text: r.Text})
			e.Sent, e.SentAt = level, now
			if r.Identity != "" {
				e.Identity = r.Identity
			}
			e.Candidate = ""
		} else if level == e.Sent && e.Sent != OK && !newIdentity && now.Sub(e.SentAt) >= remind && reminderStillApplies(e, r) {
			out = append(out, Alert{Time: now, Type: "alert", Key: r.Key, Level: level, Text: r.Text, Repeat: true})
			e.SentAt = now
		}
		if e.Sent == OK && e.Pending == OK && e.WarnAt.IsZero() && e.CritAt.IsZero() {
			delete(t.Entries, r.Key)
		}
	}
	// A failed unit or a mount that vanished has no reading left to clear it.
	for key, e := range t.Entries {
		if seen[key] {
			continue
		}
		if !sourceOK(key, result) {
			e.FailedAt = now
			continue
		}
		if e.Sent != OK {
			out = append(out, Alert{Time: now, Type: "alert", Key: key, Level: OK, Text: "over: " + e.Text})
		}
		delete(t.Entries, key)
	}
	slices.SortFunc(out, func(a, b Alert) int { return cmp.Or(cmp.Compare(b.Level, a.Level), cmp.Compare(a.Key, b.Key)) })
	return out
}

func migrateEntry(e *entry, now time.Time) {
	if e.TimersSet {
		return
	}
	e.TimersSet = true
	// Older state stored only the start of its pending level.
	if e.Pending > e.Sent && !e.PendedAt.IsZero() {
		e.WarnAt = e.PendedAt
		if e.Pending == Critical {
			e.CritAt = e.PendedAt
		}
	}
	if e.Sent != OK {
		if e.WarnAt.IsZero() {
			e.WarnAt = e.SentAt
		}
		if e.Sent == Critical && e.CritAt.IsZero() {
			e.CritAt = e.SentAt
		}
		// The first round after loading an old alert must not remind again.
		e.SentAt = now
	}
}

func restartLongPending(e *entry, r Reading, now time.Time) {
	hold := max(r.rule.Hold, stepDownHold(r.rule))
	long := !e.LastRead.IsZero() && hold > 0 && now.Sub(e.LastRead) > hold
	failed := !e.FailedAt.IsZero() && e.FailedAt.After(e.LastRead)
	oldLong := !e.LastRead.IsZero() && r.rule.Hold > 0 && now.Sub(e.LastRead) > r.rule.Hold
	if (e.Sent == OK && oldLong) || (long && failed) {
		e.WarnAt, e.CritAt, e.LowerAt, e.CalmAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		e.Pending, e.PendedAt = OK, now
	}
	e.LastRead = now
	e.FailedAt = time.Time{}
}

func trackIdentity(e *entry, r Reading) bool {
	if r.Identity == "" {
		e.Candidate = ""
		return false
	}
	if e.Identity == "" && e.Sent != OK {
		// Adopt an identity for an alert written before identities were stored.
		e.Identity = r.Identity
	}
	if r.Identity == e.Identity {
		e.Candidate = ""
		return false
	}
	if e.Candidate != r.Identity {
		e.Candidate = r.Identity
		// A new culprit is news only once it lasts. Before anything was said the
		// trouble itself counts, or culprits taking turns would never be heard of.
		if e.Sent != OK {
			e.WarnAt, e.CritAt, e.LowerAt = time.Time{}, time.Time{}, time.Time{}
		}
	}
	return true
}

// warnDip is how long a calm stretch must last to undo a pending warning.
// A single short dip is ignored so it cannot silence a lasting problem.
const warnDip = 30 * time.Second

func trackThresholds(e *entry, r Reading, now time.Time) {
	dip := min(r.rule.Hold, warnDip)
	if r.Value >= r.rule.Warn {
		if !e.CalmAt.IsZero() && now.Sub(e.CalmAt) >= dip {
			e.WarnAt = time.Time{}
		}
		e.CalmAt = time.Time{}
		if e.WarnAt.IsZero() {
			e.WarnAt = now
		}
	} else if !e.WarnAt.IsZero() {
		if e.CalmAt.IsZero() {
			e.CalmAt = now
		}
		if now.Sub(e.CalmAt) >= dip {
			e.WarnAt = time.Time{}
			e.CalmAt = time.Time{}
		}
	} else {
		e.CalmAt = time.Time{}
	}
	if r.Value >= r.rule.Crit {
		if e.CritAt.IsZero() {
			e.CritAt = now
		}
	} else {
		e.CritAt = time.Time{}
	}
}

func stableLevel(e *entry, r Reading, now time.Time) (Level, bool) {
	level := r.rule.level(r.Value)
	warnHeld := isHeld(now, e.WarnAt, r.rule.Hold)
	critHeld := isHeld(now, e.CritAt, r.rule.Hold)
	if level == Critical && e.Sent != Critical && !critHeld && warnHeld {
		level = Warning
	}

	if e.Sent == Critical && r.Value < r.rule.Crit {
		if e.LowerAt.IsZero() {
			e.LowerAt = now
		}
		if !isHeld(now, e.LowerAt, stepDownHold(r.rule)) {
			return Critical, false
		}
		if r.Value <= r.rule.Clear {
			return OK, true
		}
		return Warning, true
	}
	if r.Value >= r.rule.Crit {
		e.LowerAt = time.Time{}
	}
	if e.Sent == Warning && level == OK && r.Value > r.rule.Clear {
		return Warning, false
	}
	return level, false
}

func shouldAlert(e *entry, r Reading, level Level, newIdentity, lowerHeld bool, now time.Time) bool {
	if level == e.Sent && !newIdentity {
		return false
	}
	if level == Warning {
		return lowerHeld || isHeld(now, e.WarnAt, r.rule.Hold)
	}
	if level == Critical {
		return isHeld(now, e.CritAt, r.rule.Hold)
	}
	if lowerHeld {
		return true
	}
	return now.Sub(e.PendedAt) >= r.rule.Hold
}

func reminderStillApplies(e *entry, r Reading) bool {
	if e.Sent == Critical {
		return r.Value >= r.rule.Crit
	}
	return e.Sent == Warning && r.Value > r.rule.Clear
}

func isHeld(now, since time.Time, hold time.Duration) bool {
	return !since.IsZero() && now.Sub(since) >= hold
}

func stepDownHold(r Rule) time.Duration {
	if r.Hold == 0 && r.Crit > r.Warn {
		return 5 * time.Minute
	}
	return r.Hold
}

func sourceOK(key string, result Result) bool {
	if result.Complete {
		return true
	}
	if ok, found := result.Sources[key]; found {
		return ok
	}
	longest, status := -1, false
	for source, ok := range result.Sources {
		prefix := source
		if strings.HasSuffix(source, "*") {
			prefix = strings.TrimSuffix(source, "*")
		} else if !strings.HasSuffix(source, ":") {
			continue
		}
		if len(prefix) > longest && strings.HasPrefix(key, prefix) {
			longest, status = len(prefix), ok
		}
	}
	return longest >= 0 && status
}
