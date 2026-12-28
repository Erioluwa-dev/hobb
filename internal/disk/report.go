package disk

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

type Report struct {
	Projects  []ProjectUsage `json:"projects"`
	Stats     Stats          `json:"stats"`
	ElapsedMS int64          `json:"elapsed_ms"`
}

func JSON(w io.Writer, r Report) error {
	if r.Projects == nil {
		r.Projects = []ProjectUsage{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// Table prints one block per project and a footer with the scan figures.
func Table(w io.Writer, r Report) error {
	for i, p := range r.Projects {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "project %s\n", p.Root)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(tw, "BRANCH\tTOTAL\tUNIQUE\tSHARED\tNODE_MODULES\tBUILD CACHES\t.GIT\tREST\tWORKTREE\t")
		for _, wt := range p.Worktrees {
			u := wt.Usage
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n", wt.Branch, Human(u.Total), Human(u.Unique),
				Human(u.Shared), Human(u.NodeModules), Human(u.BuildCaches), Human(u.Git), Human(u.Rest), wt.Path)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		fmt.Fprintf(w, "project total, each file once: %s\n", Human(p.Total))
	}
	s := r.Stats
	_, err := fmt.Fprintf(w, "\n%d files, %d identity lookups, %d cached, %d dirs skipped, %s\n",
		s.Files, s.Lookups, s.CacheHits, s.Skipped, (time.Duration(r.ElapsedMS) * time.Millisecond).String())
	return err
}

// Human uses binary units labelled MB and GB, as Explorer and WizTree do, so
// the numbers compare directly with theirs.
func Human(b int64) string {
	const mb, gb = 1 << 20, 1 << 30
	if b >= gb {
		return fmt.Sprintf("%.2f GB", float64(b)/gb)
	}
	return fmt.Sprintf("%.1f MB", float64(b)/mb)
}
