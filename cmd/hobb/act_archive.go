package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/health"
)

const (
	archiveDefault = 12 * time.Hour
	// archiveEvery is also how long after the start the first call waits.
	archiveEvery = 10 * time.Minute
	// archiveUrgent is the shortest time between calls while memory is critical.
	archiveUrgent = 2 * time.Minute
)

// archiveDuty stops the sessions unused for after; `claude --resume` brings
// one back. internal/autoarchive decides which.
//
// It runs inside the watch loop. A call is bounded: at most
// autoarchive.MaxPerCall sessions, and each of their processes gets a few
// seconds to end before it is killed.
type archiveDuty struct {
	after          time.Duration
	run            func(time.Duration) ([]autoarchive.Result, error)
	look           func(time.Duration) (autoarchive.Look, error)
	started, asked time.Time
	said           map[string]bool // sessions a dry run has named
}

// newArchiveDuty is nil when after is 0, which turns archiving off.
func newArchiveDuty(after time.Duration) *archiveDuty {
	if after == 0 {
		return nil
	}
	return &archiveDuty{after: after, run: autoArchive, look: lookForArchive, said: map[string]bool{}}
}

func (d *archiveDuty) round(a *actor, s sight) {
	now := a.now()
	if d.started.IsZero() {
		d.started = now
	}
	critical := slices.ContainsFunc(s.readings, func(r health.Reading) bool {
		return r.Level == health.Critical && (r.Key == "memory" || r.Key == "pressure:memory")
	})
	since, wait := d.asked, archiveEvery
	if since.IsZero() {
		since = d.started
	}
	if critical {
		since, wait = d.asked, archiveUrgent // a zero time is long ago
	}
	if now.Sub(since) < wait {
		return
	}
	d.asked = now
	if a.dry {
		d.preview(a)
		return
	}
	done, err := d.run(d.after)
	a.fail("idle sessions not archived", err)
	for _, r := range done {
		a.record("archive", r.Session, "hobb archived "+archived(r.Cwd, r.Session, r.Freed, r.Reason))
		if r.LogErr != nil {
			a.fail("archived session not in the kill log", r.LogErr)
		}
	}
}

// preview names what run would stop, from the same rules, and stops nothing.
func (d *archiveDuty) preview(a *actor) {
	l, err := d.look(d.after)
	a.fail("idle sessions not looked at", err)
	if err != nil {
		return
	}
	type found struct {
		s   activity.Session
		why string
	}
	var would []found
	for _, s := range l.Report.Sessions {
		if ok, why := autoArchivable(l.Report, s, l.Facts, a.now(), d.after); ok && !d.said[s.ID] {
			would = append(would, found{s, why})
		}
	}
	slices.SortStableFunc(would, func(x, y found) int { return x.s.LastActive.Compare(*y.s.LastActive) })
	for _, f := range would[:min(len(would), autoarchive.MaxPerCall)] {
		d.said[f.s.ID] = true
		a.record("archive", f.s.ID, "would archive "+archived(f.s.Cwd, f.s.ID, f.s.Private, f.why))
	}
}

func archived(cwd, id string, freed uint64, why string) string {
	text := fmt.Sprintf("the session in %s: %s.", filepath.Base(cwd), strings.TrimPrefix(why, "archived by hobb: "))
	if freed > 0 {
		text += " That frees " + gigabytes(freed) + "."
	}
	return text + " Nothing is deleted; `claude --resume " + id + "` in that folder brings it back."
}
