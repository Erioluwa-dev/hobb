// Package inquiry records agents asking agents whether a process group is
// still in use, and the answers and unasked claims, as append-only events in
// inquiries.jsonl folded on read. It carries no messages itself; it says who
// to ask and keeps the durable record of question and answer.
package inquiry

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/label"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
)

type Kind string

const (
	Ask    Kind = "ask"
	Answer Kind = "answer"
	// Claim is a verdict nobody asked for: `hobb claim` (keep) or
	// `hobb release`.
	Claim Kind = "claim"
)

// DefaultKeep is how long a keep counts when no --for is given: long enough
// for a working session, short enough that a forgotten keep does not pin a
// leftover for a day.
const DefaultKeep = 4 * time.Hour

// Event is one line of inquiries.jsonl. Only the fields of its kind are set.
type Event struct {
	Kind Kind      `json:"kind"`
	Time time.Time `json:"time"`
	// ID names the inquiry (ask, answer).
	ID string `json:"id,omitempty"`

	// ask, claim: the group, exactly.
	Root        int32 `json:"root,omitempty"`
	RootCreated int64 `json:"rootCreated,omitempty"`

	// ask: who it is addressed to, what the process was when asked, and who
	// asked.
	Session      string    `json:"session,omitempty"`
	Agent        string    `json:"agent,omitempty"`
	Worktree     string    `json:"worktree,omitempty"`
	Branch       string    `json:"branch,omitempty"`
	Command      string    `json:"command,omitempty"`
	Ports        []uint32  `json:"ports,omitempty"`
	PrivateBytes uint64    `json:"privateBytes,omitempty"`
	StartedAt    time.Time `json:"startedAt,omitzero"`
	From         string    `json:"from,omitempty"`
	FromSession  string    `json:"fromSession,omitempty"`

	// answer, claim
	Verdict model.Verdict `json:"verdict,omitempty"`
	By      string        `json:"by,omitempty"`
	// BySession is the agent session that gave the verdict, when hobb
	// could detect one; kill ignores a release from its own session.
	BySession string    `json:"bySession,omitempty"`
	Until     time.Time `json:"until,omitzero"`

	Note string `json:"note,omitempty"`
}

// Verdict is one keep or release, from an answer or a claim.
type Verdict struct {
	Verdict   model.Verdict `json:"verdict"`
	By        string        `json:"by"`
	BySession string        `json:"bySession,omitempty"`
	At        time.Time     `json:"at"`
	Until     time.Time     `json:"until,omitzero"`
	Note      string        `json:"note,omitempty"`
	// Inquiry is the inquiry answered; "" for a claim.
	Inquiry string `json:"inquiry,omitempty"`
}

type Inquiry struct {
	ID           string    `json:"id"`
	Root         int32     `json:"root"`
	RootCreated  int64     `json:"rootCreated"`
	Session      string    `json:"session,omitempty"`
	Agent        string    `json:"agent,omitempty"`
	Worktree     string    `json:"worktree,omitempty"`
	Branch       string    `json:"branch,omitempty"`
	Command      string    `json:"command"`
	Ports        []uint32  `json:"ports"`
	PrivateBytes uint64    `json:"privateBytes"`
	StartedAt    time.Time `json:"startedAt,omitzero"`
	From         string    `json:"from"`
	FromSession  string    `json:"fromSession,omitempty"`
	Note         string    `json:"note,omitempty"`
	Asked        time.Time `json:"asked"`
	// Answer is the newest verdict on the group since the ask, whether it
	// came as an answer to this inquiry or as a claim; nil while open.
	Answer *Verdict `json:"answer,omitempty"`
}

func (q Inquiry) Open() bool { return q.Answer == nil }

type key struct {
	root    int32
	created int64
}

// State is the folded file.
type State struct {
	Inquiries []Inquiry
	verdicts  map[key]Verdict
}

// Path is inquiries.jsonl in the state home.
func Path() (string, error) {
	return home.File("inquiries.jsonl")
}

// Append writes e as one line in one O_APPEND write, so agents answering at
// once never interleave inside a line.
func Append(path string, e Event) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return home.Append(path, line)
}

