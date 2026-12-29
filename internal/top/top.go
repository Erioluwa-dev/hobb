package top

import (
	"context"
	"fmt"
	"image/color"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

type Source interface{ Look() (Look, error) }
type Options struct {
	Interval      time.Duration
	NoColor, Once bool
	Width, Height int
	Output        io.Writer
}
type result struct {
	look Look
	err  error
}
type tick time.Time

type model struct {
	source                           Source
	opts                             Options
	look                             Look
	err                              error
	width, height                    int
	selected                         string
	open                             map[string]bool
	history                          []float64
	filter                           string
	filtering, paused, loading, help bool
	sort                             int
}

func newModel(s Source, o Options) *model {
	if o.Interval == 0 {
		o.Interval = 2 * time.Second
	}
	if o.Width == 0 {
		o.Width = 80
	}
	if o.Height == 0 {
		o.Height = 24
	}
	return &model{source: s, opts: o, width: o.Width, height: o.Height, open: map[string]bool{}}
}
func (m *model) fetch() tea.Cmd {
	if m.loading || m.source == nil {
		return nil
	}
	m.loading = true
	return func() tea.Msg { l, e := m.source.Look(); return result{l, e} }
}
func (m *model) timer() tea.Cmd {
	return tea.Tick(m.opts.Interval, func(t time.Time) tea.Msg { return tick(t) })
}
func (m *model) Init() tea.Cmd { return tea.Batch(m.fetch(), m.timer()) }
func (m *model) agents() []Agent {
	var a []Agent
	for _, v := range m.look.Agents {
		var ports []string
		for _, p := range v.Ports {
			ports = append(ports, strconv.Itoa(int(p)))
		}
		if strings.Contains(strings.ToLower(v.Name+" "+v.Tool+" "+strings.Join(ports, " ")), strings.ToLower(m.filter)) {
			a = append(a, v)
		}
	}
	if m.sort != 0 {
		sort.SliceStable(a, func(i, j int) bool {
			if m.sort == 1 {
				return a[i].CPU > a[j].CPU
			}
			return a[i].Memory > a[j].Memory
		})
	}
	return a
}
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = v.Width, v.Height
	case result:
		m.loading = false
		m.err = v.err
		if v.err == nil {
			m.look = v.look
			m.history = append(m.history, v.look.CPUBusy)
			if len(m.history) > 10 {
				m.history = m.history[len(m.history)-10:]
			}
		}
	case tick:
		if !m.paused {
			return m, tea.Batch(m.fetch(), m.timer())
		}
		return m, m.timer()
	case tea.KeyPressMsg:
		k := v.String()
		if k == "ctrl+c" {
			return m, tea.Quit
		}
		if m.filtering {
			switch k {
			case "esc", "enter":
				m.filtering = false
			case "backspace":
				r := []rune(m.filter)
				if len(r) > 0 {
					m.filter = string(r[:len(r)-1])
				}
			default:
				m.filter += v.Text
			}
			break
		}
		switch k {
		case "q":
			return m, tea.Quit
		case "/":
			m.filtering = true
			m.filter = ""
		case "s":
			m.sort = (m.sort + 1) % 3
		case "p":
			m.paused = !m.paused
		case "r":
			return m, m.fetch()
		case "?":
			m.help = !m.help
		case "enter":
			for _, a := range m.agents() {
				if m.selected == "" {
					m.selected = rowKey(a)
				}
				if rowKey(a) == m.selected {
					open, manual := m.open[m.selected]
					if !manual {
						open = a.State == Busy && len(a.Jobs) <= 3
					}
					m.open[m.selected] = !open
					break
				}
			}
		case "up", "k", "down", "j":
			a := m.agents()
			if len(a) > 0 {
				i := slices.IndexFunc(a, func(x Agent) bool { return rowKey(x) == m.selected })
				if k == "up" || k == "k" {
					i--
				} else {
					i++
				}
				m.selected = rowKey(a[max(0, min(i, len(a)-1))])
			}
		}
	}
	if m.selected != "" && !slices.ContainsFunc(m.agents(), func(a Agent) bool { return rowKey(a) == m.selected }) {
		m.selected = ""
	}
	return m, nil
}
func (m *model) View() tea.View {
	v := tea.NewView(Render(m, m.width, m.height))
	v.AltScreen = true
	return v
}
func Run(ctx context.Context, s Source, o Options) error {
	if o.Interval != 0 && o.Interval < time.Second {
		return fmt.Errorf("interval must be at least 1s")
	}
	out := o.Output
	if out == nil {
		out = os.Stdout
	}
	if f, ok := out.(*os.File); !ok || !term.IsTerminal(f.Fd()) {
		o.Once = true
	}
	m := newModel(s, o)
	if o.Once {
		v := m.fetch()().(result)
		if v.err != nil {
			return v.err
		}
		m.Update(v)
		_, e := fmt.Fprintln(out, Render(m, m.width, m.height))
		return e
	}
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithOutput(out)).Run()
	return err
}
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}
func cut(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return ansi.Truncate(clean(s), n, "…")
}
func pad(s string, n int) string {
	s = cut(s, n)
	return s + strings.Repeat(" ", max(0, n-lipgloss.Width(s)))
}
func size(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/float64(uint64(1)<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}
func age(d time.Duration) string {
	if d < 0 {
		return "?"
	}
	if d < time.Second {
		return "now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", d/time.Second)
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dd", d/(24*time.Hour))
}

func cores(n int) string {
	if n == 1 {
		return "1 core"
	}
	return fmt.Sprintf("%d cores", n)
}

func (m *model) paint(s string, c color.Color) string {
	_, noColor := os.LookupEnv("NO_COLOR")
	if m.opts.NoColor || noColor {
		return s
	}
	return lipgloss.NewStyle().Foreground(c).Render(s)
}
func section(s string, w int) string {
	s = "─ " + s + " "
	return s + strings.Repeat("─", max(0, w-lipgloss.Width(s)))
}
func right(s string, n int) string {
	s = cut(s, n)
	return strings.Repeat(" ", max(0, n-lipgloss.Width(s))) + s
}

func ports(ps []uint32, width int) string {
	if len(ps) == 0 {
		return ""
	}
	first := strconv.Itoa(int(ps[0]))
	if len(ps) > 1 {
		first += fmt.Sprintf(" +%d", len(ps)-1)
	}
	if lipgloss.Width(first) > width {
		return ""
	}
	return first
}

func amountPair(a, b uint64) string {
	if a >= 1<<30 && b >= 1<<30 {
		return fmt.Sprintf("%.1f of %.1f GB", float64(a)/float64(uint64(1)<<30), float64(b)/float64(uint64(1)<<30))
	}
	if a < 1<<30 && b < 1<<30 {
		return fmt.Sprintf("%d of %d MB", a>>20, b>>20)
	}
	return size(a) + " of " + size(b)
}

func (m *model) dim(s string) string { return m.paint(s, lipgloss.BrightBlack) }
func (m *model) selectedLine(s string) string {
	if m.opts.NoColor {
		return s
	}
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return s
	}
	return lipgloss.NewStyle().Reverse(true).Render(s)
}
func (m *model) meter(s string, ratio float64) string {
	c := color.Color(lipgloss.Green)
	if ratio > .95 {
		c = lipgloss.Red
	} else if ratio > .8 {
		c = lipgloss.Yellow
	}
	return m.paint(s, c)
}
func graph(history []float64, cpus int) string {
	var b strings.Builder
	for _, x := range history {
		i := 0
		if cpus > 0 {
			i = int(x / float64(cpus) * 7)
		}
		b.WriteRune([]rune("▁▂▃▄▅▆▇█")[max(0, min(7, i))])
	}
	if b.Len() == 0 {
		return "▁"
	}
	return b.String()
}
func shortState(s State) string {
	if s == Waiting {
		return "wait"
	}
	if s == Unknown {
		return "?"
	}
	return string(s)
}
func rule(width int, narrow bool, title string) string {
	if narrow && width < 40 {
		return strings.Repeat("─", width)
	}
	return section(title, width)
}

