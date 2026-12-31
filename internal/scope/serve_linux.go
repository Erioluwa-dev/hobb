package scope

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/label"
)

// An agent's sandbox keeps hobb run from the service manager and from writing
// the ledger, but not from being seen, nor from reading. So it asks by its own
// command line, `hobb run --outside <request> ...`; the watcher, which runs
// outside, queues for it and moves it into its scope; and it waits until it finds
// itself there.

const (
	// OutsideFlag marks a hobb run that waits for the watcher.
	OutsideFlag = "--outside"
	serveLock   = "serve.lock"
	serveEvery  = 2 * time.Second
	// unheard is how long the watcher may take to list a request.
	unheard    = 10 * time.Second
	awaitEvery = 250 * time.Millisecond
	mostAsked  = 4096 // bytes of a request
)

// plea is what is asked on the command line. It is another process's word, so
// nothing of it is used unchecked.
type plea struct {
	ID      string        `json:"id"`
	Session string        `json:"session"`
	Label   string        `json:"label,omitempty"`
	Memory  uint64        `json:"memory_bytes,omitempty"`
	Max     uint64        `json:"max_bytes,omitempty"`
	CPUs    int           `json:"cpus"`
	For     time.Duration `json:"for,omitempty"`
}

// answer tells a waiting process why it gets no place.
type answer struct {
	ID      string `json:"id"`
	Pid     int32  `json:"pid"`
	Start   uint64 `json:"start_ticks"`
	Refused bool   `json:"refused,omitempty"` // it must not run; else it runs as it is
	Why     string `json:"why"`
}

// Outside is what to put after OutsideFlag for r, if a watcher is there to see it.
func (e Entrance) Outside(r Request) (string, bool) {
	file, err := home.File(serveLock)
	if err != nil || !Valid(r.Session) {
		return "", false
	}
	f, err := os.Open(file)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		return "", false // free, so nobody serves
	}
	b, err := json.Marshal(plea{newName(r.Session), r.Session, r.Label, r.Memory, r.Max, r.CPUs, r.For})
	return string(b), err == nil && len(b) <= mostAsked
}

// Await waits until the watcher has put this process, pid, into the scope that
// asked names. The errors are as for Start.
func (e Entrance) Await(pid int32, asked string, wait time.Duration, waiting func(Budget)) (Job, error) {
	var p plea
	if err := json.Unmarshal([]byte(asked), &p); err != nil {
		return Job{}, err
	}
	file, err := home.File(ledgerName)
	if err != nil {
		return Job{}, err
	}
	begun, listed, told := e.Now(), false, false
	for {
		// Read as it is: from in here the others' processes cannot be seen, so
		// none may be judged gone.
		var l ledger
		if b, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(b, &l) // an unreadable one lists nothing
		}
		if group, err := e.Cgroup(pid); err == nil {
			for _, g := range l.Grants {
				if g.ID == p.ID && e.ownScope(g.Scope, g.ID, p.Session) && group == g.Scope {
					return e.job(g), nil
				}
			}
		}
		for _, a := range l.Answers {
			if a.ID == p.ID && a.Refused {
				return Job{}, &Refusal{a.Why}
			} else if a.ID == p.ID {
				return Job{}, errors.New(a.Why)
			}
		}
		queued := slices.ContainsFunc(l.Waiting, func(w Waiter) bool { return w.ID == p.ID })
		granted := slices.ContainsFunc(l.Grants, func(g Grant) bool { return g.ID == p.ID })
		listed = listed || queued || granted
		since := e.Now().Sub(begun)
		switch {
		case !listed && since >= unheard:
			return Job{}, errors.New("the watcher does not answer")
		case granted && since < wait+unheard:
			// It has its place and is about to be moved there.
		case listed && since >= wait:
			return Job{}, &Refusal{fmt.Sprintf("no room for %s and %d cpus within %s", Size(p.Memory), p.CPUs, wait)}
		}
		if queued && !told && waiting != nil {
			told = true
			if b, err := e.Budget(0); err == nil {
				waiting(b)
			}
		}
		e.Sleep(awaitEvery)
	}
}

// asker is a process that waits for the watcher.
type asker struct {
	pid   int32
	start uint64
	plea  plea
}

