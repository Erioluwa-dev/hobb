package main

import (
	"context"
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
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

func healthCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rs := health.Read(&health.Tracker{}, warnTo(stderr)).Readings
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rs); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		return 0
	}
	for _, r := range rs {
		fmt.Fprintf(stdout, "%-8s  %s\n", r.Level, r.Text)
	}
	return 0
}

// watchCmd prints events until it is stopped or its reader goes away.
func watchCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	alerts := fs.Bool("alerts", false, "machine alerts only, no session changes")
	keep := fs.Bool("history", false, "keep numbers for hobb history: no commands, paths or names")
	every := fs.Duration("interval", 15*time.Second, "how often to look")
	acts := fs.Bool("act", false, "without asking: limit the job that keeps the CPU short, tell of memory kills, archive idle sessions (Linux)")
	dry := fs.Bool("dry-run", false, "with --act: only say what it would do")
	archiveAfter := fs.Duration("archive-after", archiveDefault, "with --act: archive sessions unused this long, at least 1h; 0 never does")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "archive-after" })
	if given && !*acts {
		fmt.Fprintln(stderr, "--archive-after only goes with --act")
		return 2
	}
	if *archiveAfter != 0 && *archiveAfter < autoarchive.MinIdle {
		fmt.Fprintf(stderr, "--archive-after must be at least %v, or 0 to archive nothing\n", autoarchive.MinIdle)
		return 2
	}
	if *dry && !*acts {
		fmt.Fprintln(stderr, "--dry-run only goes with --act")
		return 2
	}
	if *dry && *keep {
		fmt.Fprintln(stderr, "--dry-run writes nothing; leave out --history")
		return 2
	}
	if *every < time.Second {
		fmt.Fprintln(stderr, "--interval must be at least 1s")
		return 2
	}
	path, err := home.File("watch.json")
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	var t health.Tracker
	if err := loadJSON(path, &t); err != nil {
		fmt.Fprintf(stderr, "warning: starting fresh: %v\n", err)
		t = health.Tracker{}
	}
	// A sensor that stays broken is said once, not every round.
	said := map[string]bool{}
	warn := func(w string) {
		if !said[w] {
			said[w] = true
			fmt.Fprintf(stderr, "warning: %s\n", w)
		}
	}
	enc := json.NewEncoder(stdout)
	units := health.NewUnitCache()
	sampler := activity.NewSampler()
	var last *activity.Report
	var rec recording
	var acting *actor
	if *acts {
		acting = startActing(*every, *dry, stdout, stderr)
		if acting != nil && !*dry {
			go func() {
				if err := scope.New().Serve(context.Background(), func(w string) { fmt.Fprintf(stderr, "warning: %s\n", w) }); err != nil {
					fmt.Fprintf(stderr, "warning: jobs from sandboxes get no budget: %v\n", err)
				}
			}()
		}
		// Last, as it is the one that can take seconds.
		if d := newArchiveDuty(*archiveAfter); acting != nil && d != nil {
			acting.duties = append(acting.duties, d)
		}
	}
	for {
		result := health.ReadCached(&t, warn, units)
		// One look at the processes serves advice, changes, acts and history.
		seen := sight{since: activity.Ticks()}
		r, err := sampler.Take(govern.Look, 3*time.Hour, warn)
		if err != nil {
			warn(err.Error())
		}
		result.Sources["bottleneck"] = false
		if err == nil {
			if a, err := govern.From(r, warn); err != nil {
				warn("no advice: " + err.Error())
			} else {
				result.Readings = append(result.Readings, bottleneck(a))
				result.Sources["bottleneck"] = true
				seen.report, seen.advice, seen.ok = r, a, true
			}
		}
		seen.readings = result.Readings
		for _, a := range watchRound(&t, result, time.Now) {
			if err := enc.Encode(a); err != nil {
				fmt.Fprintf(stderr, "hobb: %v\n", err)
				return 1
			}
		}
		// Saved after printing: a crash in between repeats an alert rather
		// than losing it. A full disk must not stop the watch.
		if !*dry {
			if err := saveJSON(path, t); err != nil {
				warn("alert state not saved: " + err.Error())
			}
		}
		if acting != nil {
			acting.round(seen)
		}
		if err == nil {
			if last != nil && !*alerts {
				for _, e := range activity.Changes(*last, r) {
					if err := enc.Encode(e); err != nil {
						fmt.Fprintf(stderr, "hobb: %v\n", err)
						return 1
					}
				}
			}
			last = &r
			if *keep {
				if err := rec.add(r, result, *every); err != nil {
					warn("history not kept: " + err.Error())
				}
			}
		}
		time.Sleep(*every)
	}
}

// bottleneck is true while there is something the owner could do about it.
func bottleneck(a govern.Advice) health.Reading {
	for _, i := range a.Items {
		if i.Command != "" {
			started := int64(0)
			if i.Started != nil {
				started = i.Started.UnixNano()
			}
			identity := fmt.Sprintf("%s:%d:%d", i.Session, i.Pid, started)
			return health.Bottleneck(true, i.Text+"; suggested: "+strings.TrimSuffix(i.Command, " --yes"), identity)
		}
	}
	return health.Bottleneck(false, "no agent job is holding the machine up")
}

func watchRound(t *health.Tracker, result health.Result, clock func() time.Time) []health.Alert {
	return t.UpdateResult(clock(), result)
}

func loadJSON(path string, into any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func saveJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return home.Write(path, b)
}