func rowKey(a Agent) string {
	if a.Key != "" {
		return a.Key
	}
	return a.ID
}

func (m *model) jobs(a Agent) ([]Job, int) {
	open, manual := m.open[rowKey(a)]
	if !open && (manual || a.State != Busy) {
		return nil, 0
	}
	jobs := slices.Clone(a.Jobs)
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].CPU > jobs[j].CPU })
	if !manual && len(jobs) > 3 {
		return jobs[:3], len(jobs) - 3
	}
	return jobs, 0
}

func eventTime(now, t time.Time) string {
	t = t.In(now.Location())
	year, month, day := now.Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, now.Location())
	if !t.Before(today) {
		return t.Format("15:04")
	}
	if t.After(now.AddDate(0, 0, -7)) {
		return t.Format("Mon 15:04")
	}
	return t.Format("02 Jan")
}

func briefEvent(s string) string {
	if name, ok := strings.CutPrefix(s, "archived an idle session in "); ok {
		name = strings.TrimSuffix(name, " freed")
		if project, amount, ok := strings.Cut(name, ", "); ok {
			return "archived " + project + ", freed " + amount
		}
		return "archived " + name
	}
	s = strings.Replace(s, " stopped because its memory limit was reached", " hit its memory limit", 1)
	return strings.Replace(s, " hit its memory cap at ", " hit limit at ", 1)
}

