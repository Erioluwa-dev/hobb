package autoarchive_test

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
)

func TestRunReadsTheRecordAgainRightBeforeTheSignal(t *testing.T) {
	cases := map[string]func(*activity.ClaudeRecord) error{
		"busy":       func(r *activity.ClaudeRecord) error { r.Status = "busy"; return nil },
		"used":       func(r *activity.ClaudeRecord) error { r.UpdatedAt++; return nil },
		"prompted":   func(r *activity.ClaudeRecord) error { r.PromptedAt = now.UnixMilli(); return nil },
		"other id":   func(r *activity.ClaudeRecord) error { r.SessionID = idB; return nil },
		"other pid":  func(r *activity.ClaudeRecord) error { r.Pid = 7; return nil },
		"unreadable": func(*activity.ClaudeRecord) error { return errors.New("boom") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := quiet(t)
			read := w.facts.Record
			w.facts.Record = func(pid int32, start uint64) (activity.ClaudeRecord, error) {
				r, err := read(pid, start)
				if err == nil {
					err = change(&r)
				}
				return r, err
			}
			if res, k := auto(t, w, nil); len(k.killed) != 0 || len(res) != 0 {
				t.Fatalf("killed %v, results %+v", k.killed, res)
			}
		})
	}
	t.Run("no reader", func(t *testing.T) {
		w := quiet(t)
		w.facts.Record = nil
		if _, k := auto(t, w, nil); len(k.killed) != 0 {
			t.Fatalf("killed %v", k.killed)
		}
	})
}

func TestTheRecordReadIsTheLastThingBeforeTheSignal(t *testing.T) {
	w := quiet(t)
	var events []string
	read := w.facts.Record
	w.facts.Record = func(pid int32, start uint64) (activity.ClaudeRecord, error) {
		events = append(events, "record")
		return read(pid, start)
	}
	w.facts.Attached = func(activity.Session) (bool, error) {
		events = append(events, "check")
		return false, nil
	}
	_, err := autoarchive.Run(autoarchive.Deps{Now: func() time.Time { return now }, Killer: killFunc(func() { events = append(events, "signal") }),
		Look: func(a time.Duration) (autoarchive.Look, error) { return w.look(a), nil }}, 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 || events[len(events)-4] != "check" || events[len(events)-3] != "record" || events[len(events)-2] != "signal" {
		t.Fatalf("%v", events)
	}
}

type killFunc func()

func (f killFunc) Kill(int32, int64) error { f(); return nil }

func TestReadRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(sessions, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := autoarchive.ReadRecord(100, 5); err == nil {
		t.Fatal("no record was read")
	}
	write("old.json", `{"pid":100,"procStart":"4","status":"busy"}`)
	write("100.json", `{"pid":100,"procStart":"5","sessionId":"`+idA+`","status":"idle"}`)
	if r, err := autoarchive.ReadRecord(100, 5); err != nil || r.SessionID != idA || r.Status != "idle" {
		t.Fatalf("%+v %v", r, err)
	}
	write("twin.json", `{"pid":100,"procStart":"5","status":"busy"}`)
	if _, err := autoarchive.ReadRecord(100, 5); err == nil {
		t.Fatal("two records for one process")
	}
	write("twin.json", `{broken`)
	write("100.json", `{broken`)
	if _, err := autoarchive.ReadRecord(100, 5); err == nil {
		t.Fatal("an unreadable record was read")
	}
}

func TestKeepAndUnkeepAtOnceLoseNothing(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	const n = 40
	id := func(i int) string { return "abcdef00-" + itoa(int32(1000+i)) }
	for i := range n {
		if _, err := autoarchive.Keep(id(i)); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := autoarchive.Unkeep(id(i)); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := autoarchive.Keep(id(n + i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	kept, err := autoarchive.Kept()
	if err != nil || len(kept) != n {
		t.Fatalf("%d kept, %v", len(kept), err)
	}
}
