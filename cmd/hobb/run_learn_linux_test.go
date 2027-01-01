package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// fakeCommand puts an executable program of that name first on PATH.
func fakeCommand(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	body := "#!/bin/sh\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// learnEntrance runs a real job whose scope serves memory.peak with peak.
func learnEntrance(t *testing.T, peak uint64) scope.Entrance {
	t.Helper()
	return newRunEntrance(t, func(dir string, weight, max uint64) error {
		if err := writeKernelLimits(t, dir, weight, max); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "memory.peak"), []byte(fmt.Sprintf("%d\n", peak)), 0o600)
	})
}

func learnKey(t *testing.T, args []string, cache string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	key, err := estimate.Key(dir, args, cache)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestRunLearnRecordsMeasuredRun(t *testing.T) {
	fakeCommand(t, "go", "exit 0")
	const peak = uint64(1 << 30)
	e := learnEntrance(t, peak)
	code, _, errs := runWithEntrance(t, &e, "--learn", "--cache", "cold", "--mem", "3G", "--cpus", "2",
		"--", "go", "test", "./...")
	if code != 0 {
		t.Fatalf("exit %d, said %q", code, errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "cold"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("recorded %d samples, want 1", len(got))
	}
	s := got[0]
	if s.Peak != peak || s.Reserved != 3<<30 || s.Cap != 3<<30 || !s.Success || s.Capped {
		t.Errorf("sample %+v", s)
	}
	if s.Elapsed <= 0 {
		t.Errorf("elapsed %v", s.Elapsed)
	}
}

func TestRunDoesNotLearnWithoutFlag(t *testing.T) {
	fakeCommand(t, "go", "exit 0")
	e := learnEntrance(t, 1<<30)
	code, _, errs := runWithEntrance(t, &e, "--mem", "3G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 0 {
		t.Fatalf("exit %d, said %q", code, errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("learned without --learn: %+v", got)
	}
}

func TestRunLearnKeepsChildStatusAndRecordsFailure(t *testing.T) {
	fakeCommand(t, "go", "exit 7")
	e := learnEntrance(t, 1<<30)
	code, _, errs := runWithEntrance(t, &e, "--learn", "--mem", "3G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 7 {
		t.Fatalf("exit %d, want child's 7; said %q", code, errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Success || got[0].Capped {
		t.Fatalf("samples %+v", got)
	}
}

func TestRunLearnKeepsChildStatusWhenRecordingFails(t *testing.T) {
	fakeCommand(t, "hobb-weird-command", "exit 7")
	e := learnEntrance(t, 1<<30)
	code, _, errs := runWithEntrance(t, &e, "--learn", "--mem", "3G", "--cpus", "2", "--", "hobb-weird-command")
	if code != 7 {
		t.Fatalf("exit %d, want child's 7; said %q", code, errs)
	}
	if !strings.Contains(errs, "not recorded for learning") {
		t.Errorf("no warning about the failed recording: %q", errs)
	}
}

// Nested runs reuse an outer scope and must not be training samples.
func TestRunLearnNeverTrainsOnNestedLaunch(t *testing.T) {
	fakeCommand(t, "go", "exit 0")
	e := learnEntrance(t, 1<<30)
	pid := int32(os.Getpid())
	if _, err := e.Start(pid, scope.Request{Session: "session-a", Agent: "claude", Label: "make",
		Memory: 3 << 30, CPUs: 2, Wait: time.Second}, nil); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runWithEntrance(t, &e, "--session", "session-a", "--learn", "--mem", "3G", "--cpus", "2",
		"--", "go", "test", "./...")
	if code != 0 {
		t.Fatalf("exit %d, said %q", code, errs)
	}
	if !strings.Contains(errs, "no measurement recorded") {
		t.Errorf("nested launch did not say no measurement was recorded: %q", errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("nested run was recorded: %+v", got)
	}
}

// A launch that could not be capped must not be training data either.
func TestRunLearnNeverTrainsOnUncappedLaunch(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	fakeCommand(t, "go", "exit 0")
	f := &fakeBudget{err: scope.ErrLeft}
	code, _, errs := runs(t, f, "--learn", "--mem", "3G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 0 || !strings.Contains(errs, "without a budget") {
		t.Fatalf("exit %d, said %q", code, errs)
	}
	if !strings.Contains(errs, "no measurement recorded") {
		t.Errorf("uncapped launch did not say no measurement was recorded: %q", errs)
	}
	if strings.Contains(errs, "not recorded for learning") {
		t.Errorf("tried to record an uncapped launch: %q", errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("uncapped run was recorded: %+v", got)
	}
}

func TestRunLearnFlagsSurviveWatcherReexec(t *testing.T) {
	var out bytes.Buffer
	var became [][]string
	f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager), asks: "{asked}"}
	runner{f, nil, &out, &out, false, func(path string, args []string) error {
		became = append(became, append([]string{path}, args...))
		return fmt.Errorf("not in a test")
	}}.run([]string{"--learn", "--cache", "warm", "--mem", "1G", "--cpus", "2", "--wait", "5s", "--", "true"})
	if len(became) != 1 {
		t.Fatalf("became %q", became)
	}
	args := became[0]
	var hasLearn, hasCache bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--learn":
			hasLearn = true
		case "--cache":
			if i+1 < len(args) && args[i+1] == "warm" {
				hasCache = true
			}
		}
	}
	if !hasLearn || !hasCache {
		t.Fatalf("reexec lost learning flags: %q", args)
	}
}

func TestRunLearnFlagUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--cache", "cold", "--", "true"},
		{"--cache", "unknown", "--", "true"},
		{"--learn", "--cache", "hot", "--", "true"},
		{"--learn", "--cache", "", "--", "true"},
	} {
		f := &fakeBudget{}
		code, _, errs := runs(t, f, args...)
		if code != 2 || errs == "" || len(f.asked) != 0 {
			t.Errorf("%q: exit %d, said %q, asked %d", args, code, errs, len(f.asked))
		}
	}
}

// A job whose peak cannot be read warns generically and never leaks paths or
// session ids, and the child still exits with its own status.
func TestRunLearnUnavailablePeakWarningIsGeneric(t *testing.T) {
	var peakDir string
	e := newRunEntrance(t, func(dir string, weight, max uint64) error {
		peakDir = dir
		return writeKernelLimits(t, dir, weight, max)
	})
	const session = "session-secret-123"
	fakeCommand(t, "go", "exit 7")
	code, _, errs := runWithEntrance(t, &e, "--session", session, "--learn", "--mem", "3G", "--cpus", "2",
		"--", "go", "test", "./...")
	if code != 7 {
		t.Fatalf("exit %d, want child's 7; said %q", code, errs)
	}
	if !strings.Contains(errs, "not recorded for learning") || !strings.Contains(errs, "peak") {
		t.Errorf("no generic warning about the unavailable peak: %q", errs)
	}
	if peakDir == "" {
		t.Fatal("the job scope was never created")
	}
	for _, secret := range []string{peakDir, session, "memory.peak", "open "} {
		if strings.Contains(errs, secret) {
			t.Errorf("warning leaks %q: %q", secret, errs)
		}
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("recorded a sample without a peak: %+v", got)
	}
}

// Unmanaged launches on any platform keep the child status and still explain
// that no measurement was recorded.
func TestRunLearnUnmanagedKeepsChildStatusAndSaysNoMeasurement(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	fakeCommand(t, "go", "exit 9")
	f := &fakeBudget{err: fmt.Errorf("unmanaged on this platform: %w", scope.ErrLeft)}
	code, _, errs := runs(t, f, "--learn", "--mem", "3G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 9 {
		t.Fatalf("exit %d, want child's 9; said %q", code, errs)
	}
	if !strings.Contains(errs, "no measurement recorded") {
		t.Errorf("unmanaged launch did not say no measurement was recorded: %q", errs)
	}
	got, err := estimate.Load(learnKey(t, []string{"go", "test", "./..."}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("recorded an unmanaged run: %+v", got)
	}
}
