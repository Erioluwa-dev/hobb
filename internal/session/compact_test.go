//go:build !windows

package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

func TestCompactPreservesFoldedSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	events := []Event{
		{Kind: Start, Time: ago(3 * time.Hour), Session: "live", Agent: "claude", AgentPid: 100, AgentCreated: 1000},
		{Kind: Mark, Time: ago(2 * time.Hour), Session: "live", ToolUse: "old"},
		{Kind: Done, Time: ago(2 * time.Hour), Session: "live", ToolUse: "old"},
		{Kind: Mark, Time: ago(40 * time.Minute), Session: "live", ToolUse: "recent"},
		{Kind: Done, Time: ago(20 * time.Minute), Session: "live", ToolUse: "recent"},
		{Kind: Mark, Time: ago(10 * time.Second), Session: "live", ToolUse: "open"},
		{Kind: Launch, Time: ago(5 * time.Minute), Session: "live", Root: 200, RootCreated: 2000},

		{Kind: Start, Time: ago(40 * 24 * time.Hour), Session: "old"},
		{Kind: Mark, Time: ago(40*24*time.Hour - time.Minute), Session: "old"},
		{Kind: End, Time: ago(40 * 24 * time.Hour), Session: "old"},

		{Kind: Start, Time: ago(40 * 24 * time.Hour), Session: "oldGroup"},
		{Kind: Launch, Time: ago(40*24*time.Hour - time.Minute), Session: "oldGroup", Root: 300, RootCreated: 3000},
		{Kind: End, Time: ago(40 * 24 * time.Hour), Session: "oldGroup"},

		{Kind: Start, Time: ago(40 * 24 * time.Hour), Session: "oldAgent", AgentPid: 101, AgentCreated: 1010},
		{Kind: End, Time: ago(40 * 24 * time.Hour), Session: "oldAgent"},

		{Kind: Start, Time: ago(2 * time.Hour), Session: "recentEnded"},
		{Kind: Mark, Time: ago(100 * time.Minute), Session: "recentEnded", ToolUse: "old"},
		{Kind: Done, Time: ago(90 * time.Minute), Session: "recentEnded", ToolUse: "old"},
		{Kind: Mark, Time: ago(40 * time.Minute), Session: "recentEnded", ToolUse: "young"},
		{Kind: Done, Time: ago(30 * time.Minute), Session: "recentEnded", ToolUse: "young"},
		{Kind: End, Time: ago(20 * time.Minute), Session: "recentEnded"},

		{Kind: Start, Time: ago(40 * 24 * time.Hour), Session: "handover", AgentPid: 102, AgentCreated: 1020},
		{Kind: Launch, Time: ago(40*24*time.Hour - time.Minute), Session: "handover", Root: 400, RootCreated: 4000},
		{Kind: End, Time: ago(40 * 24 * time.Hour), Session: "handover", Handover: true},

		{Kind: Start, Time: ago(40 * 24 * time.Hour), Session: "from", AgentPid: 103, AgentCreated: 1030},
		{Kind: Launch, Time: ago(40*24*time.Hour - time.Minute), Session: "from", Root: 500, RootCreated: 5000},
		{Kind: End, Time: ago(40 * 24 * time.Hour), Session: "from"},
		{Kind: Start, Time: ago(time.Hour), Session: "to", AgentPid: 103, AgentCreated: 1030},
		{Kind: Adopt, Time: ago(50 * time.Minute), Session: "to", From: "from"},
	}
	for i, e := range events {
		if err := Append(path, e); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("not json\n{}\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	ageLock(t, path)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, badBefore, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(badBefore) != 2 {
		t.Fatalf("before bad = %v", badBefore)
	}
	wrote, err := Compact(path, now)
	if err != nil || !wrote {
		t.Fatalf("compact: wrote %t err %v", wrote, err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"not json", "{}"} {
		if !bytes.Contains(afterBytes, []byte(raw)) {
			t.Errorf("bad line %q was not kept", raw)
		}
	}
	after, badAfter, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(badAfter) != len(badBefore) {
		t.Fatalf("bad after = %v, before = %v", badAfter, badBefore)
	}
	afterByID := map[string]Session{}
	for _, s := range after {
		afterByID[s.ID] = s
	}
	if _, ok := afterByID["old"]; !ok {
		t.Fatal("old ended session was dropped")
	}
	keptMarks := func(s Session) []MarkAt {
		var out []MarkAt
		for _, m := range s.Marks {
			if m.Done.IsZero() || now.Sub(m.Done) <= time.Hour {
				out = append(out, m)
			}
		}
		return out
	}
	beforeByID := map[string]Session{}
	for _, s := range before {
		beforeByID[s.ID] = s
	}
	for id, b := range beforeByID {
		a, ok := afterByID[id]
		if !ok {
			t.Errorf("session %s was dropped", id)
			continue
		}
		bm, am := keptMarks(b), keptMarks(a)
		b.Marks, a.Marks = nil, nil
		if !sessionsSame(b, a) {
			t.Errorf("session %s changed:\nbefore %+v\nafter  %+v", id, b, a)
		}
		if len(bm) != len(am) {
			t.Errorf("session %s marks = %+v, want %+v", id, am, bm)
			continue
		}
		for i := range bm {
			if bm[i] != am[i] {
				t.Errorf("session %s mark %d = %+v, want %+v", id, i, am[i], bm[i])
			}
		}
	}
	// Every raw line that survived compaction must be an unchanged line.
	beforeLines := strings.Split(string(beforeBytes), "\n")
	allowed := map[string]int{}
	for _, l := range beforeLines {
		allowed[l]++
	}
	for _, l := range strings.Split(string(afterBytes), "\n") {
		if l == "" {
			continue
		}
		if allowed[l] == 0 {
			t.Errorf("line was rewritten or duplicated: %s", l)
			continue
		}
		allowed[l]--
	}
	// Index and handoff views must agree for the sessions still used.
	bi, ai := NewIndex(before), NewIndex(after)
	for root, created := range map[int32]int64{200: 2000, 300: 3000, 400: 4000, 500: 5000} {
		bf, bok := bi.LaunchedBy(root, created)
		af, aok := ai.LaunchedBy(root, created)
		if bok != aok || bf != af {
			t.Errorf("index %d/%d: before %+v %t after %+v %t", root, created, bf, bok, af, aok)
		}
	}
	for _, pid := range []int32{100, 101, 103} {
		bh := Handoffs(before, "next", pid, int64(pid)*10)
		ah := Handoffs(after, "next", pid, int64(pid)*10)
		if len(bh) != len(ah) {
			t.Errorf("handoffs for %d: before %+v after %+v", pid, bh, ah)
		}
	}
}

func sessionsSame(a, b Session) bool {
	if a.ID != b.ID || a.Agent != b.Agent || a.AgentPid != b.AgentPid || a.AgentCreated != b.AgentCreated ||
		a.Cwd != b.Cwd || a.Worktree != b.Worktree || !a.Started.Equal(b.Started) ||
		!a.Ended.Equal(b.Ended) || a.Handover != b.Handover || len(a.Groups) != len(b.Groups) {
		return false
	}
	for i := range a.Groups {
		if a.Groups[i] != b.Groups[i] {
			return false
		}
	}
	return true
}

func TestCompactNeverLosesConcurrentAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	if err := Append(path, Event{Kind: Start, Time: at(0), Session: "s"}); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	const writers = 6
	const perWriter = 40
	var appended atomic.Int32
	done := make(chan struct{})
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perWriter {
				root := int32(w*1000 + i + 1)
				e := Event{Kind: Launch, Time: at(i), Session: "s", Root: root, RootCreated: int64(root) * 10}
				if err := Append(path, e); err != nil {
					t.Error(err)
					return
				}
				appended.Add(1)
			}
		}()
	}
	var compactions atomic.Int32
	compErr := make(chan error, 1)
	var compactWG sync.WaitGroup
	compactWG.Add(1)
	go func() {
		defer compactWG.Done()
		for {
			select {
			case <-done:
				return
			default:
				if wrote, err := Compact(path, time.UnixMilli(10_000)); err != nil {
					compErr <- err
					return
				} else if wrote {
					compactions.Add(1)
				}
			}
		}
	}()
	wg.Wait()
	close(done)
	compactWG.Wait()
	select {
	case err := <-compErr:
		t.Fatal(err)
	default:
	}
	if got, want := appended.Load(), int32(writers*perWriter); got != want {
		t.Fatalf("appended %d, want %d", got, want)
	}
	got, bad, err := Load(path)
	if err != nil || len(bad) != 0 {
		t.Fatalf("load: %v %v", err, bad)
	}
	if len(got) != 1 || len(got[0].Groups) != writers*perWriter {
		t.Fatalf("groups %d, want %d", len(got[0].Groups), writers*perWriter)
	}
	if compactions.Load() == 0 {
		t.Fatal("no compaction succeeded")
	}
}

func TestCompactCarriesWriteBetweenReadAndRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	if err := Append(path, Event{Kind: Start, Time: at(0), Session: "s"}); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	late := Event{Kind: Launch, Time: at(1), Session: "s", Root: 777, RootCreated: 7770}
	line, err := json.Marshal(late)
	if err != nil {
		t.Fatal(err)
	}
	var writeErr error
	calls := 0
	compactReadHook = func() {
		calls++
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			writeErr = err
			return
		}
		_, err = f.Write(append(line, '\n'))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		writeErr = err
	}
	defer func() { compactReadHook = nil }()
	wrote, err := Compact(path, time.UnixMilli(10_000))
	if err != nil || !wrote {
		t.Fatalf("compact: wrote %t err %v", wrote, err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if calls != 1 {
		t.Fatalf("injected step ran %d times", calls)
	}
	got, bad, err := Load(path)
	if err != nil || len(bad) != 0 {
		t.Fatalf("load: %v %v", err, bad)
	}
	if len(got) != 1 || len(got[0].Groups) != 1 || got[0].Groups[0].Root != 777 {
		t.Fatalf("late write kept %+v", got)
	}
}

func TestCompactKeepsClosedMarksOverlappingAnOpenMark(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	openAt := base.Add(-3 * time.Hour)
	closedAt := base.Add(-150 * time.Minute)
	doneAt := base.Add(-120 * time.Minute)
	created := closedAt.Add(5 * time.Minute).UnixMilli()

	for _, tc := range []struct {
		name   string
		events []Event
	}{
		{
			name: "same session",
			events: []Event{
				{Kind: Start, Time: openAt.Add(-time.Minute), Session: "a", AgentPid: 10, AgentCreated: 1000},
				{Kind: Mark, Time: openAt, Session: "a", ToolUse: "x"},
				{Kind: Mark, Time: closedAt, Session: "a", ToolUse: "y"},
				{Kind: Done, Time: doneAt, Session: "a", ToolUse: "y"},
			},
		},
		{
			name: "different sessions",
			events: []Event{
				{Kind: Start, Time: openAt.Add(-time.Minute), Session: "a", AgentPid: 10, AgentCreated: 1000},
				{Kind: Mark, Time: openAt, Session: "a", ToolUse: "x"},
				{Kind: Start, Time: closedAt.Add(-time.Minute), Session: "b", AgentPid: 20, AgentCreated: 2000},
				{Kind: Mark, Time: closedAt, Session: "b", ToolUse: "y"},
				{Kind: Done, Time: doneAt, Session: "b", ToolUse: "y"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sessions.jsonl")
			for _, e := range tc.events {
				if err := Append(path, e); err != nil {
					t.Fatal(err)
				}
			}
			ageLock(t, path)
			before, bad, err := Load(path)
			if err != nil || len(bad) != 0 {
				t.Fatalf("load before: %v %v", err, bad)
			}
			if SoleCall(before, "a", 0, base, created, nil) {
				t.Fatal("overlapping closed call was not counted before compaction")
			}
			wrote, err := Compact(path, base)
			if err != nil || !wrote {
				t.Fatalf("compact: wrote %t err %v", wrote, err)
			}
			after, bad, err := Load(path)
			if err != nil || len(bad) != 0 {
				t.Fatalf("load after: %v %v", err, bad)
			}
			if SoleCall(before, "a", 0, base, created, nil) != SoleCall(after, "a", 0, base, created, nil) {
				t.Fatalf("SoleCall changed across compaction: before %t after %t",
					SoleCall(before, "a", 0, base, created, nil), SoleCall(after, "a", 0, base, created, nil))
			}
			if SoleCall(after, "a", 0, base, created, nil) {
				t.Fatal("overlapping closed call was dropped by compaction")
			}
		})
	}
}

func TestCompactNewlineAfterUnterminatedLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	start, err := eventLine(Event{Kind: Start, Time: base.Add(-time.Hour), Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	torn := `{"kind":"launch","sess`
	if err := os.WriteFile(path, []byte(start+"\n"+torn), 0o600); err != nil {
		t.Fatal(err)
	}
	wrote, err := Compact(path, base)
	if err != nil || wrote {
		t.Fatalf("compact: wrote %t err %v", wrote, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != start+"\n"+torn {
		t.Fatalf("torn file changed: %q", raw)
	}
}

func TestCompactIfDueNeedsSizeAndHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	var b strings.Builder
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	line, err := eventLine(Event{Kind: Start, Time: now.Add(-time.Hour), Session: "live"})
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString(line + "\n")
	for i := range 6000 {
		line, err := eventLine(Event{Kind: Launch, Time: now.Add(-time.Hour), Session: "live", Root: int32(i + 2), RootCreated: int64(i + 2)})
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(line + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	st, err := os.Stat(path)
	if err != nil || st.Size() <= compactBytes {
		t.Fatalf("test file size %d, err %v", st.Size(), err)
	}
	wrote, err := CompactIfDue(path, now)
	if err != nil || !wrote {
		t.Fatalf("first compact: wrote %t err %v", wrote, err)
	}
	if st, err := os.Stat(path); err != nil || st.Size() <= compactBytes {
		t.Fatalf("compacted file too small: %v %v", st.Size(), err)
	}
	wrote, err = CompactIfDue(path, now.Add(30*time.Minute))
	if err != nil || wrote {
		t.Fatalf("compacted again within the hour: wrote %t err %v", wrote, err)
	}
	wrote, err = CompactIfDue(path, now.Add(2*time.Hour))
	if err != nil || !wrote {
		t.Fatalf("not compacted after an hour: wrote %t err %v", wrote, err)
	}
}

func TestCompactIfDueGivesUpWhenLockedAndAppendStillWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	line, err := eventLine(Event{Kind: Start, Time: now, Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString(line + "\n")
	pad, err := eventLine(Event{Kind: Launch, Time: now, Session: "s", Root: 1, RootCreated: 1})
	if err != nil {
		t.Fatal(err)
	}
	for b.Len() <= compactBytes {
		b.WriteString(pad + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := home.TryLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	var start time.Time
	compactReadHook = func() { start = time.Now() }
	defer func() { compactReadHook = nil }()
	wrote, err := CompactIfDue(path, now)
	if err != nil || wrote {
		t.Fatalf("compacted while locked: wrote %t err %v", wrote, err)
	}
	if start.IsZero() {
		t.Fatal("compaction did not reach the lock")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("gave up after %v", d)
	}
	e := Event{Kind: Launch, Time: now, Session: "s", Root: 999999, RootCreated: 999999}
	if err := Append(path, e); err == nil {
		t.Fatal("append succeeded while locked")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	events, _, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[len(events)-1].Root == 999999 {
		t.Fatal("append wrote while locked")
	}
}

func eventLine(e Event) (string, error) {
	b, err := json.Marshal(e)
	return string(b), err
}

func TestCompactRequiresOldLock(t *testing.T) {
	for _, due := range []bool{false, true} {
		t.Run(fmt.Sprintf("due=%t", due), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sessions.jsonl")
			now := time.Now()
			original := bytes.Repeat([]byte("line\n"), compactBytes/5+1)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			compact := func() bool {
				t.Helper()
				var wrote bool
				var err error
				if due {
					wrote, err = CompactIfDue(path, now)
				} else {
					wrote, err = Compact(path, now)
				}
				if err != nil {
					t.Fatal(err)
				}
				return wrote
			}
			if compact() {
				t.Fatal("compacted without a lock file")
			}
			if err := os.WriteFile(path+".lock", nil, 0600); err != nil {
				t.Fatal(err)
			}
			if compact() {
				t.Fatal("compacted with a young lock file")
			}
			old := now.Add(-2 * time.Hour)
			if err := os.Chtimes(path+".lock", old, old); err != nil {
				t.Fatal(err)
			}
			if !compact() {
				t.Fatal("did not compact with an old lock file")
			}
			info, err := os.Stat(path + ".lock")
			if err != nil || !info.ModTime().Equal(old) {
				t.Fatalf("lock age changed: %v, %v", info, err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatalf("compaction changed untouched lines: %v", err)
			}
		})
	}
}

func ageLock(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path+".lock", old, old); err != nil {
		t.Fatal(err)
	}
}
