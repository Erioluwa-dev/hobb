package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
)

func seedEstimate(t *testing.T, dir, cache string, n int) {
	t.Helper()
	key, err := estimate.Key(dir, []string{"go", "test", "./..."}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := estimate.Record(key, estimate.Sample{Peak: 1 << 30, Reserved: 2 << 30, Cap: 4 << 30, CPU: time.Second, Elapsed: time.Second, Success: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEstimateJSONUsesSnakeCaseBytesAndCount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)

	var out, errs bytes.Buffer
	code := run([]string{"estimate", "--json", "--cache", "warm", "--", "go", "test", "./..."}, &out, &errs)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON %q: %v", out.String(), err)
	}
	want := map[string]any{
		"count":         float64(5),
		"low_bytes":     float64(1 << 30),
		"high_bytes":    float64(1 << 30),
		"reserve_bytes": float64(1280 << 20),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("JSON %q = %v, want %v", k, got[k], v)
		}
	}
	if s, ok := got["reason"].(string); !ok || s == "" {
		t.Errorf("reason missing: %v", got["reason"])
	}
	for k := range got {
		if strings.ToLower(k) != k || strings.ContainsAny(k, " -") {
			t.Errorf("key %q is not snake_case", k)
		}
	}
}

// The cache state is explicit: selecting an unmeasured state finds no history
// and never falls back to another.
func TestEstimateUsesExplicitCacheState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)

	var out, errs bytes.Buffer
	code := estimateCmd([]string{"--json", "--cache", "cold", "--", "go", "test", "./..."}, &out, &errs)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	var got struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Count != 0 {
		t.Fatalf("cold counted %d samples; warm history leaked in", got.Count)
	}

	out.Reset()
	errs.Reset()
	if code := estimateCmd([]string{"--json", "--cache", "auto", "--", "go", "test", "./..."}, &out, &errs); code != 2 {
		t.Fatalf("--cache auto exit %d, stderr %q; want 2", code, errs.String())
	}
}

func TestEstimateInsufficientHistoryExplainsAndSuggestsLearn(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)

	var out, errs bytes.Buffer
	code := estimateCmd([]string{"--cache", "unknown", "--", "go", "test", "./..."}, &out, &errs)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	said := out.String()
	for _, want := range []string{"need at least 5", "hobb run --learn"} {
		if !strings.Contains(said, want) {
			t.Errorf("output %q does not mention %q", said, want)
		}
	}
}

// estimate only looks and computes: it never runs the command and never writes.
func TestEstimateDoesNotExecuteOrWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)

	before := snapshotDir(t, home)

	// A go on PATH that leaves a trace if anything runs it.
	bin := t.TempDir()
	marker := filepath.Join(bin, "executed")
	script := filepath.Join(bin, "go")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errs bytes.Buffer
	if code := estimateCmd([]string{"--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command was executed (marker %v)", err)
	}
	if after := snapshotDir(t, home); after != before {
		t.Fatalf("state folder changed:\nbefore %q\nafter  %q", before, after)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("working directory written: %v %v", entries, err)
	}
}

func TestEstimateRejectsMissingCommandAndBadFlags(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"--cache", "warm"},
		{"--bogus", "--", "go", "test", "./..."},
		{"--cache", "warm", "--", "rm", "-rf", "."},
	} {
		var out, errs bytes.Buffer
		if code := estimateCmd(args, &out, &errs); code != 2 {
			t.Errorf("%v: exit %d, stderr %q; want 2", args, code, errs.String())
		}
	}
}

func TestHelpDocumentsRunLearn(t *testing.T) {
	var out, errs bytes.Buffer
	if code := run([]string{"help"}, &out, &errs); code != 0 {
		t.Fatalf("help exit %d", code)
	}
	if !strings.Contains(out.String(), "--learn") || !strings.Contains(out.String(), "hobb estimate") {
		t.Fatalf("help lacks --learn or estimate:\n%s", out.String())
	}
}

func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(e.Name())
		b.WriteString("|")
		b.WriteString(info.ModTime().String())
		b.WriteString("|")
		b.WriteString(strconv.FormatInt(info.Size(), 10))
		b.WriteString("\n")
	}
	return b.String()
}
