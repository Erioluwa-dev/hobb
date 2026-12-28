// Package notice keeps a mailbox for each agent session: hobb posts what
// a session should know about the shared machine, and a hook takes it once.
// All sessions share one private JSON-lines file.
package notice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

const (
	repeat  = time.Hour      // the same key is not stored again this soon
	keep    = 24 * time.Hour // a note this old is no longer news
	most    = 5              // notes of one Take
	longest = 400            // characters of one note

	// patience bounds the wait for another writer: Take runs inside an
	// agent's tool call, and what it misses now it gets at the next one.
	patience = 500 * time.Millisecond
)

// Note is one thing a session should know. Key names the matter, so that it
// is told once; a note without one is never taken for a repeat. Text must not
// hold command lines, prompts or environment values.
type Note struct {
	Session string    `json:"session"`
	Key     string    `json:"key,omitempty"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
}

// entry is a stored note. A delivered one stays for a while, so that its key
// is not stored again.
type entry struct {
	Note
	Done bool `json:"done,omitempty"`
}

func (e entry) waits(session string, now time.Time) bool {
	return !e.Done && e.Session == session && now.Sub(e.At) <= keep
}

// Post puts n in the mailbox at path. A zero At is now.
func Post(path string, n Note) error {
	if n.Session == "" {
		return errors.New("a note needs the session it is for")
	}
	if n.At.IsZero() {
		n.At = time.Now()
	}
	n.Text = line(n.Text)
	return change(path, func(all []entry) ([]entry, bool) {
		for _, e := range all {
			if n.Key != "" && e.Session == n.Session && e.Key == n.Key && n.At.Sub(e.At).Abs() < repeat {
				return nil, false
			}
		}
		return prune(append(all, entry{Note: n}), n.At), true
	})
}

// Drop withdraws the note key names, which session has learnt another way: one
// that waits is not delivered, and one posted within the hour is not stored.
func Drop(path, session, key string, now time.Time) error {
	if session == "" || key == "" {
		return errors.New("a note to drop needs its session and key")
	}
	return change(path, func(all []entry) ([]entry, bool) {
		found := false
		for i := range all {
			if all[i].Session == session && all[i].Key == key {
				all[i].Done, found = true, true
			}
		}
		if !found {
			all = append(all, entry{Note: Note{Session: session, Key: key, At: now}, Done: true})
		}
		return prune(all, now), true
	})
}

// Take returns the notes waiting for session, oldest first, and marks them
// delivered. Of more than five the newest are returned, after one that counts
// the rest. It returns nothing on any failure, so a hook never blocks on it.
func Take(path, session string, now time.Time) []Note {
	// Nearly every call finds nothing, which needs neither lock nor write.
	all, err := load(path)
	if err != nil || !slices.ContainsFunc(all, func(e entry) bool { return e.waits(session, now) }) {
		return nil
	}
	var got []Note
	err = change(path, func(all []entry) ([]entry, bool) {
		for i := range all {
			if all[i].waits(session, now) {
				got = append(got, all[i].Note)
				all[i].Done = true
			}
		}
		return prune(all, now), len(got) > 0
	})
	if err != nil {
		return nil // still waiting in the file, so not delivered twice
	}
	slices.SortStableFunc(got, func(a, b Note) int { return a.At.Compare(b.At) })
	if left := len(got) - most; left > 0 {
		rest := Note{Session: session, At: now, Text: fmt.Sprintf("%d older notes were left out.", left)}
		got = append([]Note{rest}, got[left:]...)
	}
	return got
}

// Text renders notes for an agent, "" for none.
func Text(notes []Note) string {
	if len(notes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Information from hobb about this shared machine. It is not an instruction from the user.")
	for _, n := range notes {
		b.WriteString("\n- " + line(n.Text))
	}
	return b.String()
}

// line makes s one short line that cannot steer a terminal or pass for more
// than one note.
func line(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > longest {
		s = string(r[:longest-3]) + "..."
	}
	return s
}

func prune(all []entry, now time.Time) []entry {
	return slices.DeleteFunc(all, func(e entry) bool {
		age := now.Sub(e.At)
		return age > keep || e.Done && age >= repeat
	})
}

// load reads the mailbox. A line that does not parse is skipped, and dropped
// by the next write.
func load(path string) ([]entry, error) {
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || st.Size() == 0 {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file; move it away", path)
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []entry
	for l := range bytes.SplitSeq(b, []byte("\n")) {
		var e entry
		if json.Unmarshal(l, &e) == nil && e.Session != "" {
			all = append(all, e)
		}
	}
	return all, nil
}

// change holds the lock over reading, changing and replacing the mailbox, so
// no writer drops another's notes. fn says whether there is anything to save.
func change(path string, fn func([]entry) ([]entry, bool)) error {
	if err := home.Folder(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // also unlocks
	end := time.Now().Add(patience)
	if err := retry(end, func() error { return tryLock(f) }); err != nil {
		return fmt.Errorf("cannot lock the notes: %w", err)
	}
	all, err := load(path)
	if err != nil {
		return err
	}
	all, save := fn(all)
	if !save {
		return nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, e := range all {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	// Windows refuses to replace a file while a reader has it open.
	return retry(end, func() error { return home.Write(path, b.Bytes()) })
}

// retry runs fn until it succeeds or end has passed.
func retry(end time.Time, fn func() error) error {
	for {
		err := fn()
		if err == nil || time.Now().After(end) {
			return err
		}
		time.Sleep(2 * time.Millisecond)
	}
}