// Read returns the events in file order. A missing file is no events; a
// line that does not parse or lacks what its kind needs is reported in bad
// and skipped.
func Read(path string) (events []Event, bad []string, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// Read-only: a close error cannot lose data.
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	n := 0
	for sc.Scan() {
		n++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			bad = append(bad, fmt.Sprintf("%s line %d: %v", path, n, err))
			continue
		}
		if why := invalid(e); why != "" {
			bad = append(bad, fmt.Sprintf("%s line %d: %s", path, n, why))
			continue
		}
		events = append(events, e)
	}
	return events, bad, sc.Err()
}

func invalid(e Event) string {
	verdictOK := e.Verdict == model.Keep || e.Verdict == model.Release
	switch e.Kind {
	case Ask:
		if e.ID == "" || e.Root == 0 {
			return "ask without id or root"
		}
	case Answer:
		if e.ID == "" || !verdictOK {
			return "answer without id or keep/release"
		}
	case Claim:
		if e.Root == 0 || !verdictOK {
			return "claim without root or keep/release"
		}
	default:
		return fmt.Sprintf("unknown kind %q", e.Kind)
	}
	return ""
}

// Fold turns events into inquiries, oldest first, and the newest verdict per
// group. File order is append order, so the later line is the newer answer
// even when two clocks disagree.
func Fold(events []Event) (State, []string) {
	st := State{verdicts: map[key]Verdict{}}
	var warnings []string
	byID := map[string]int{}
	for _, e := range events {
		switch e.Kind {
		case Ask:
			if _, dup := byID[e.ID]; dup {
				warnings = append(warnings, "inquiry "+e.ID+" asked twice; the first is kept")
				continue
			}
			byID[e.ID] = len(st.Inquiries)
			st.Inquiries = append(st.Inquiries, Inquiry{
				ID: e.ID, Root: e.Root, RootCreated: e.RootCreated, Session: e.Session, Agent: e.Agent,
				Worktree: e.Worktree, Branch: e.Branch, Command: e.Command, Ports: nonNil(e.Ports),
				PrivateBytes: e.PrivateBytes, StartedAt: e.StartedAt, From: e.From, FromSession: e.FromSession,
				Note: e.Note, Asked: e.Time,
			})
		case Answer:
			i, ok := byID[e.ID]
			if !ok {
				warnings = append(warnings, "answer to unknown inquiry "+e.ID+" skipped")
				continue
			}
			q := &st.Inquiries[i]
			v := Verdict{Verdict: e.Verdict, By: e.By, BySession: e.BySession, At: e.Time, Until: e.Until, Note: e.Note, Inquiry: e.ID}
			q.Answer = &v
			st.verdicts[key{q.Root, q.RootCreated}] = v
		case Claim:
			v := Verdict{Verdict: e.Verdict, By: e.By, BySession: e.BySession, At: e.Time, Until: e.Until, Note: e.Note}
			k := key{e.Root, e.RootCreated}
			st.verdicts[k] = v
			// A claim settles any question still open on the group: the
			// asker wanted exactly this verdict.
			for i := range st.Inquiries {
				q := &st.Inquiries[i]
				if q.Open() && q.Root == e.Root && q.RootCreated == e.RootCreated {
					c := v
					q.Answer = &c
				}
			}
		}
	}
	return st, warnings
}

// Load reads and folds path; unreadable lines and fold problems both come
// back as warnings.
func Load(path string) (State, []string, error) {
	events, bad, err := Read(path)
	if err != nil {
		return State{}, bad, err
	}
	st, warnings := Fold(events)
	return st, append(bad, warnings...), nil
}

// Find resolves an id or unique id prefix.
func (st State) Find(prefix string) (Inquiry, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return Inquiry{}, errors.New("empty inquiry id")
	}
	var hits []Inquiry
	for _, q := range st.Inquiries {
		if q.ID == prefix {
			return q, nil
		}
		if strings.HasPrefix(q.ID, prefix) {
			hits = append(hits, q)
		}
	}
	switch len(hits) {
	case 0:
		return Inquiry{}, fmt.Errorf("no inquiry matches %q", prefix)
	case 1:
		return hits[0], nil
	}
	ids := make([]string, len(hits))
	for i, q := range hits {
		ids[i] = q.ID
	}
	return Inquiry{}, fmt.Errorf("inquiry id %q is ambiguous: %s", prefix, strings.Join(ids, ", "))
}

