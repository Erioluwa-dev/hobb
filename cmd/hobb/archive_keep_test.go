package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestArchiveKeepListsWhatWasKeptAndRemovesIt(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	const id = "aaaaaaaa-1111-2222-3333-444444444444"
	keep := func(want int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := archiveCmd(append([]string{"keep"}, args...), &out, &errOut); code != want {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
		}
		return out.String()
	}
	keep(0, id)
	if got := keep(0, "--list"); strings.TrimSpace(got) != id {
		t.Fatalf("list %q", got)
	}
	keep(0, "--remove", id)
	keep(1, "--remove", id)
	if got := keep(0, "--list"); !strings.Contains(got, "nothing is kept") {
		t.Fatalf("list %q", got)
	}
	keep(2)
	keep(2, id, "--list")
}