func (m *model) alerts(width int) []string {
	var lines []string
	add := func(message string, c color.Color) {
		message = clean(message)
		for message != "" {
			part := ansi.Truncate(message, width-2, "")
			if len(part) < len(message) {
				if i := strings.LastIndex(part, " "); i > 0 {
					part = part[:i]
				}
			}
			if part == "" {
				break
			}
			lines = append(lines, m.paint("! "+part, c))
			message = strings.TrimSpace(message[len(part):])
		}
	}
	for _, a := range m.look.Alerts {
		label := a.Text
		if width < 80 && a.Short != "" {
			label = a.Short
		}
		c := color.Color(lipgloss.Yellow)
		if a.Critical {
			c = lipgloss.Red
		}
		add(label, c)
	}
	for _, problem := range m.look.Problems {
		add(problem, lipgloss.Yellow)
	}
	if m.err != nil {
		add(m.err.Error(), lipgloss.Yellow)
	}
	return lines
}

func Render(m *model, width, height int) string {
	if width < 32 || height < 8 {
		return cut("pane is too small", width)
	}
	narrow := width < 80
	var head, room, events []string
	title := "hobb  on"
	if !m.look.Watcher.On {
		title = "hobb  " + m.paint("off", lipgloss.Yellow)
	}
	if n := len(m.look.Waiting); n > 0 {
		title += fmt.Sprintf("   %d waiting", n)
	}
	if m.look.Disk > 85 {
		title += fmt.Sprintf("   disk %d%%", m.look.Disk)
	}
	head = append(head, title)
	head = append(head, m.alerts(width)...)
	cpuRatio := 0.0
	if m.look.CPUs > 0 {
		cpuRatio = m.look.CPUBusy / float64(m.look.CPUs)
	}
	memRatio := 0.0
	if m.look.MemTotal > 0 {
		memRatio = float64(m.look.MemUsed) / float64(m.look.MemTotal)
	}
	cpu := m.meter(graph(m.history, m.look.CPUs), cpuRatio)
	if narrow {
		head = append(head, fmt.Sprintf("CPU %s %.1f/%d", cpu, m.look.CPUBusy, m.look.CPUs), "MEM "+amountPair(m.look.MemUsed, m.look.MemTotal))
	} else {
		used := max(0, min(12, int(memRatio*12)))
		bar := strings.Repeat("█", used) + strings.Repeat("░", 12-used)
		head = append(head, fmt.Sprintf("CPU %s  %.1f of %s     MEM %s %s", cpu, m.look.CPUBusy, cores(m.look.CPUs), m.meter(bar, memRatio), amountPair(m.look.MemUsed, m.look.MemTotal)))
	}
	if m.filtering || m.filter != "" {
		head = append(head, "filter: "+m.filter)
	}
	if m.paused {
		head = append(head, "paused")
	}
	if m.help {
		head = append(head, "↑/↓ or j/k  select", "enter  jobs     /  filter", "s  sort        p  pause", "r  refresh     ?  help", "q  quit")
	}
	head = append(head, rule(width, narrow, "AGENTS"))
	grid := agentGrid(width)
	head = append(head, grid.line(" ", "STATE", "AGENT", "NAME", "CPU", "MEM", "QUIET", "PORTS", "WHY"))
	var rows []string
	selected, span := 0, 1
	for _, a := range m.agents() {
		active := m.selected != "" && rowKey(a) == m.selected
		mark := " "
		if active {
			selected = len(rows)
			mark = ">"
		}
		state := string(a.State)
		if narrow {
			state = shortState(a.State)
		}
		tool := a.Tool
		if tool == "commandcode" {
			tool = "cmdcode"
		}
		line := grid.line(mark, state, tool, a.Name, percent(a.CPU), size(a.Memory), age(a.Quiet), ports(a.Ports, grid.port), a.Why)
		if active {
			line = m.selectedLine(line)
		} else if a.State == Busy {
			line = strings.Replace(line, state, m.paint(state, lipgloss.Green), 1)
		}
		rows = append(rows, line)
		jobs, more := m.jobs(a)
		if active {
			span += len(jobs)
		}
		for i, j := range jobs {
			branch := "├ "
			if i == len(jobs)-1 && more == 0 {
				branch = "└ "
			}
			rows = append(rows, grid.line(" ", "", "", branch+j.Name, percent(j.CPU), size(j.Memory), "", ports(j.Ports, grid.port), ""))
		}
		if more > 0 {
			rows = append(rows, m.dim(grid.line(" ", "", "", fmt.Sprintf("└ +%d more", more), "", "", "", "", "")))
		}
	}
	if len(rows) == 0 {
		rows = append(rows, "  No agents to show.")
	}
	room = append(room, rule(width, narrow, "ROOM"))
	if len(m.look.Holding)+len(m.look.Waiting) == 0 {
		room = append(room, m.dim(fmt.Sprintf("%s and %s free", size(m.look.FreeMemory), cores(m.look.FreeCPUs))))
	} else {
		if !narrow {
			room = append(room, fmt.Sprintf(" %-5s %-12s %-12s %8s %5s %6s  %s", "STATE", "AGENT", "JOB", "MEM", "CORES", "TIME", "SHORT"))
		}
		add := func(h Hold, state string) {
			elapsed := "?"
			if !h.Since.IsZero() && !m.look.Time.IsZero() {
				elapsed = age(m.look.Time.Sub(h.Since))
			}
			need := ""
			if state == "wait" {
				var parts []string
				if h.Memory > m.look.FreeMemory {
					parts = append(parts, size(h.Memory-m.look.FreeMemory))
				}
				if h.CPUs > m.look.FreeCPUs {
					parts = append(parts, cores(h.CPUs-m.look.FreeCPUs))
				}
				if len(parts) > 0 {
					need = strings.Join(parts, " and ")
				}
			}
			if narrow {
				room = append(room, fmt.Sprintf("%s %s %s %s", state, cut(h.Agent, max(3, width-23)), size(h.Memory), cores(h.CPUs)))
			} else {
				room = append(room, fmt.Sprintf(" %-5s %s %s %8s %5d %6s  %s", state, pad(h.Agent, 12), pad(h.Job, 12), size(h.Memory), h.CPUs, elapsed, need))
			}
		}
		for _, h := range m.look.Holding {
			add(h, "hold")
		}
		for _, h := range m.look.Waiting {
			add(h, "wait")
		}
	}
	if len(m.look.Events) > 0 {
		events = make([]string, len(m.look.Events)+1)
	}

	footer := ""
	if !narrow {
		footer = m.dim("enter jobs  / filter  s sort  p pause  ? help  q quit")
	}
	available := height - len(head)
	if footer != "" {
		available--
	}
	// Keep event history visible while giving selection the remaining space.
	evCount := 0
	if len(events) > 0 && available >= 6 {
		evCount = min(len(events), max(4, available/3))
	}
	// Give expanded jobs priority over older events.
	reserve := max(3, span+2)
	evCount = min(evCount, max(0, available-reserve))
	if evCount == 1 {
		evCount = 0
	}

	roomCount := min(len(room), max(0, available-evCount-reserve))
	if roomCount == 1 {
		roomCount = 0
	}
	rowCount := max(1, available-evCount-roomCount)
	start := 0
	if selected+span > rowCount-1 && len(rows) > rowCount && selected > 0 {
		start = max(0, selected-max(0, rowCount-span-2))
		if rowCount > 1 {
			rowCount--
		}
	}
	end := min(len(rows), start+rowCount)
	if end < len(rows) && end > selected+1 {
		end--
	}

	lines := append([]string{}, head...)
	if start > 0 && available-evCount-roomCount > 1 {
		lines = append(lines, m.dim(fmt.Sprintf("  %d more above", start)))
	}
	lines = append(lines, rows[start:end]...)
	if end < len(rows) && len(lines) < len(head)+available-evCount-roomCount {
		lines = append(lines, m.dim(fmt.Sprintf("  %d more below", len(rows)-end)))
	}
	lines = append(lines, room[:roomCount]...)
	eventsSpace := height - len(lines)
	if footer != "" {
		eventsSpace--
	}
	if evCount > 0 {
		events[0] = rule(width, narrow, "WHAT HOBB DID")
		timeWidth := 0
		for _, e := range m.look.Events[:min(len(m.look.Events), eventsSpace-1)] {
			timeWidth = max(timeWidth, lipgloss.Width(eventTime(m.look.Time, e.Time)))
		}
		for i, e := range m.look.Events[:min(len(m.look.Events), eventsSpace-1)] {
			stamp := eventTime(m.look.Time, e.Time)
			label := e.Text
			if narrow {
				label = briefEvent(label)
			}
			events[i+1] = m.dim(pad(stamp, timeWidth)) + "  " + cut(label, width-timeWidth-2)
		}
	}

	if evCount > 0 {
		for _, e := range events[:min(len(events), eventsSpace)] {
			lines = append(lines, e)
		}
	}
	if footer != "" {
		for len(lines) < height-1 {
			lines = append(lines, "")
		}
		lines = append(lines, footer)
	}
	for i, s := range lines {
		lines[i] = ansi.Truncate(strings.TrimRight(s, " "), width, "…")
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

type grid struct{ name, port, why int }

func agentGrid(width int) grid {
	if width < 80 {
		return grid{name: width - 22}
	}
	// The fixed columns and their spaces take 42 cells.
	port := min(14, width-70)
	name := width - 42 - port
	if width < 110 {
		return grid{name: name, port: port}
	}
	limit := 44
	if width >= 140 {
		limit = 60
	}
	name = min(limit, name-20)
	return grid{name, port, width - 43 - name - port}
}

func percent(cpu float64) string { return fmt.Sprintf("%.0f%%", cpu) }

func (g grid) line(mark, state, tool, name, cpu, mem, quiet, port, why string) string {
	if g.port == 0 {
		return fmt.Sprintf("%s %-5s %s %5s %7s", mark, state, pad(name, g.name), cpu, mem)
	}
	line := fmt.Sprintf("%s %-7s %s %s %6s %8s %5s %s", mark, state, pad(tool, 8), pad(name, g.name), cpu, mem, quiet, pad(port, g.port))
	if g.why > 0 {
		line += " " + cut(why, g.why)
	}
	return line
}
