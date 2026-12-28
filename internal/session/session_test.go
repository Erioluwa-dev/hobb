package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func TestFoldInterleavedSessionsAndBadLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	events := []Event{
		{Kind: Start, Time: at(0), Session: "aaa", Cwd: `C:\a`, Worktree: `C:\a`, Agent: "claude", AgentPid: 12, AgentCreated: 1200},
		{Kind: Start, Time: at(1), Session: "bbb", Worktree: `C:\b`, Agent: "claude", AgentPid: 13, AgentCreated: 1300},
		{Kind: Mark, Time: at(2), Session: "aaa", ToolUse: "t1"},
		{Kind: Launch, Time: at(3), Session: "bbb", Root: 40, RootCreated: 4000},
		{Kind: Launch, Time: at(4), Session: "aaa", Root: 50, RootCreated: 5000},
		{Kind: Launch, Time: at(5), Session: "aaa", Root: 50, RootCreated: 5000},
		{Kind: End, Time: at(6), Session: "bbb"},
	}
	for i, e := range events {
		if err := Append(path, e); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			// A torn line and garbage between good ones.
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(`{"kind":"launch","sess` + "\nnot json\n{}\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, bad, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != 3 {
		t.Fatalf("want 3 bad lines, got %v", bad)
	}
	if len(got) != 2 || got[0].ID != "aaa" || got[1].ID != "bbb" {
		t.Fatalf("sessions %+v", got)
	}
	a, b := got[0], got[1]
	if a.AgentPid != 12 || a.AgentCreated != 1200 || a.Worktree != `C:\a` || !a.Ended.IsZero() {
		t.Fatalf("a %+v", a)
	}
	if len(a.Groups) != 1 || a.Groups[0].Root != 50 || a.Groups[0].Created != 5000 {
		t.Fatalf("a groups %+v (duplicate launch must fold to one)", a.Groups)
	}
	if len(b.Groups) != 1 || b.Groups[0].Root != 40 || !b.Ended.Equal(at(6)) {
		t.Fatalf("b %+v", b)
	}
	if f, ok := NewIndex(got).LaunchedBy(40, 4000); !ok || f.ID != "bbb" || !f.Ended || f.AgentPid != 13 {
		t.Fatalf("index %+v %t", f, ok)
	}
	if _, ok := NewIndex(got).LaunchedBy(40, 4001); ok {
		t.Fatal("index matched on pid alone")
	}
}

func TestReadMissingFileIsEmpty(t *testing.T) {
	got, bad, err := Load(filepath.Join(t.TempDir(), "none.jsonl"))
	if err != nil || len(got) != 0 || len(bad) != 0 {
		t.Fatalf("%v %v %v", got, bad, err)
	}
}

func TestResumeRestartsSession(t *testing.T) {
	got := Fold([]Event{
		{Kind: Start, Time: at(0), Session: "a", AgentPid: 1, AgentCreated: 1},
		{Kind: End, Time: at(1), Session: "a"},
		{Kind: Start, Time: at(2), Session: "a", AgentPid: 2, AgentCreated: 2},
	})
	if len(got) != 1 || !got[0].Ended.IsZero() || got[0].AgentPid != 2 || !got[0].Started.Equal(at(0)) {
		t.Fatalf("%+v", got)
	}
}

func TestEventsWithoutStartStillFold(t *testing.T) {
	got := Fold([]Event{{Kind: Launch, Time: at(0), Session: "x", Root: 4, RootCreated: 4}})
	if len(got) != 1 || len(got[0].Groups) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestConcurrentAppendsKeepWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := Event{Kind: Launch, Time: at(i), Session: strings.Repeat("s", 200), Root: int32(i + 1), RootCreated: int64(i + 1)}
			if err := Append(path, e); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, bad, err := Load(path)
	if err != nil || len(bad) != 0 || len(got) != 1 || len(got[0].Groups) != 40 {
		t.Fatalf("bad %v err %v groups %d", bad, err, len(got[0].Groups))
	}
}

