package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// Seam: runner.run with a fake budget and a seeded estimate history. This
// catches flag validation, admission-time estimation and the request sent to
// the budget. It misses the real systemd/kernel path, which learnEntrance's
// tests cover.
func TestRunAutoUsesEstimateReserveWithStrictExplicitLimit(t *testing.T) {
	fakeCommand(t, "go", `printf '%s %s\n' "$HOBB_CPUS" "$HOBB_MEMORY"`)
	e := learnEntrance(t, 1<<30)
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)

	code, out, errs := runWithEntrance(t, &e, "--auto", "--cache", "warm", "--max", "2G", "--cpus", "2",
		"--", "go", "test", "./...")
	if code != 0 || out != "2 1342177280\n" || errs != "" {
		t.Fatalf("exit %d, out %q, errs %q", code, out, errs)
	}
}

func TestRunAutoRequiresExplicitMaxCPUsKnownCacheAndNoMem(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	fakeCommand(t, "go", "exit 0")
	dir := t.TempDir()
	t.Chdir(dir)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing max", []string{"--auto", "--cache", "warm", "--cpus", "2", "--", "go", "test", "./..."}},
		{"missing cpus", []string{"--auto", "--cache", "warm", "--max", "2G", "--", "go", "test", "./..."}},
		{"missing cache", []string{"--auto", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."}},
		{"unknown cache", []string{"--auto", "--cache", "unknown", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."}},
		{"bad cache", []string{"--auto", "--cache", "hot", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."}},
		{"with mem", []string{"--auto", "--mem", "1G", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeBudget{}
			code, _, errs := runs(t, f, tc.args...)
			if code != 2 || errs == "" || len(f.asked) != 0 {
				t.Errorf("exit %d, said %q, asked %d", code, errs, len(f.asked))
			}
		})
	}
}

func TestRunAutoRefusesWithoutTrustedEstimateOrOverMax(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fakeCommand(t, "go", `printf x >>"`+ran+`"`)
	dir := t.TempDir()
	t.Chdir(dir)
	for _, tc := range []struct {
		name string
		seed func(t *testing.T)
		args []string
		code int
		says string
	}{
		{
			name: "insufficient samples",
			seed: func(t *testing.T) { seedEstimate(t, dir, "warm", 4) },
			args: []string{"--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."},
			code: 78, says: "at least 5",
		},
		{
			name: "recent capped run",
			seed: func(t *testing.T) {
				seedEstimate(t, dir, "cold", 5)
				recordAuto(t, dir, "cold", estimate.Sample{Peak: 1 << 30, Success: true, Capped: true})
			},
			args: []string{"--auto", "--cache", "cold", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."},
			code: 78, says: "no reservation",
		},
		{
			name: "variable demand",
			seed: func(t *testing.T) {
				recordAuto(t, dir, "warm",
					estimate.Sample{Peak: 1 << 30, Success: true},
					estimate.Sample{Peak: 2 << 30, Success: true},
					estimate.Sample{Peak: 1 << 30, Success: true},
					estimate.Sample{Peak: 2 << 30, Success: true},
					estimate.Sample{Peak: 1 << 30, Success: true},
				)
			},
			args: []string{"--auto", "--cache", "warm", "--max", "4G", "--cpus", "2", "--", "go", "test", "./..."},
			code: 78, says: "variable demand",
		},
		{
			name: "over max",
			seed: func(t *testing.T) { seedEstimate(t, dir, "warm", 5) },
			args: []string{"--auto", "--cache", "warm", "--max", "1G", "--cpus", "2", "--", "go", "test", "./..."},
			code: 78, says: "--max",
		},
		{
			name: "unsupported command",
			seed: func(t *testing.T) {},
			args: []string{"--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "vet", "./..."},
			code: 78, says: "--auto",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOBB_HOME", t.TempDir())
			tc.seed(t)
			f := &fakeBudget{}
			code, _, errs := runs(t, f, tc.args...)
			if code != tc.code || len(f.asked) != 0 || !strings.Contains(errs, tc.says) || !strings.Contains(errs, "NOT started") {
				t.Errorf("exit %d, asked %d, said %q", code, len(f.asked), errs)
			}
			if tc.name == "unsupported command" && strings.Contains(errs, "go vet") {
				t.Errorf("raw command echoed: %q", errs)
			}
		})
	}
}

func TestRunAutoRefusesCorruptHistoryWithoutLaunch(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	ran := filepath.Join(t.TempDir(), "ran")
	fakeCommand(t, "go", `printf x >>"`+ran+`"`)
	dir := t.TempDir()
	t.Chdir(dir)
	key, err := estimate.Key(dir, []string{"go", "test", "./..."}, "warm")
	if err != nil {
		t.Fatal(err)
	}
	store, err := home.File("estimate")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, key+".jsonl"), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeBudget{}
	code, _, errs := runs(t, f, "--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 78 || len(f.asked) != 0 || !strings.Contains(errs, "NOT started") || !strings.Contains(errs, "--auto") || !strings.Contains(errs, "pass --mem") {
		t.Errorf("exit %d, asked %d, said %q", code, len(f.asked), errs)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command ran: %v", err)
	}
}

func TestRunAutoRefusesUnknownWorkingDirectory(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	ran := filepath.Join(t.TempDir(), "ran")
	fakeCommand(t, "go", `printf x >>"`+ran+`"`)
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	f := &fakeBudget{}
	code, _, errs := runs(t, f, "--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "test", "./...")
	if code != 78 || len(f.asked) != 0 || !strings.Contains(errs, "working directory") || !strings.Contains(errs, "NOT started") || !strings.Contains(errs, "pass --mem") {
		t.Errorf("exit %d, asked %d, said %q", code, len(f.asked), errs)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command ran: %v", err)
	}
}

func TestRunAutoKeepsQueueAndStrictChecks(t *testing.T) {
	fakeCommand(t, "go", "exit 0")
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)
	args := []string{"--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--", "go", "test", "./..."}

	t.Run("queue refusal", func(t *testing.T) {
		f := &fakeBudget{err: &scope.Refusal{Short: "no room for 1280 MB"}}
		code, _, errs := runs(t, f, args...)
		if code != exitNoRoom || len(f.asked) != 1 || !strings.Contains(errs, "NOT started: no room") {
			t.Errorf("exit %d, asked %d, said %q", code, len(f.asked), errs)
		}
	})
	t.Run("strict setup failure", func(t *testing.T) {
		f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager)}
		code, _, errs := runs(t, f, args...)
		if code != exitNoLimits || len(f.asked) != 1 || !strings.Contains(errs, "--auto") ||
			!strings.Contains(errs, "require-limits") || strings.Contains(errs, "without a budget") {
			t.Errorf("exit %d, asked %d, said %q", code, len(f.asked), errs)
		}
	})
	t.Run("kernel limits absent", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "ran")
		fakeCommand(t, "go", `printf x >>"`+file+`"`)
		e := newRunEntrance(t, func(string, uint64, uint64) error { return nil })
		dir := t.TempDir()
		t.Chdir(dir)
		seedEstimate(t, dir, "warm", 5)
		code, _, errs := runWithEntrance(t, &e, args...)
		ran, _ := os.ReadFile(file)
		if code != exitNoLimits || len(ran) != 0 || !strings.Contains(errs, "require-limits") {
			t.Errorf("exit %d, ran %q, said %q", code, ran, errs)
		}
	})
}

func TestRunAutoPreservesFlagsAcrossWatcherReexec(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	fakeCommand(t, "go", "exit 0")
	dir := t.TempDir()
	t.Chdir(dir)
	seedEstimate(t, dir, "warm", 5)
	var out bytes.Buffer
	var became [][]string
	f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager), asks: "{asked}"}
	runner{f, nil, &out, &out, false, func(path string, args []string) error {
		became = append(became, append([]string{path}, args...))
		return errors.New("not in a test")
	}}.run([]string{"--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--wait", "5s", "--", "go", "test", "./..."})
	if len(became) != 1 {
		t.Fatalf("became %q", became)
	}
	args := became[0]
	// A cap hit in another job must not invalidate an already queued request.
	recordAuto(t, dir, "warm", estimate.Sample{Capped: true})
	retry := &fakeBudget{err: &scope.Refusal{Short: "no room"}}
	code, _, errs := runs(t, retry, args[3:]...)
	if code != exitNoRoom || !slices.Equal(retry.awaited, []string{"{asked}"}) {
		t.Fatalf("watcher request %v exit %d: %s", retry.awaited, code, errs)
	}
	for _, want := range []string{"--auto", "--cache", "warm", "--max", "2G", "--cpus", "2", "--require-limits", scope.OutsideFlag, "{asked}"} {
		if !slices.Contains(args, want) {
			t.Errorf("reexec %q lacks %q", args, want)
		}
	}
	if slices.Contains(args, "--mem") {
		t.Errorf("reexec %q should not set --mem beside --auto", args)
	}
}

func recordAuto(t *testing.T, dir, cache string, samples ...estimate.Sample) {
	t.Helper()
	key, err := estimate.Key(dir, []string{"go", "test", "./..."}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		if s.CPU == 0 {
			s.CPU = time.Second
		}
		if s.Elapsed == 0 {
			s.Elapsed = time.Second
		}
		if err := estimate.Record(key, s); err != nil {
			t.Fatal(err)
		}
	}
}
