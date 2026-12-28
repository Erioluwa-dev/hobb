package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/history"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// recording is the history a watch keeps. It opens with the first round, and
// again after another watch that had it ended.
type recording struct {
	store  *history.Store
	rec    *history.Recorder
	starts time.Time // up to when starts were counted
}

func (h *recording) add(r activity.Report, m health.Result, every time.Duration) error {
	if h.store == nil {
		dir, err := history.Dir()
		if err != nil {
			return err
		}
		s, err := history.Open(dir)
		if err != nil {
			return err
		}
		// Rounds take a little longer than the interval; two missed are a gap.
		h.store, h.rec = s, history.NewRecorder(s.Key, projects(gitinfo.New()), 3*every+10*time.Second, s.Ended)
		h.starts = r.Time
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	s := history.Sample{Time: r.Time, Boot: string(boot), Uses: r.Uses, Waiting: m.CPUWait, Kills: m.Kills}
	for _, d := range m.Disks {
		s.Disks = append(s.Disks, history.Disk{Mount: d.Mount, Size: d.Size, Free: d.Free})
	}
	starts, startsErr := govern.Starts(h.starts)
	for _, st := range starts {
		s.Starts, h.starts = append(s.Starts, st.Waited), st.At
	}
	if p, full := h.rec.Add(s); full {
		if err := h.store.Save(p); err != nil {
			return err
		}
	}
	return startsErr
}

// projects names the repository a folder is part of, so that its worktrees
// count as one project. A folder outside any stands for itself.
func projects(git *gitinfo.Resolver) func(string) string {
	return func(cwd string) string {
		if o, err := git.Owner(cwd); err == nil && o != nil {
			return o.Project
		}
		return cwd
	}
}

func historyCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("history", flag.ContinueOnError)
	fl.SetOutput(stderr)
	asJSON := fl.Bool("json", false, "emit JSON")
	back := fl.Int("days", 7, "how many days to look back, today included, 90 at most")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if *back < 1 || *back > 90 || fl.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: hobb history [--days 1..90] [--json]")
		return 2
	}
	a, err := pastDays(*back, stderr)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stderr, "nothing kept yet; hobb watch --history keeps it")
		return 1
	}
	if err == nil && *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(a)
	} else if err == nil {
		writeHistory(stdout, a)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

func pastDays(back int, stderr io.Writer) (history.Answers, error) {
	dir, err := history.Dir()
	if err != nil {
		return history.Answers{}, err
	}
	key, err := history.ReadKey(dir)
	if err != nil {
		return history.Answers{}, err
	}
	now := time.Now()
	days, err := history.Load(dir, now, back)
	if err != nil {
		return history.Answers{}, err
	}
	names := knownNames(key, stderr)
	name := func(hash string) string { return cmp.Or(names[hash], "unknown") }
	a := history.Answer(days, name)
	if back < 30 {
		// A forecast needs more days than a look at the last few asks for.
		if days, err = history.Load(dir, now, 30); err != nil {
			return a, err
		}
		a.Disks = history.Answer(days, name).Disks
	}
	return a, nil
}

// knownNames finds the names behind the hashes: history has none, so only what
// hobb can see now, a live session or one in its own record, has one.
func knownNames(key []byte, stderr io.Writer) map[string]string {
	names := map[string]string{}
	warn := warnTo(stderr)
	project := projects(gitinfo.New())
	add := func(cwd string) {
		if cwd != "" {
			p := project(cwd)
			names[history.Hash(key, p)] = p
		}
	}
	if r, err := activity.Take(0, 3*time.Hour, warn); err != nil {
		warn(err.Error())
	} else {
		for _, s := range r.Sessions {
			add(s.Cwd)
		}
	}
	if path, err := session.Path(); err == nil {
		if past, _, err := session.Load(path); err == nil {
			for _, s := range past {
				add(cmp.Or(s.Cwd, s.Worktree))
			}
		}
	}
	for _, d := range health.Read(&health.Tracker{}, func(string) {}).Disks {
		names[history.Hash(key, d.Mount)] = d.Mount
	}
	return names
}

func writeHistory(w io.Writer, a history.Answers) {
	const notYet = "not enough data yet"
	fmt.Fprintf(w, "%d day(s), %.1f h measured, %.1f h not watched\n", a.Days, a.MeasuredHours, a.GapHours)
	var parts []string
	line := func(what string) {
		if len(parts) == 0 {
			parts = []string{notYet}
		}
		fmt.Fprintf(w, "%-10s %s\n", what, strings.Join(parts, "; "))
		parts = nil
	}
	if a.Enough() {
		for i, p := range a.Projects {
			if i == 5 {
				parts = append(parts, fmt.Sprintf("%d more", len(a.Projects)-i))
				break
			}
			parts = append(parts, fmt.Sprintf("%s %.0f%%, %.1f core-hours, peak %s", p.Name, p.Share*100, p.CoreHours, disk.Human(int64(p.Peak))))
		}
		parts = append(parts, fmt.Sprintf("not agents' %.0f%%", a.Rest*100))
	}
	line("cpu")
	for _, d := range a.Disks {
		switch {
		case d.FullOn != nil:
			parts = append(parts, fmt.Sprintf("%s has %s free, full about %s if it goes on like this", d.Name, disk.Human(int64(d.Free)), d.FullOn.Format("2 Jan 2006")))
		case d.Points < 7:
			parts = append(parts, fmt.Sprintf("%s has %s free, %s (%d of 7 days)", d.Name, disk.Human(int64(d.Free)), notYet, d.Points))
		default:
			parts = append(parts, fmt.Sprintf("%s has %s free, no steady growth", d.Name, disk.Human(int64(d.Free))))
		}
	}
	line("disks")
	for _, j := range a.Jobs {
		parts = append(parts, fmt.Sprintf("%s %d MB, 95%% under %d MB (%d jobs)", j.Kind, j.MedianMB, j.P95MB, j.Count))
	}
	line("job memory")
	if a.Enough() {
		if a.CPUWait != nil {
			parts = append(parts, fmt.Sprintf("some work waited for CPU %.1f h, %.0f%% of the time", a.CPUWait.Hours, a.CPUWait.Share*100))
		}
		parts = append(parts, fmt.Sprintf("%d process(es) killed because memory ran out", a.Kills))
	}
	line("waiting")
	if a.Starts.Count > 0 {
		s := fmt.Sprintf("%d of %d waited for room", a.Starts.Waited, a.Starts.Count)
		if a.Starts.Waited > 0 {
			s += fmt.Sprintf(", half of those %s or longer", (time.Duration(a.Starts.MedianMSec) * time.Millisecond).Round(100*time.Millisecond))
		}
		parts = append(parts, s)
	}
	line("starts")
}
