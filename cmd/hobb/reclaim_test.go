package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/reclaim"
)

func fakeReclaim(t *testing.T) {
	old := takeReclaim
	t.Cleanup(func() { takeReclaim = old })
	takeReclaim = func([]string, func(string)) (reclaim.Report, error) {
		return reclaim.Report{Groups: []reclaim.Group{{Name: "rebuildable", TotalBytes: 3 << 20, Complete: true, Items: []reclaim.Item{
			{Path: "/big", Bytes: 2 << 20, Verdict: reclaim.CanGo, Complete: true},
			{Path: "/small", Bytes: 100, Verdict: reclaim.CanGo, Complete: true},
		}}}}, nil
	}
}

func TestReclaimListsAboveTheMinimum(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	fakeReclaim(t)
	var out, errb bytes.Buffer
	if code := run([]string{"reclaim"}, &out, &errb); code != 0 {
		t.Fatalf("%d %s", code, &errb)
	}
	if s := out.String(); !strings.Contains(s, "/big") || strings.Contains(s, "/small") || !strings.Contains(s, "deletes nothing") {
		t.Errorf("%s", s)
	}
	out.Reset()
	if code := run([]string{"reclaim", "--min", "0", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("%d %s", code, &errb)
	}
	var r reclaim.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Groups[0].Items) != 2 {
		t.Errorf("%v %s", err, &out)
	}
}

func TestReclaimHasNoWayToDelete(t *testing.T) {
	fakeReclaim(t)
	for _, args := range [][]string{{"--yes"}, {"--delete"}, {"--min", "lots"}} {
		var out, errb bytes.Buffer
		if code := run(append([]string{"reclaim"}, args...), &out, &errb); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}
