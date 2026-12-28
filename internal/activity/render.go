package activity

import (
	"cmp"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

func utoa(n uint64) string { return strconv.FormatUint(n, 10) }

func plural(n int, what string) string {
	if n != 1 {
		if strings.HasSuffix(what, "s") {
			what += "e"
		}
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

// Age is a duration at a glance: 45s, 12m, 3h, 2d.
func Age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func portList(ps []uint32) string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = strconv.Itoa(int(p))
	}
	return cmp.Or(strings.Join(parts, ","), "-")
}

// Table prints each session with its jobs below it.
func Table(w io.Writer, r Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tSTATUS\tQUIET\tCPU%\tMB\tPORTS\tPID\tSESSION\tNAME / JOB\tVERDICT")
	for _, s := range r.Sessions {
		quiet := "-"
		if s.Status == Busy {
			quiet = "now"
		} else if s.LastActive != nil {
			quiet = Age(r.Time.Sub(*s.LastActive))
		}
		verdict := s.Why
		if s.Unused {
			verdict = "UNUSED: " + s.Why
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.0f\t%d\t%s\t%d\t%s\t%s\t%s\n", cmp.Or(s.Agent, "-"), s.Status, quiet, s.CPU, s.Private>>20,
			portList(s.Ports), s.Pid, cmp.Or(short(s.ID, 9), "-"), short(cmp.Or(s.Name, s.Cwd), 44), verdict)
		for _, j := range s.Jobs {
			fmt.Fprintf(tw, "\t  job\t%s\t%.0f\t%d\t%s\t%d\tvia %s\t  %s\t\n", Age(r.Time.Sub(j.Started)), j.CPU, j.Private>>20,
				portList(j.Ports), j.Pid, j.Via, short(j.Command, 70))
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, run := range r.Runs {
		state := "running"
		if run.Dead {
			state = "marked running by dami, but its process is gone"
		}
		if _, err := fmt.Fprintf(w, "dami run %s/%s (%s) %s\n", run.Hub, run.ID, run.Kind, state); err != nil {
			return err
		}
	}
	return nil
}