// Serve queues for those who cannot, until ctx ends. Only one process serves.
func (e Entrance) Serve(ctx context.Context, warn func(string)) error {
	file, err := home.File(serveLock)
	if err != nil {
		return err
	}
	if err := home.Folder(file); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another watcher serves already: %w", err)
	}
	s := server{e: e, queue: map[asking]*queued{}, still: func(a asker) bool {
		now, ok := askerAt("/proc", a.pid, os.Geteuid())
		return ok && now == a
	}}
	for {
		every := serveEvery
		if s.round(askers("/proc", os.Geteuid()), warn) {
			every = askEvery
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

// asking is one process with one request.
type asking struct {
	pid   int32
	start uint64
	id    string
}

type queued struct {
	g    Grant
	pl   place
	why  error // to be told
	done bool
}

type server struct {
	e     Entrance
	queue map[asking]*queued
	still func(asker) bool // it asks even now
}

// round looks once for everyone who asks, and says whether anyone still waits.
func (s *server) round(all []asker, warn func(string)) (waits bool) {
	seen := map[asking]bool{}
	for _, a := range all {
		key := asking{a.pid, a.start, a.plea.ID}
		seen[key] = true
		q := s.queue[key]
		if q == nil {
			q = &queued{}
			s.queue[key] = q
			q.why = s.admit(a, q)
		}
		if !q.done && q.why == nil {
			s.advance(a, q)
		}
		if q.why != nil {
			// Unheard, a refusal would be taken for no watcher: say it until it is.
			if err := s.answer(a, q.why); err != nil {
				warn("a waiting job was not answered yet: " + err.Error())
			} else {
				q.why, q.done = nil, true
			}
		}
		waits = waits || !q.done
	}
	for key, q := range s.queue {
		if !seen[key] {
			if !q.done && q.g.ID != "" {
				s.e.forget(q.g)
			}
			delete(s.queue, key)
		}
	}
	return waits
}

// advance asks for q's place, and moves a there when it is given.
func (s *server) advance(a asker, q *queued) {
	if !s.still(a) {
		return // it gave up since it was seen, and runs its command or is gone
	}
	granted, err := s.e.ask(&q.g, q.pl)
	if granted {
		_, err = s.e.land(q.g, q.pl)
	}
	switch {
	case errors.Is(err, errBusy):
	case errors.Is(err, errTaken):
		q.done = true // an answer would reach the one whose request it is
	case err != nil:
		s.e.forget(q.g)
		q.why = err
	default:
		q.done = granted
	}
}

func (s *server) admit(a asker, q *queued) (err error) {
	p := a.plea
	if id, ok := Session(p.ID); !ok || id != p.Session || strings.Contains(p.ID, "/") || p.CPUs < 1 || p.For < 0 {
		return errors.New("the request makes no sense")
	}
	group, err := s.e.Cgroup(a.pid)
	if err != nil {
		return err
	}
	if path.Base(group) == p.ID {
		q.done = true // its place from before this watcher started
		return nil
	}
	if slices.Contains(strings.Split(group, "/"), s.e.Slice) {
		return fmt.Errorf("already in %s: %w", s.e.Slice, ErrLeft)
	}
	_, agent, _ := s.e.nearest(a.pid)
	q.g, q.pl, err = s.e.prepare(a.pid, a.pid, p.ID, group, Request{Session: p.Session, Agent: agent, Label: label.From(p.Label), Memory: p.Memory, Max: p.Max, CPUs: p.CPUs, For: p.For})
	return err
}

func (s *server) answer(a asker, why error) error {
	var refused *Refusal
	said := answer{ID: a.plea.ID, Pid: a.pid, Start: a.start, Refused: errors.As(why, &refused), Why: why.Error()}
	return s.e.locked(func(l *ledger) (bool, error) {
		l.Answers = append(l.Answers, said)
		return true, nil
	})
}

// askers finds the processes of uid that wait for the watcher.
func askers(root string, uid int) (out []asker) {
	all, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, d := range all {
		if pid, err := strconv.ParseInt(d.Name(), 10, 32); err == nil {
			if a, ok := askerAt(root, int32(pid), uid); ok {
				out = append(out, a)
			}
		}
	}
	return out
}

func askerAt(root string, pid int32, uid int) (a asker, ok bool) {
	dir := filepath.Join(root, strconv.Itoa(int(pid)))
	// Cheap first: this looks at every process there is.
	if comm, err := os.ReadFile(filepath.Join(dir, "comm")); err != nil || !bytes.HasPrefix(comm, []byte("hobb")) {
		return a, false
	}
	if st, err := os.Stat(dir); err != nil {
		return a, false
	} else if o, ok := st.Sys().(*syscall.Stat_t); !ok || int(o.Uid) != uid {
		return a, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	args := strings.Split(string(b), "\x00")
	if err != nil || len(args) < 4 || args[1] != "run" || args[2] != OutsideFlag || len(args[3]) > mostAsked {
		return a, false
	}
	a.pid = pid
	a.start, ok = born(pid)
	return a, ok && json.Unmarshal([]byte(args[3]), &a.plea) == nil
}
