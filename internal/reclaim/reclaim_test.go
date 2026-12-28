package reclaim_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/reclaim"
)

func TestSizeReadsUnits(t *testing.T) {
	for text, want := range map[string]int64{"0": 0, "500": 500, "2k": 2048, "3MB": 3 << 20, "1.5G": 3 << 29} {
		if got, err := reclaim.ParseSize(text); err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", text, got, err, want)
		}
	}
	for _, bad := range []string{"", "-1", "big", "1x"} {
		if _, err := reclaim.ParseSize(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func sample() reclaim.Report {
	return reclaim.Report{Groups: []reclaim.Group{{Name: "rebuildable", TotalBytes: 3000, Complete: false, Items: []reclaim.Item{
		{Path: "/big", Bytes: 2000, Verdict: reclaim.CanGo, Complete: true},
		{Path: "/small", Bytes: 10, Verdict: reclaim.CanGo, Complete: true},
		{Path: "/cut", Bytes: 5, Verdict: reclaim.LookFirst},
	}}}}
}

func TestMinHidesSmallItemsButNeverUnmeasuredOnes(t *testing.T) {
	g := sample().Min(1000).Groups[0]
	if len(g.Items) != 2 || g.Items[0].Path != "/big" || g.Items[1].Path != "/cut" {
		t.Fatalf("%+v", g.Items)
	}
	if g.HiddenItems != 1 || g.HiddenBytes != 10 || g.TotalBytes != 3000 {
		t.Errorf("%+v", g)
	}
}

func TestTextSaysPartialSizesAndThatNothingIsDeleted(t *testing.T) {
	var b bytes.Buffer
	if err := reclaim.Text(&b, sample()); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "at least 5 B") || !strings.Contains(out, "incomplete") {
		t.Errorf("a partial size reads as whole:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "deletes nothing") {
		t.Errorf("last line %q", last)
	}
}

func TestJSONNames(t *testing.T) {
	b, err := json.Marshal(sample())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`"groups"`, `"name"`, `"total_bytes"`, `"can_go_bytes"`, `"complete"`, `"items"`, `"path"`, `"bytes"`, `"verdict":"look first"`, `"duration_ms"`} {
		if !strings.Contains(string(b), name) {
			t.Errorf("no %s in %s", name, b)
		}
	}
}
