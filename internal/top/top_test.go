package top

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"charm.land/lipgloss/v2"
)

func TestFramesFit(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.look = Look{CPUs: 4, CPUBusy: 1.2, MemTotal: 8 << 30, Agents: []Agent{{ID: "one", Name: "界界\x1b[31mhello", State: Busy}}}
	for _, size := range [][2]int{{160, 45}, {120, 32}, {80, 24}, {40, 30}, {32, 12}, {20, 5}} {
		frame := Render(m, size[0], size[1])
		for _, line := range strings.Split(frame, "\n") {
			if lipgloss.Width(line) > size[0] || strings.Contains(line, "\x1b") {
				t.Fatalf("%dx%d: %q", size[0], size[1], line)
			}
		}
	}
}

func TestControls(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.look = Look{Agents: []Agent{{ID: "a", Name: "Alpha", State: Busy, CPU: 1, Ports: []uint32{3000}}, {ID: "b", Name: "Beta", State: Idle, CPU: 9}}}
	m.selected = "a"
	m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if m.selected != "a" {
		t.Fatal("selection moved when sorted")
	}
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "3000" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got := m.agents(); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("port filter: %+v", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if !m.paused {
		t.Fatal("pause did not toggle")
	}
}

type slowSource struct {
	start   chan struct{}
	release chan struct{}
}

func (s slowSource) Look() (Look, error) { close(s.start); <-s.release; return Look{}, nil }
func TestLookDoesNotOverlap(t *testing.T) {
	s := slowSource{make(chan struct{}), make(chan struct{})}
	m := newModel(s, Options{})
	cmd := m.fetch()
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	<-s.start
	if m.fetch() != nil {
		t.Fatal("second look started")
	}
	_, next := m.Update(tick(time.Now()))
	if next == nil {
		t.Fatal("timer stopped")
	}
	if !m.loading {
		t.Fatal("look no longer marked running")
	}
	close(s.release)
	m.Update(<-done)
	if m.loading {
		t.Fatal("look still marked running")
	}
}

func TestGolden(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 54, 0, 0, time.UTC)
	m := newModel(nil, Options{NoColor: true})
	m.look = Look{Time: now, Watcher: Watcher{On: true, Seen: now.Add(-3 * time.Second)}, CPUs: 4, CPUBusy: 2.1, MemUsed: 44 << 27, MemTotal: 78 << 27, Disk: 87, FreeMemory: 2 << 30, FreeCPUs: 1,
		Agents: []Agent{
			{ID: "a", Tool: "worker", Name: "map-maker", State: Busy, CPU: 182, Memory: 29 << 27, Ports: []uint32{3000}, Why: "building the map", Jobs: []Job{{Name: "next build", CPU: 180, Memory: 27 << 27, Ports: []uint32{3000}}}},
			{ID: "b", Tool: "worker", Name: "Update the admin page", State: Idle, Memory: 347 << 20, Ports: []uint32{3110, 3111}, Quiet: 48 * time.Hour},
			{ID: "c", Tool: "worker", Name: "A long agent name for a task that exceeds forty four cells", State: Waiting, Why: "waiting for room"},
			{ID: "d", Tool: "worker", Name: "地図作成", State: Shell}, {ID: "e", Name: "cedar", State: Ended}, {ID: "f", Name: "birch", State: Unknown}, {ID: "g", Name: "elm", State: Busy}, {ID: "h", Name: "ash", State: Idle}, {ID: "i", Name: "pine", State: Waiting}},
		Holding: []Hold{{Agent: "map-maker", Job: "next build", Memory: 3 << 30, CPUs: 2, Since: now.Add(-time.Hour)}, {Agent: "elm", Job: "tests", Memory: 1 << 30, CPUs: 1, Since: now.Add(-time.Minute)}},
		Waiting: []Hold{{Agent: "reader", Job: "cargo test", Memory: 3 << 30, CPUs: 2, Since: now.Add(-5 * time.Minute)}, {Agent: "pine", Job: "build", Memory: 4 << 30, CPUs: 3, Since: now.Add(-time.Minute)}},
		Alerts:  []Alert{{Text: "disk space is low"}}, Problems: []string{"archive status unavailable"}}
	for i := 0; i < 12; i++ {
		m.look.Events = append(m.look.Events, Event{Time: now.Add(-time.Duration(i) * time.Minute), Text: fmt.Sprintf("job %d stopped because its memory limit was reached", i)})
	}
	m.selected = "a"
	m.open["a"] = true
	m.history = []float64{1, 1.5, 2.1, 3.4, 2.6, 2, 1.1}
	for _, s := range [][2]int{{160, 45}, {120, 32}, {80, 24}, {40, 30}, {32, 12}, {20, 5}} {
		checkFrame(t, m, "", s[0], s[1])
	}
}

