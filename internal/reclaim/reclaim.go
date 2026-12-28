// Package reclaim lists what the owner could delete to get disk back. It only
// reads: nothing in it removes, moves or rewrites a file.
package reclaim

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/Erioluwa-dev/hobb/internal/archive"
)

type Verdict string

const (
	CanGo     Verdict = "can go"
	LookFirst Verdict = "look first" // anything not proven safe
	InUse     Verdict = "in use"
	Keep      Verdict = "keep"
)

type Item struct {
	Path string `json:"path"`
	// Bytes is what removing it would free, in blocks; SharedBytes is linked
	// from somewhere else too and would stay.
	Bytes       int64    `json:"bytes"`
	SharedBytes int64    `json:"shared_bytes,omitempty"`
	Files       int      `json:"files"`
	Verdict     Verdict  `json:"verdict"`
	Complete    bool     `json:"complete"` // false: the sizes are lower bounds
	Reasons     []string `json:"reasons,omitempty"`
	Examples    []string `json:"examples,omitempty"`
	UsedBy      []string `json:"used_by,omitempty"`
	Unreadable  []string `json:"unreadable,omitempty"`
	Cost        string   `json:"cost,omitempty"`
}

type Group struct {
	Name        string `json:"name"`
	TotalBytes  int64  `json:"total_bytes"`
	CanGoBytes  int64  `json:"can_go_bytes"`
	Complete    bool   `json:"complete"`
	Items       []Item `json:"items"`
	HiddenItems int    `json:"hidden_items,omitempty"`
	HiddenBytes int64  `json:"hidden_bytes,omitempty"`
}

type Report struct {
	Groups     []Group  `json:"groups"`
	Notes      []string `json:"notes,omitempty"`
	DurationMs int64    `json:"duration_ms"`
}

// Min leaves items smaller than n out of the lists, not out of the totals. An
// incomplete one stays: its size is not known.
func (r Report) Min(n int64) Report {
	r.Groups = slices.Clone(r.Groups)
	for i := range r.Groups {
		g := &r.Groups[i]
		shown := []Item{}
		for _, it := range g.Items {
			if it.Bytes >= n || !it.Complete {
				shown = append(shown, it)
			} else {
				g.HiddenItems++
				g.HiddenBytes += it.Bytes
			}
		}
		g.Items = shown
	}
	return r
}

// ParseSize reads 500, 20k, 100MB or 1.5G, in binary units.
func ParseSize(s string) (int64, error) {
	t := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(s)), "B")
	unit := 1.0
	if i := strings.IndexByte("KMGT", last(t)); i >= 0 {
		unit, t = math.Pow(1024, float64(i+1)), t[:len(t)-1]
	}
	n, err := strconv.ParseFloat(t, 64)
	if err != nil || !(n >= 0) || n*unit >= math.MaxInt64 {
		return 0, fmt.Errorf("%q is not a size; write it like 500k, 100MB or 1.5G", s)
	}
	return int64(n * unit), nil
}

func last(s string) byte {
	if s == "" {
		return 0
	}
	return s[len(s)-1]
}

func size(n int64, complete bool) string {
	if complete {
		return archive.HumanSize(n)
	}
	return "at least " + archive.HumanSize(n)
}

// Text writes the report for reading. Its last line says nothing was deleted.
func Text(w io.Writer, r Report) error {
	var b strings.Builder
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "%s: %s", g.Name, size(g.TotalBytes, g.Complete))
		if !g.Complete {
			b.WriteString(" (incomplete)")
		}
		fmt.Fprintf(&b, ", %s can go\n", archive.HumanSize(g.CanGoBytes))
		for _, it := range g.Items {
			fmt.Fprintf(&b, "  %-22s %-10s %s\n", size(it.Bytes, it.Complete), it.Verdict, it.Path)
			note := func(format string, a ...any) { fmt.Fprintf(&b, "      "+format+"\n", a...) }
			if !it.Complete {
				note("incomplete: not all of it was measured")
			}
			if len(it.Reasons) > 0 {
				note("%s", strings.Join(it.Reasons, "; "))
			}
			if len(it.Examples) > 0 {
				note("for example %s", strings.Join(it.Examples, ", "))
			}
			if len(it.UsedBy) > 0 {
				note("used by %s", strings.Join(it.UsedBy[:min(len(it.UsedBy), 4)], ", "))
			}
			if len(it.Unreadable) > 0 {
				note("could not read %s", strings.Join(it.Unreadable, ", "))
			}
			if it.SharedBytes > 0 {
				note("another %s is linked from elsewhere too and would stay", archive.HumanSize(it.SharedBytes))
			}
			if it.Cost != "" {
				note("cost: %s", it.Cost)
			}
		}
		if g.HiddenItems > 0 {
			fmt.Fprintf(&b, "  %d smaller not shown (%s); --min 0 shows all\n", g.HiddenItems, archive.HumanSize(g.HiddenBytes))
		}
		b.WriteByte('\n')
	}
	for _, n := range r.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	fmt.Fprintf(&b, "hobb reclaim only lists and deletes nothing; what to remove is up to you.\n")
	_, err := io.WriteString(w, b.String())
	return err
}

// byteOrder puts the biggest first.
func byteOrder(a, b Item) int {
	return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), strings.Compare(a.Path, b.Path))
}