// OpenOn returns the open inquiry on a group, if any.
func (st State) OpenOn(root int32, created int64) (Inquiry, bool) {
	for _, q := range slices.Backward(st.Inquiries) {
		if q.Open() && q.Root == root && q.RootCreated == created {
			return q, true
		}
	}
	return Inquiry{}, false
}

// VerdictOn returns the newest verdict on a group that still counts at now.
// A keep past its Until is gone; a release lasts as long as its process.
func (st State) VerdictOn(root int32, created int64, now time.Time) (Verdict, bool) {
	v, ok := st.verdicts[key{root, created}]
	if !ok || (v.Verdict == model.Keep && !now.Before(v.Until)) {
		return Verdict{}, false
	}
	return v, true
}

// Index answers engine.Claims at a fixed time.
type Index struct {
	st  State
	now time.Time
}

func NewIndex(st State, now time.Time) Index { return Index{st, now} }

func (ix Index) ClaimOn(root int32, created int64) (model.Claim, bool) {
	var c model.Claim
	v, hasV := ix.st.VerdictOn(root, created, ix.now)
	if hasV {
		c = model.Claim{Verdict: v.Verdict, By: v.By, Session: v.BySession, At: v.At, Until: v.Until, Note: v.Note}
	}
	q, hasQ := ix.st.OpenOn(root, created)
	if hasQ {
		c.Inquiry = q.ID
	}
	return c, hasV || hasQ
}

// Request is what the asker knows when it opens an inquiry.
type Request struct {
	Group       model.Group
	From        string
	FromSession string
	Note        string
}

// Open opens an inquiry on the group, or returns the one already open there
// with created false, so asking twice never sends two questions.
func Open(path string, r Request, now time.Time) (q Inquiry, created bool, err error) {
	g := r.Group
	if len(g.Members) == 0 || g.Members[0].Pid != g.Root || g.Members[0].Created == 0 {
		return Inquiry{}, false, fmt.Errorf("group %d has no readable creation time, so an inquiry could not be tied to it", g.Root)
	}
	rootCreated := g.Members[0].Created
	st, _, err := Load(path)
	if err != nil {
		return Inquiry{}, false, err
	}
	if q, ok := st.OpenOn(g.Root, rootCreated); ok {
		return q, false, nil
	}
	id, err := newID(st)
	if err != nil {
		return Inquiry{}, false, err
	}
	e := Event{
		Kind: Ask, Time: now, ID: id, Root: g.Root, RootCreated: rootCreated, Session: g.Session, Agent: g.Agent,
		// A command line can hold a password, and this goes to disk and to other agents.
		Command: label.From(g.Command), Ports: g.Ports, PrivateBytes: g.PrivateBytes, StartedAt: g.StartedAt,
		From: r.From, FromSession: r.FromSession, Note: r.Note,
	}
	if g.Owner != nil {
		e.Worktree, e.Branch = g.Owner.Worktree, g.Owner.Branch
	}
	if err := Append(path, e); err != nil {
		return Inquiry{}, false, err
	}
	folded, _ := Fold([]Event{e})
	return folded.Inquiries[0], true, nil
}

// newID is 6 hex characters: short enough to type from a chat message,
// and checked against every id in the file so it never collides.
func newID(st State) (string, error) {
	for range 100 {
		b := make([]byte, 3)
		if _, err := rand.Read(b); err != nil {
			return "", fmt.Errorf("making an inquiry id: %w", err)
		}
		id := hex.EncodeToString(b)
		if !slices.ContainsFunc(st.Inquiries, func(q Inquiry) bool { return q.ID == id }) {
			return id, nil
		}
	}
	return "", errors.New("could not find a free inquiry id")
}

// Until is when a verdict given at now stops counting: a keep lasts for
// (DefaultKeep when zero), a release has no end of its own.
func Until(v model.Verdict, now time.Time, d time.Duration) time.Time {
	if v != model.Keep {
		return time.Time{}
	}
	if d <= 0 {
		d = DefaultKeep
	}
	return now.Add(d)
}