func TestCrowdedGolden(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.Update(result{look: crowded()})
	m.history = []float64{1, 1, 2, 2, 3, 3, 2, 3, 3, 3.2}
	for _, s := range [][2]int{{120, 34}, {80, 24}, {40, 30}} {
		checkFrame(t, m, "crowded-", s[0], s[1])
	}
}

func checkFrame(t *testing.T, m *model, prefix string, w, h int) {
	t.Helper()
	name := fmt.Sprintf("testdata/%s%dx%d.golden", prefix, w, h)
	got := Render(m, w, h) + "\n"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(name, []byte(got), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs", name)
	}
}

func TestGridAndSelection(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.look.Watcher.On = true
	for i := 0; i < 20; i++ {
		m.look.Agents = append(m.look.Agents, Agent{ID: fmt.Sprint(i), Name: fmt.Sprintf("agent-%02d", i), State: Busy, CPU: 11, Memory: 222 << 20, Ports: []uint32{3333}, Jobs: []Job{{Name: "job-name", CPU: 44, Memory: 555 << 20, Ports: []uint32{6666}}}})
	}
	for i := 0; i < 20; i++ {
		m.selected = fmt.Sprint(i)
		if frame := Render(m, 32, 12); !strings.Contains(frame, fmt.Sprintf("agent-%02d", i)) {
			t.Errorf("selected agent %d missing:\n%s", i, frame)
		}
	}
	m.selected = "0"
	m.open["0"] = true
	frame := Render(m, 120, 32)
	var agent, job string
	for _, line := range strings.Split(frame, "\n") {
		if strings.Contains(line, "agent-00") {
			agent = line
		}
		if strings.Contains(line, "job-name") {
			job = line
		}
	}
	for _, pair := range [][2]string{{"11%", "44%"}, {"222 MB", "555 MB"}, {"3333", "6666"}} {
		a, b := strings.Index(agent, pair[0]), strings.Index(job, pair[1])
		if a < 0 || b < 0 || lipgloss.Width(agent[:a]) != lipgloss.Width(job[:b]) {
			t.Errorf("columns %q and %q do not align:\n%s\n%s", pair[0], pair[1], agent, job)
		}
	}
}

func TestBusyPreview(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	a := Agent{Key: "pid:1", Name: "first", State: Idle, Jobs: []Job{{Name: "hidden"}}}
	b := Agent{Key: "pid:2", Name: "second", State: Busy}
	for i := 1; i <= 12; i++ {
		b.Jobs = append(b.Jobs, Job{Name: fmt.Sprintf("task-%02d", i), CPU: float64(i)})
	}
	m.Update(result{look: Look{Agents: []Agent{a, b}}})
	frame := Render(m, 120, 34)
	if strings.Contains(frame, ">") || strings.Index(frame, "first") > strings.Index(frame, "second") || strings.Contains(frame, "hidden") || strings.Count(frame, "task-") != 3 || !strings.Contains(frame, "+9 more") || strings.Index(frame, "task-12") > strings.Index(frame, "task-11") {
		t.Fatal(frame)
	}
	for _, key := range []rune{'j', 'j', tea.KeyEnter} {
		m.Update(tea.KeyPressMsg{Code: key})
	}
	m.Update(result{look: Look{Agents: []Agent{b, a}}})
	frame = Render(m, 120, 34)
	if !strings.Contains(frame, "> busy") || strings.Count(frame, "task-") != 12 || strings.Contains(frame, "hidden") {
		t.Fatal(frame)
	}
}

func crowded() Look {
	now := time.Date(2026, 12, 29, 21, 21, 0, 0, time.UTC)
	l := Look{Time: now, Watcher: Watcher{On: true}, CPUs: 4, CPUBusy: 3.2, MemUsed: 6 << 30, MemTotal: 8 << 30, FreeMemory: 1 << 30, FreeCPUs: 1,
		Alerts: []Alert{{Critical: true, Short: "3 services failed", Text: "3 services failed: orchard-index.service, harbor-preview.service, lantern-sync.service"}},
		Events: []Event{
			{Time: now, Text: "archived an idle session in projects, 83 MB freed"},
			{Time: now.AddDate(0, 0, -1), Text: "build hit its memory cap at 2 GB"},
			{Time: now.AddDate(0, 0, -5), Text: "released port 7400"},
		},
	}
	for i, name := range strings.Fields("orchard harbor lantern willow summit garden ridge bay field dune cove inlet moss brook") {
		a := Agent{Key: name, ID: name, Name: name, Tool: "worker", State: Idle, Quiet: time.Duration(i) * time.Hour, Memory: uint64(110+i*9) << 20}
		if i >= 10 {
			a.ID = ""
			a.Key = fmt.Sprintf("pid:%d", 700+i)
			a.State = Unknown
			a.Quiet = -1
		}
		l.Agents = append(l.Agents, a)
	}
	a := &l.Agents[0]
	a.State, a.CPU, a.Memory, a.Why = Busy, 282, 3<<30, "building the index"
	for i := 1; i <= 12; i++ {
		a.Jobs = append(a.Jobs, Job{Name: fmt.Sprintf("index %02d", i), CPU: float64(3 * i), Memory: uint64(i*33) << 20})
	}
	l.Agents[1].Tool = "commandcode"
	l.Agents[1].Quiet = 28 * time.Second
	l.Agents[1].Ports = []uint32{7400, 7401}
	l.Agents[2].Quiet = 5 * time.Minute
	l.Agents[3].Quiet = 72 * time.Hour
	return l
}