func TestFindPrefix(t *testing.T) {
	ss := []Session{{ID: "ab12cd34-1"}, {ID: "ab12cd34-2"}, {ID: "ff00"}}
	if s, err := Find(ss, "ff"); err != nil || s.ID != "ff00" {
		t.Fatalf("%v %v", s, err)
	}
	if s, err := Find(ss, "ab12cd34-2"); err != nil || s.ID != "ab12cd34-2" {
		t.Fatalf("%v %v", s, err)
	}
	if _, err := Find(ss, "ab12"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := Find(ss, "zz"); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := Find(ss, ""); err == nil {
		t.Fatal("empty prefix matched")
	}
}

func TestMarkFor(t *testing.T) {
	s := Session{Marks: []MarkAt{{ToolUse: "t1", At: at(1)}, {ToolUse: "t2", At: at(2)}}}
	if m, ok := s.MarkFor("t1"); !ok || !m.Equal(at(1)) {
		t.Fatalf("by id: %v", m)
	}
	if m, ok := s.MarkFor("t9"); !ok || !m.Equal(at(2)) {
		t.Fatalf("fallback: %v", m)
	}
	if _, ok := (Session{}).MarkFor(""); ok {
		t.Fatal("mark without any")
	}
}

func TestSoleCallRequiresAnOpenIdentifiedCall(t *testing.T) {
	open := Session{ID: "s", Marks: []MarkAt{{ToolUse: "t1", At: time.UnixMilli(1000)}}}
	if !SoleCall([]Session{open}, "s", 0, time.UnixMilli(2000), 1500, nil) {
		t.Fatal("sole call in its window was not accepted")
	}
	if SoleCall([]Session{open}, "s", 0, time.UnixMilli(2000), 2100, nil) {
		t.Fatal("process created after the completion was accepted")
	}
	closed := Session{ID: "s", Marks: []MarkAt{{ToolUse: "t1", At: time.UnixMilli(1000), Done: time.UnixMilli(2000)}}}
	if SoleCall([]Session{closed}, "s", 0, time.UnixMilli(3000), 2500, nil) {
		t.Fatal("closed call was accepted on a later completion")
	}
	noID := Session{ID: "s", Marks: []MarkAt{{At: time.UnixMilli(1000)}}}
	if SoleCall([]Session{noID}, "s", 0, time.UnixMilli(2000), 1500, nil) {
		t.Fatal("call without a tool use id was accepted")
	}
}

func TestPathFollowsHome(t *testing.T) {
	t.Setenv("HOBB_HOME", `C:\fp`)
	if p, err := Path(); err != nil || p != filepath.Join(`C:\fp`, "sessions.jsonl") {
		t.Fatalf("%q %v", p, err)
	}
}

func TestFoldAdopt(t *testing.T) {
	got := Fold([]Event{
		{Kind: Start, Time: at(0), Session: "old", AgentPid: 5, AgentCreated: 50},
		{Kind: Launch, Time: at(1), Session: "old", Root: 40, RootCreated: 400},
		{Kind: Start, Time: at(2), Session: "new", AgentPid: 5, AgentCreated: 50},
		{Kind: Adopt, Time: at(3), Session: "new", From: "old"},
		{Kind: Launch, Time: at(4), Session: "new", Root: 41, RootCreated: 410},
	})
	old, nw := got[0], got[1]
	if len(old.Groups) != 0 || !old.Ended.Equal(at(3)) || !old.Handover {
		t.Fatalf("old %+v", old)
	}
	if len(nw.Groups) != 2 || nw.Groups[0].Root != 40 || nw.Groups[1].Root != 41 {
		t.Fatalf("new %+v", nw.Groups)
	}
	if h := Handoffs(got, "third", 5, 50); len(h) != 1 || h[0].ID != "new" {
		t.Fatalf("handoffs %+v", h)
	}
	pending := Fold([]Event{
		{Kind: Start, Time: at(0), Session: "s", AgentPid: 5, AgentCreated: 50},
		{Kind: End, Time: at(1), Session: "s", Handover: true},
	})
	if pending[0].Fact().Ended {
		t.Fatal("a handed-over session must not read as ended before adoption")
	}
	if h := Handoffs(got, "third", 5, 51); len(h) != 0 {
		t.Fatalf("handoff across processes %+v", h)
	}
}

func TestOldLaunchEventWithoutProvenFieldReadsAsInferred(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	raw := `{"kind":"start","time":"2026-11-14T09:00:00Z","session":"old","agent":"claude","agentPid":12,"agentCreated":1200}` + "\n" +
		`{"kind":"launch","time":"2026-11-14T09:00:01Z","session":"old","root":40,"rootCreated":4000}` + "\n" +
		`{"kind":"launch","time":"2026-11-14T09:00:02Z","session":"old","root":41,"rootCreated":4100,"proven":true}` + "\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	got, bad, err := Load(path)
	if err != nil || len(bad) != 0 {
		t.Fatalf("load: %v %v", err, bad)
	}
	if len(got) != 1 || len(got[0].Groups) != 2 {
		t.Fatalf("sessions %+v", got)
	}
	if got[0].Groups[0].Proven {
		t.Fatalf("old launch event without proven field read as proven: %+v", got[0].Groups[0])
	}
	if !got[0].Groups[1].Proven {
		t.Fatalf("proven launch event read as inferred: %+v", got[0].Groups[1])
	}
	idx := NewIndex(got)
	if f, ok := idx.LaunchedBy(40, 4000); !ok || f.Proven {
		t.Fatalf("index for old event: %+v %t", f, ok)
	}
	if f, ok := idx.LaunchedBy(41, 4100); !ok || !f.Proven {
		t.Fatalf("index for proven event: %+v %t", f, ok)
	}
}