// Reply answers the inquiry with id (or unique prefix) and returns it with
// its answer.
func Reply(path, id string, v model.Verdict, by, bySession string, d time.Duration, note string, now time.Time) (Inquiry, error) {
	if v != model.Keep && v != model.Release {
		return Inquiry{}, fmt.Errorf("answer must be keep or release, not %q", v)
	}
	st, _, err := Load(path)
	if err != nil {
		return Inquiry{}, err
	}
	q, err := st.Find(id)
	if err != nil {
		return Inquiry{}, err
	}
	// An inquiry exists so that someone else answers; letting the asker
	// release its own question would turn it into self-approval.
	if bySession != "" && bySession == q.FromSession {
		return Inquiry{}, ErrOwnInquiry
	}
	e := Event{Kind: Answer, Time: now, ID: q.ID, Verdict: v, By: by, BySession: bySession, Until: Until(v, now, d), Note: note}
	if err := Append(path, e); err != nil {
		return Inquiry{}, err
	}
	q.Answer = &Verdict{Verdict: v, By: by, BySession: bySession, At: now, Until: e.Until, Note: note, Inquiry: q.ID}
	return q, nil
}

// Put records an unasked verdict on a group.
func Put(path string, g model.Group, v model.Verdict, by, bySession string, d time.Duration, note string, now time.Time) (Verdict, error) {
	if len(g.Members) == 0 || g.Members[0].Pid != g.Root || g.Members[0].Created == 0 {
		return Verdict{}, fmt.Errorf("group %d has no readable creation time, so a claim could not be tied to it", g.Root)
	}
	e := Event{Kind: Claim, Time: now, Root: g.Root, RootCreated: g.Members[0].Created, Verdict: v, By: by, BySession: bySession, Until: Until(v, now, d), Note: note}
	if err := Append(path, e); err != nil {
		return Verdict{}, err
	}
	return Verdict{Verdict: v, By: by, BySession: bySession, At: now, Until: e.Until, Note: note}, nil
}

// Filter says whose inbox to read. An inquiry matches when it is addressed
// to one of the sessions (id or prefix) or one of the worktrees.
type Filter struct {
	Worktrees []string
	Sessions  []string
	All       bool
	// Exclude hides inquiries this session asked itself.
	Exclude string
}

// Inbox returns the open inquiries matching f whose process is still alive
// (pid and creation time both).
func (st State) Inbox(f Filter, alive func(pid int32, created int64) bool) []Inquiry {
	out := []Inquiry{}
	for _, q := range st.Inquiries {
		if !q.Open() || !alive(q.Root, q.RootCreated) {
			continue
		}
		if f.Exclude != "" && q.FromSession == f.Exclude {
			continue
		}
		if f.All || addressed(q, f) {
			out = append(out, q)
		}
	}
	return out
}

func addressed(q Inquiry, f Filter) bool {
	for _, s := range f.Sessions {
		if s != "" && q.Session != "" && strings.HasPrefix(q.Session, s) {
			return true
		}
	}
	for _, w := range f.Worktrees {
		if w != "" && q.Worktree != "" && pathkey.Equal(filepath.Clean(q.Worktree), filepath.Clean(w)) {
			return true
		}
	}
	return false
}

// Clock is the time seen by Wait, so tests run without real sleeps.
type Clock struct {
	Now   func() time.Time
	Sleep func(time.Duration)
}

// PollEvery is how often Wait re-reads the file.
const PollEvery = time.Second

// ErrOwnInquiry refuses an answer from the session that asked.
var ErrOwnInquiry = errors.New("you cannot answer your own inquiry; another agent or a person must answer it")

// ErrTimeout means Wait gave up; it is not consent to kill.
var ErrTimeout = errors.New("no answer before the timeout; a timeout is not consent")

// Wait polls path until the inquiry is answered or timeout passes.
func Wait(path, id string, timeout time.Duration, c Clock) (Inquiry, error) {
	deadline := c.Now().Add(timeout)
	for {
		st, _, err := Load(path)
		if err != nil {
			return Inquiry{}, err
		}
		q, err := st.Find(id)
		if err != nil {
			return Inquiry{}, err
		}
		if !q.Open() {
			return q, nil
		}
		left := deadline.Sub(c.Now())
		if left <= 0 {
			return q, ErrTimeout
		}
		c.Sleep(min(PollEvery, left))
	}
}

func nonNil(p []uint32) []uint32 {
	if p == nil {
		return []uint32{}
	}
	return p
}