func TestDashboardWidths(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	l := crowded()
	l.Events = append(l.Events, Event{Time: l.Time.AddDate(0, 0, -8), Text: "older"})
	m.Update(result{look: l})
	for _, width := range []int{40, 80, 109, 110, 120} {
		frame := Render(m, width, 40)
		if strings.Contains(frame, "0 waiting") || strings.Contains(frame, "WHY") != (width >= 110) || !strings.Contains(frame, "Mon 21:21") || !strings.Contains(frame, "21 Dec") {
			t.Errorf("%d: %s", width, frame)
		}
		want := []string{"3 services failed", "archived projects, freed 83", "  ? "}
		if width >= 80 {
			want = []string{"QUIET", "28s", "5m", "3d", "unknown", "cmdcode", "lantern-sync.service"}
		}
		for _, s := range want {
			if !strings.Contains(frame, s) {
				t.Errorf("%d missing %q", width, s)
			}
		}
	}
}

func TestExpandedJobsInShortWindow(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.Update(result{look: crowded()})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	frame := Render(m, 80, 24)
	if strings.Count(frame, "index ") != 12 {
		t.Fatal(frame)
	}
}

func TestAlertSeverityAndWrapping(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.look.Alerts = []Alert{{Critical: true, Text: "critical issue"}, {Text: "warning issue"}}
	for _, width := range []int{32, 80} {
		lines := m.alerts(width)
		for _, line := range lines {
			if !strings.HasPrefix(line, "! ") || lipgloss.Width(line) > width {
				t.Errorf("%d: %q", width, line)
			}
		}
		if len(lines) < 2 {
			t.Errorf("alerts should have separate lines: %q", lines)
		}
	}
}

func TestEventTextAlignment(t *testing.T) {
	now := time.Date(2026, 12, 29, 21, 21, 0, 0, time.UTC)
	m := newModel(nil, Options{NoColor: true})
	m.look = Look{Time: now, Events: []Event{{Time: now, Text: "first event"}, {Time: now.AddDate(0, 0, -1), Text: "second event"}}}
	frame := Render(m, 80, 30)
	var a, b int
	for _, line := range strings.Split(frame, "\n") {
		if i := strings.Index(line, "first event"); i >= 0 {
			a = i
		}
		if i := strings.Index(line, "second event"); i >= 0 {
			b = i
		}
	}
	if a == 0 || a != b {
		t.Fatalf("events do not align: %s", frame)
	}
}

func TestBriefArchiveEvent(t *testing.T) {
	if got := briefEvent("archived an idle session in projects, 83 MB freed"); got != "archived projects, freed 83 MB" {
		t.Fatal(got)
	}
}

func TestAlertColors(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	// An unset NO_COLOR allows colors, so remove the variable for this test.
	os.Unsetenv("NO_COLOR")
	m := newModel(nil, Options{})
	m.look.Alerts = []Alert{{Critical: true, Text: "critical"}, {Text: "warning"}}
	lines := m.alerts(80)
	if len(lines) != 2 || lines[0] != m.paint("! critical", lipgloss.Red) || lines[1] != m.paint("! warning", lipgloss.Yellow) {
		t.Fatalf("alert colors: %q", lines)
	}
}

func TestCrowdedFrameFitsEveryWidth(t *testing.T) {
	m := newModel(nil, Options{NoColor: true})
	m.look = crowded()
	m.look.Alerts = append(m.look.Alerts, Alert{Text: strings.Repeat("long alert 界 ", 20)})
	for width := 1; width <= 200; width++ {
		frame := Render(m, width, 40)
		for _, line := range strings.Split(frame, "\n") {
			if lipgloss.Width(line) > width {
				t.Fatalf("width %d: %q", width, line)
			}
		}
	}
}
