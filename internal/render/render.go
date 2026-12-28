// Package render prints groups as a text table or JSON.
package render

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

const commandWidth = 70

func JSON(w io.Writer, groups []model.Group) error {
	if groups == nil {
		groups = []model.Group{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(groups)
}

// Table prints one row per group; now is passed in so ages are testable.
func Table(w io.Writer, groups []model.Group, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATE\tAGE\tOWNER\tAGENT\tSESSION\tPRIVATE MB\tPORTS\tPID\tREASON\tCOMMAND")
	for _, g := range groups {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s\n",
			string(g.State)+claimMark(g.Claim), GroupAge(g, now), owner(g.Owner), dash(g.Agent), dash(model.ShortID(g.Session)), MB(g.PrivateBytes), ports(g.Ports), g.Root,
			dash(strings.Join(g.Reasons, "; ")), truncate(oneLine(g.Command), commandWidth))
	}
	return tw.Flush()
}

// Detail prints one group in full, for `hobb port`.
func Detail(w io.Writer, g model.Group, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "state:\t%s\n", g.State)
	fmt.Fprintf(tw, "merged:\t%t\n", g.Merged)
	if g.StartedAt.IsZero() {
		fmt.Fprintf(tw, "age:\tunknown\n")
	} else {
		fmt.Fprintf(tw, "age:\t%s (started %s)\n", GroupAge(g, now), g.StartedAt.Format(time.RFC3339))
	}
	for _, r := range g.Reasons {
		fmt.Fprintf(tw, "reason:\t%s\n", r)
	}
	if g.Owner != nil {
		fmt.Fprintf(tw, "owner:\t%s @ %s (via %s)\n", g.Owner.Worktree, g.Owner.Branch, g.OwnerVia)
		fmt.Fprintf(tw, "project:\t%s\n", g.Owner.Project)
	} else {
		fmt.Fprintf(tw, "owner:\tunattributed\n")
	}
	fmt.Fprintf(tw, "agent:\t%s\n", dash(g.Agent))
	fmt.Fprintf(tw, "session:\t%s\n", dash(g.Session))
	if c := g.Claim; c != nil {
		if c.Verdict != "" {
			line := model.ClaimText(*c)
			if c.Note != "" {
				line += " (" + c.Note + ")"
			}
			fmt.Fprintf(tw, "claim:\t%s\n", line)
		}
		if c.Inquiry != "" {
			fmt.Fprintf(tw, "inquiry:\t%s open, answer with: hobb answer %s keep|release\n", c.Inquiry, c.Inquiry)
		}
	}
	fmt.Fprintf(tw, "private:\t%d MB\n", MB(g.PrivateBytes))
	fmt.Fprintf(tw, "ports:\t%s\n", ports(g.Ports))
	fmt.Fprintf(tw, "chain:\t%s\n", strings.Join(g.Chain, " <- "))
	fmt.Fprintf(tw, "command:\t%s\n", oneLine(g.Command))
	if err := tw.Flush(); err != nil {
		return err
	}

	fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PID\tPPID\tNAME\tPRIVATE MB\tPORTS\tCOMMAND")
	for _, m := range g.Members {
		fmt.Fprintf(tw, "%d\t%d\t%s\t%d\t%s\t%s\n",
			m.Pid, m.PPid, m.Name, MB(m.PrivateBytes), ports(m.Ports), truncate(oneLine(m.Cmdline), commandWidth))
	}
	return tw.Flush()
}

// claimMark is the table's compact claim marker: +keep, +rel, and ? while
// an inquiry waits for an answer.
func claimMark(c *model.Claim) string {
	if c == nil {
		return ""
	}
	m := ""
	switch c.Verdict {
	case model.Keep:
		m = "+keep"
	case model.Release:
		m = "+rel"
	}
	if c.Inquiry != "" {
		m += "?"
	}
	return m
}

func owner(o *model.Owner) string {
	if o == nil {
		return "unattributed"
	}
	return filepath.Base(o.Worktree) + " @ " + o.Branch
}

func ports(ps []uint32) string {
	if len(ps) == 0 {
		return "-"
	}
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = strconv.FormatUint(uint64(p), 10)
	}
	return strings.Join(parts, ",")
}

// MB converts bytes to whole mebibytes.
func MB(b uint64) uint64 { return b / 1024 / 1024 }

// GroupAge is the short age of a group's root, or "-" when unknown.
func GroupAge(g model.Group, now time.Time) string {
	if g.StartedAt.IsZero() {
		return "-"
	}
	return Age(now.Sub(g.StartedAt))
}

// Age formats a duration in the largest whole unit: 45s, 3m, 2h, 4d.
func Age(d time.Duration) string {
	switch {
	case d < 0:
		// Clock skew between snapshot and now; say so rather than print "-3s".
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// oneLine keeps a stray tab or newline in a command line from breaking the
// table columns.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
