package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

const lookID = "aaaaaaaa-1111-2222-3333-444444444444"

// fakeMachine holds one idle session, pid 100, in a tmux pane nobody looks at.
func fakeMachine(t *testing.T) *sources {
	t.Helper()
	t.Setenv("HOBB_HOME", t.TempDir())
	t.Setenv(kill.LogEnv, "")
	now := time.Now()
	procs := map[int32]*activity.Proc{100: {Pid: 100, PPid: 20, Comm: "claude", Args: []string{"claude"}, Cwd: "/work/a",
		StartTicks: 100, Started: now.Add(-20 * time.Hour)}}
	self := int32(os.Getpid())
	table := []model.ProcInfo{
		{Pid: self, PPid: 1, Name: "hobb", Created: 1},
		{Pid: 10, PPid: 1, Name: "tmux: server", Created: 2},
		{Pid: 20, PPid: 10, Name: "bash", Created: 3},
		{Pid: 100, PPid: 20, Name: "claude", Created: 1000},
	}
	return &sources{
		list: func() ([]model.ProcInfo, error) { return table, nil },
		take: func(idle time.Duration, _ func(string)) (activity.Report, error) {
			return activity.Build(activity.Input{Now: now, Procs: procs, IdleLimit: idle, Claude: []activity.ClaudeRecord{{
				Pid: 100, ProcStart: "100", SessionID: lookID, Cwd: "/work/a", Status: "idle",
				UpdatedAt: now.Add(-14 * time.Hour).UnixMilli()}}}), nil
		},
		panes:     func() ([]byte, error) { return []byte("20 0\n"), nil },
		hasTTY:    func(int32) (bool, error) { return true, nil },
		listening: func(int32) ([]uint32, error) { return nil, nil },
	}
}

func verdictOn(t *testing.T, m *sources) (bool, string) {
	t.Helper()
	l, err := m.look(12 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Report.Sessions) != 1 {
		t.Fatalf("%+v", l.Report.Sessions)
	}
	return autoarchive.Archivable(l.Report, l.Report.Sessions[0], l.Facts, time.Now(), 12*time.Hour)
}

func TestLookGathersWhatTheRulesNeed(t *testing.T) {
	m := fakeMachine(t)
	if ok, why := verdictOn(t, m); !ok {
		t.Fatal(why)
	}
	l, err := m.look(12 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	self := int32(os.Getpid())
	if l.Facts.Created[100] != 1000 || l.Facts.Parents[100] != 20 || !l.Facts.Ancestors[self] {
		t.Fatalf("%+v", l.Facts)
	}
}

func TestLookRefusesWhatItCannotRead(t *testing.T) {
	boom := errors.New("boom")
	text := func(s string) func() ([]byte, error) { return func() ([]byte, error) { return []byte(s), nil } }
	write := func(t *testing.T, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(os.Getenv("HOBB_HOME"), name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]struct {
		change func(*testing.T, *sources)
		why    string
	}{
		"tmux says nothing":  {func(_ *testing.T, m *sources) { m.panes = text("") }, "terminal"},
		"tmux says rubbish":  {func(_ *testing.T, m *sources) { m.panes = text("20 0\nlost server\n") }, "terminal"},
		"tmux cannot be run": {func(_ *testing.T, m *sources) { m.panes = func() ([]byte, error) { return nil, boom } }, "terminal"},
		"someone is looking": {func(_ *testing.T, m *sources) { m.panes = text("20 1\n") }, "terminal is attached"},
		"ports unreadable": {func(_ *testing.T, m *sources) {
			m.listening = func(int32) ([]uint32, error) { return nil, boom }
		}, "listening"},
		"a scan warning": {func(_ *testing.T, m *sources) {
			take := m.take
			m.take = func(idle time.Duration, warn func(string)) (activity.Report, error) {
				warn("bad record")
				return take(idle, warn)
			}
		}, "incomplete"},
		"keep list broken": {func(t *testing.T, _ *sources) { write(t, "archive-keep.json", "{") }, "keep list"},
		"claims broken":    {func(t *testing.T, _ *sources) { write(t, "inquiries.jsonl", "{torn\n") }, "claims"},
		"launches broken":  {func(t *testing.T, _ *sources) { write(t, "sessions.jsonl", "{torn\n") }, "launched"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m := fakeMachine(t)
			c.change(t, m)
			if ok, why := verdictOn(t, m); ok || !strings.Contains(why, c.why) {
				t.Fatalf("ok=%v why=%q, want %q", ok, why, c.why)
			}
		})
	}
}

func TestLookFailsWithoutTheProcessTableOrReport(t *testing.T) {
	boom := errors.New("boom")
	for name, change := range map[string]func(*sources){
		"table error":    func(m *sources) { m.list = func() ([]model.ProcInfo, error) { return nil, boom } },
		"an empty table": func(m *sources) { m.list = func() ([]model.ProcInfo, error) { return nil, nil } },
		"report error": func(m *sources) {
			m.take = func(time.Duration, func(string)) (activity.Report, error) { return activity.Report{}, boom }
		},
		"table without us": func(m *sources) {
			m.list = func() ([]model.ProcInfo, error) { return []model.ProcInfo{{Pid: 100}}, nil }
		},
	} {
		m := fakeMachine(t)
		change(m)
		if l, err := m.look(12 * time.Hour); err == nil {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

func TestLookReadsTheSessionRecordAnew(t *testing.T) {
	m := fakeMachine(t)
	l, err := m.look(12 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"pid":100,"procStart":"100","status":"busy"}`
	if err := os.WriteFile(filepath.Join(dir, "sessions", "100.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if l.Facts.Record == nil {
		t.Fatal("no record reader")
	}
	if r, err := l.Facts.Record(100, 100); err != nil || r.Status != "busy" {
		t.Fatalf("%+v %v", r, err)
	}
}
