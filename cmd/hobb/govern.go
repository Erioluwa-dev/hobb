package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

func adviseCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("advise", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := govern.Now(warnTo(stderr))
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	if *asJSON {
		return writeJSON(stdout, stderr, a)
	}
	m := a.Machine
	cpu := fmt.Sprintf("work waited for CPU %.0f%% of the last minute", m.CPUMinute)
	if m.Degraded != "" {
		cpu = fmt.Sprintf("%s; load per CPU is %.1f", m.Degraded, m.Load)
	}
	fmt.Fprintf(stdout, "%s; %.1f of %.1f GB memory available\n", cpu, float64(m.MemoryFree)/(1<<30), float64(m.MemoryTotal)/(1<<30))
	if len(a.Short) > 0 {
		fmt.Fprintf(stdout, "short of: %s\n", strings.Join(a.Short, ", "))
	}
	for _, i := range a.Items {
		fmt.Fprintf(stdout, "- %s\n", i.Text)
		if i.Command != "" {
			fmt.Fprintf(stdout, "    %s\n", i.Command)
		}
	}
	answer := "yes"
	if !a.Room.OK {
		answer = "no"
	}
	fmt.Fprintf(stdout, "room for more work: %s, %s\n", answer, a.Room.Reason)
	return 0
}

// admitCmd answers a program that is about to start an agent. Exit 0 means it
// answered, whatever the answer.
func admitCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON; the only form there is")
	pid := fs.Int("pid", 0, "process that starts the agent; its end frees the place")
	id := fs.String("id", "", "name of the start")
	release := fs.String("release", "", "end this lease")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	asks := *pid > 0 && *pid <= math.MaxInt32 && *id != "" && *release == ""
	if !*asJSON || fs.NArg() > 0 || !asks && (*release == "" || *pid != 0 || *id != "") {
		fmt.Fprintln(stderr, "admit takes --json with --pid <n> --id <text>, or with --release <lease>")
		return 2
	}
	var out any
	var err error
	if asks {
		out, err = govern.Admit(int32(*pid), *id)
	} else {
		out, err = govern.ReleaseLease(*release)
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(out)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

func limitCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("limit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	weight := fs.Int("weight", govern.Weight, "CPU share when others need it; normal is 100")
	quota := fs.Int("quota", 0, "hard cap in percent of one core, also when the machine is free; 0 is none")
	list := fs.Bool("list", false, "show the jobs that are limited now")
	undo := fs.String("undo", "", "take the limit with this id off, as --list shows it")
	yes := fs.Bool("yes", false, "do it instead of only showing the plan")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	switch {
	case *list && len(pos) == 0:
		ls, err := govern.List()
		if err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		for _, l := range ls {
			by := ""
			if l.Auto {
				by = ", set by hobb"
			}
			unfinished := ""
			switch l.State {
			case govern.RecordPending:
				unfinished = " (not finished; undo it)"
			case govern.RecordLeftover:
				unfinished = " (undone, except for what was changed since; undo again to forget it)"
			}
			fmt.Fprintf(stdout, "%s  %s: %s, for %s%s%s\n", l.ID, l.Label, l.Way(), activity.Age(time.Since(l.At)), by, unfinished)
		}
		if len(ls) == 0 {
			fmt.Fprintln(stdout, "nothing is limited")
		}
		return 0
	case *undo != "" && len(pos) == 0:
		if !*yes {
			fmt.Fprintf(stdout, "would take the limit off %s; add --yes to do it\n", *undo)
			return 0
		}
		var left []string
		left, err = govern.Undo(*undo)
		for _, l := range left {
			fmt.Fprintln(stdout, l)
		}
		if err == nil && len(left) == 0 {
			fmt.Fprintln(stdout, "limit taken off")
		} else if err == nil {
			fmt.Fprintln(stdout, "limit taken off, except for the above")
		}
	case len(pos) == 1 && !*list && *undo == "":
		if *weight < 1 || *weight > 100 || *quota != 0 && *quota < 10 {
			fmt.Fprintln(stderr, "--weight is 1 to 100, --quota is 0 or at least 10")
			return 2
		}
		err = limit(pos[0], *weight, *quota, *yes, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "limit takes one job pid, --list or --undo <id>")
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

func limit(ref string, weight, quota int, yes bool, stdout, stderr io.Writer) error {
	pid, err := strconv.ParseInt(ref, 10, 32)
	if err != nil {
		return fmt.Errorf("invalid pid %q", ref)
	}
	since := activity.Ticks()
	r, err := activity.Take(0, 0, warnTo(stderr))
	if err != nil {
		return err
	}
	procs, err := platform.List()
	if err != nil {
		return err
	}
	mine := kill.Protected(procs, int32(os.Getpid()))
	for _, s := range r.Sessions {
		for _, j := range s.Jobs {
			if j.Pid != int32(pid) {
				continue
			}
			if mine[j.Pid] {
				return errors.New("that is the job running this command")
			}
			fmt.Fprintf(stdout, "job %d of %s session %s, %d processes: %s\n", j.Pid, s.Agent, s.ID, j.Processes, j.Command)
			act := govern.Plan
			if yes {
				act = govern.Apply
			}
			l, err := act(s, j, since, weight, quota)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s\n", l.Way())
			if !yes {
				fmt.Fprintln(stdout, "nothing changed; add --yes to do it")
				return nil
			}
			fmt.Fprintf(stdout, "it now yields; to undo: hobb limit --undo %s --yes\n", l.ID)
			return nil
		}
	}
	return fmt.Errorf("%d is not the first process of an agent's job; see `hobb agents`", pid)
}
