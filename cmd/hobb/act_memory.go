package main

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/oom"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const (
	killOverlap = time.Minute      // looked at again, so none slips between looks
	killsKept   = 4096             // handled kills remembered
	killsSaved  = 10 * time.Minute // longest a later look goes unsaved
	ownerLooks  = 4                // earlier reports that say whose a dead pid was
)

// memoryDuty tells a session that the kernel killed something of its for
// memory, so that it does not run the same again.
type memoryDuty struct {
	since  func(time.Time) ([]oom.Kill, error)
	state  string // file that keeps what must outlive a restart
	seen   killsSeen
	saved  time.Time // when this watcher last saved seen
	comm   func(int32) string
	owners []map[int32]owner // newest last
}

// owner is what a look knew of a pid: the number alone may since have been
// reused by another program.
type owner struct{ session, program string }

type killsSeen struct {
	First time.Time `json:"first"` // when a watcher first looked
	Last  time.Time `json:"last"`  // the last look that read the log
	Done  []string  `json:"done"`  // boot and sequence of each kill handled
}

func newMemoryDuty(state string) *memoryDuty {
	d := &memoryDuty{since: oom.System().Since, comm: programName, state: state}
	// An unreadable history starts over, from now.
	if err := loadJSON(state, &d.seen); err != nil {
		d.seen = killsSeen{}
	}
	return d
}

func (d *memoryDuty) round(a *actor, s sight) {
	now := a.now()
	if d.seen.First.IsZero() {
		d.seen.First, d.seen.Last = now, now
	}
	from := d.seen.Last.Add(-killOverlap)
	if from.Before(d.seen.First) {
		from = d.seen.First
	}
	kills, err := d.since(from)
	a.fail("memory kills not read", err)
	handled := false
	for _, k := range kills {
		key := k.Key()
		if !slices.Contains(d.seen.Done, key) {
			d.seen.Done = append(d.seen.Done, key)
			d.handle(a, k, key)
			handled = true
		}
	}
	d.seen.Done = d.seen.Done[max(0, len(d.seen.Done)-killsKept):]
	if err == nil {
		d.seen.Last = now
	}
	d.remember(s)
	// Only the time of the last look changes otherwise, and Done keeps a
	// restart that starts from an older one from telling a kill again.
	if !a.dry && (handled || d.saved.IsZero() || now.Sub(d.saved) >= killsSaved) {
		b, err := json.Marshal(d.seen)
		if err == nil {
			err = home.Write(d.state, b)
		}
		if err == nil {
			d.saved = now
		}
		a.fail("memory kills already told are not saved", err)
	}
}

func (d *memoryDuty) remember(s sight) {
	if !s.ok {
		return
	}
	sessions := map[int32]string{}
	for _, se := range s.report.Sessions {
		for _, pid := range append([]int32{se.Pid}, se.Members()...) {
			sessions[pid] = se.ID
		}
		for _, j := range se.Jobs {
			sessions[j.Pid] = se.ID
		}
	}
	for _, u := range s.report.Uses {
		if id, ok := sessions[u.Job]; ok && u.Job != 0 {
			sessions[u.Pid] = id
		}
	}
	owners := map[int32]owner{}
	for pid, id := range sessions {
		if program := d.comm(pid); program != "" {
			owners[pid] = owner{id, short(program)}
		}
	}
	d.owners = append(d.owners, owners)
	d.owners = d.owners[max(0, len(d.owners)-ownerLooks):]
}

// short is as much of a program's name as the kernel keeps.
func short(program string) string { return program[:min(len(program), 15)] }

func (d *memoryDuty) handle(a *actor, k oom.Kill, key string) {
	session, inScope := scope.Session(k.Group)
	for i := len(d.owners) - 1; i >= 0 && session == ""; i-- {
		if o, ok := d.owners[i][int32(k.Pid)]; ok && o.program == short(k.Program) {
			session = o.session
		}
	}
	// The program chose its name, so only what prints is passed on.
	program := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, k.Program)
	what := fmt.Sprintf("the kernel killed %s, which held %s of memory, because %s", program, gigabytes(k.RSS), ranOut(k))
	switch {
	case testGroup(k.Group, inScope):
		a.record("told", "", what+". It was a test of hobb's own; nobody was told")
	case session == "":
		a.record("told", "", what+". It was in no session hobb knows; nobody was told")
	default:
		text := what + ". Run it smaller (fewer threads or workers, lower resolution, in parts), not the same way again."
		a.record("told", session, text)
		a.tellOnce(session, key, text)
	}
}

// testGroup says a cgroup is one hobb's tests make: heavy jobs of real
// sessions are all in scope.Slice.
func testGroup(group string, hobbScope bool) bool {
	parts := strings.Split(group, "/")
	return hobbScope && !slices.Contains(parts, scope.Slice) ||
		slices.ContainsFunc(parts, func(p string) bool {
			return p != scope.Slice && strings.HasSuffix(p, ".slice") &&
				strings.HasPrefix(p, "hobb")
		})
}

func ranOut(k oom.Kill) string {
	if k.Limit == "" || k.Limit == "/" {
		return "the whole machine ran out"
	}
	if path.Base(k.Limit) == scope.Slice {
		return "the memory cap that all heavy jobs share ran out"
	}
	if _, own := scope.Session(k.Limit); own || k.Limit == k.Group {
		return "the job's own memory cap ran out"
	}
	return "the memory cap of " + path.Base(k.Limit) + " ran out"
}

func gigabytes(b uint64) string {
	if b < 1<<30 {
		return fmt.Sprintf("%d MB", b>>20)
	}
	return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
}
