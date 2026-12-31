package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

type fakeBudget struct {
	job    scope.Job
	err    error
	panics bool
	asked  []scope.Request
	// asks is what Outside answers; awaited is what Await was given.
	asks    string
	awaited []string
	failed  int
}

func (f *fakeBudget) Caller(func(string) string) (string, string) { return "session-1", "vibe" }
func (f *fakeBudget) Start(_ int32, r scope.Request, _ func(scope.Budget)) (scope.Job, error) {
	f.asked = append(f.asked, r)
	if f.panics {
		panic("boom")
	}
	return f.job, f.err
}
func (f *fakeBudget) Outside(scope.Request) (string, bool) { return f.asks, f.asks != "" }
func (f *fakeBudget) Await(_ int32, asked string, _ time.Duration, _ func(scope.Budget)) (scope.Job, error) {
	f.awaited = append(f.awaited, asked)
	return f.job, f.err
}
func (f *fakeBudget) Failed(scope.Job) { f.failed++ }
func (f *fakeBudget) Budget(time.Duration) (scope.Budget, error) {
	return scope.Budget{Memory: 5 << 29, Total: 8 << 30, Cores: 2, CPUs: 4, Unreserved: 1 << 30,
		Holding: []scope.Use{{Agent: "claude", Session: "session-9", Label: "blender", Memory: 3 << 30, Used: 1 << 30, CPUs: 2, Since: time.Now()}},
		Waiting: []scope.Use{{Agent: "codex", Session: "session-8", Label: "go test", Memory: 1 << 30, CPUs: 1, Since: time.Now()}}}, f.err
}

func runs(t *testing.T, f *fakeBudget, args ...string) (code int, out, errs string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	var stdout, stderr bytes.Buffer
	code = runner{f, strings.NewReader("typed\n"), &stdout, &stderr, false, func(string, []string) error { return errors.New("no") }}.run(args)
	return code, stdout.String(), stderr.String()
}

func TestRunIsTheCommand(t *testing.T) {
	f := &fakeBudget{job: scope.Job{Grant: scope.Grant{CPUs: 2, Memory: 3 << 30, Sized: true}}}
	code, out, errs := runs(t, f, "--mem", "3G", "--cpus", "2", "--for", "20m", "--", "sh", "-c", `read x; echo "$x $1 $HOBB_CPUS $HOBB_MEMORY"; echo e >&2; exit 7`, "sh", "a b")
	if code != 7 || out != "typed a b 2 3221225472\n" || errs != "e\n" {
		t.Errorf("exit %d, %q, %q", code, out, errs)
	}
	want := scope.Request{Session: "session-1", Agent: "vibe", Label: "sh", Memory: 3 << 30, CPUs: 2, For: 20 * time.Minute, Wait: 90 * time.Second}
	if len(f.asked) != 1 || f.asked[0] != want {
		t.Errorf("asked %+v", f.asked)
	}
}

// The command runs exactly once whatever is wrong with hobb, and never after a refusal.
func TestRunRunsOnceOrNotAtAll(t *testing.T) {
	for name, c := range map[string]struct {
		f    fakeBudget
		code int
		ran  string
		says string
	}{
		"granted":  {fakeBudget{}, 3, "x", ""},
		"no scope": {fakeBudget{err: scope.ErrLeft}, 3, "x", "without a budget"},
		"broken":   {fakeBudget{err: errors.New("no bus")}, 3, "x", "no bus"},
		"a fault":  {fakeBudget{panics: true}, 3, "x", "a fault in hobb"},
		"refused":  {fakeBudget{err: &scope.Refusal{Short: "no room for 3.0 GB"}}, 75, "", "hobb: NOT started: no room for 3.0 GB"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "ran")
			code, _, errs := runs(t, &c.f, "--", "sh", "-c", `printf x >>"$1"; exit 3`, "sh", file)
			ran, _ := os.ReadFile(file)
			if code != c.code || string(ran) != c.ran || !strings.Contains(errs, c.says) || c.says == "" && errs != "" {
				t.Errorf("exit %d, ran %q, said %q", code, ran, errs)
			}
		})
	}
}

// Only a job of our own that did not end well gives its promise back early.
func TestRunSaysWhenItsJobFailed(t *testing.T) {
	for _, c := range []struct {
		f      fakeBudget
		sh     string
		failed int
	}{
		{fakeBudget{}, "exit 0", 0},
		{fakeBudget{}, "exit 1", 1},
		{fakeBudget{}, "kill -9 $$", 1},
		{fakeBudget{job: scope.Job{Nested: true}}, "exit 1", 0},
		{fakeBudget{err: scope.ErrLeft}, "exit 1", 0},
	} {
		if runs(t, &c.f, "--", "sh", "-c", c.sh); c.f.failed != c.failed {
			t.Errorf("%q, %+v: said %d times, want %d", c.sh, c.f.job, c.f.failed, c.failed)
		}
	}
}

func TestRunPassesSignalsOn(t *testing.T) {
	file := filepath.Join(t.TempDir(), "up")
	go func() {
		for range 500 {
			if _, err := os.Stat(file); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	code, out, _ := runs(t, &fakeBudget{}, "--", "sh", "-c", `trap 'echo told; exit 9' TERM; : >"$1"; n=0; while [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done`, "sh", file)
	if code != 9 || out != "told\n" {
		t.Errorf("exit %d, %q", code, out)
	}
	if code, _, _ = runs(t, &fakeBudget{}, "--", "sh", "-c", "kill -9 $$"); code != 137 {
		t.Errorf("killed: exit %d, want 137", code)
	}
}

// The test binary stands in for hobb run.
// A service manager must see an ordinary stop, not a program that failed.
func TestRunEndsByTheSignalThatStoppedIt(t *testing.T) {
	if os.Getenv("HOBB_TEST_STOP") != "" {
		os.Exit(runner{&fakeBudget{}, nil, os.Stdout, os.Stderr, false, become}.run([]string{"--", "sh", "-c", "echo up; exec sleep 60"}))
	}
	// Systemd tells all of a service's processes at once, so the command may be
	// gone before hobb has heard: -1 is all of them.
	for i, sig := range slices.Repeat([]syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP}, 20) {
		all := 1 - 2*(i%2)
		c := exec.Command(os.Args[0], "-test.run=^TestRunEndsByTheSignalThatStoppedIt$")
		c.Env = append(os.Environ(), "HOBB_TEST_STOP=1")
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := out.Read(make([]byte, 3)); err != nil {
			t.Fatal(err)
		}
		_ = syscall.Kill(all*c.Process.Pid, sig)
		_ = c.Wait()
		if st := c.ProcessState.Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != sig {
			t.Errorf("%v to %d: ended with %v", sig, all, c.ProcessState)
		}
	}
}

func TestRunKilledOutrightLeavesNothing(t *testing.T) {
	if file := os.Getenv("HOBB_TEST_CHILD"); file != "" {
		runner{&fakeBudget{}, nil, os.Stdout, os.Stderr, false, become}.run([]string{"--", "sh", "-c", `echo $$ >"$1.tmp"; mv "$1.tmp" "$1"; exec sleep 60`, "sh", file})
		return
	}
	file := filepath.Join(t.TempDir(), "pid")
	c := exec.Command(os.Args[0], "-test.run=^TestRunKilledOutrightLeavesNothing$")
	c.Env = append(os.Environ(), "HOBB_TEST_CHILD="+file)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := 0
	for range 500 {
		if b, err := os.ReadFile(file); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = c.Process.Kill()
	_ = c.Wait()
	if pid == 0 {
		t.Fatal("the command never started")
	}
	for range 300 {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil || strings.Contains(string(b), ") Z ") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Error("the command was left running")
}

func TestRunUsage(t *testing.T) {
	for _, c := range []struct {
		code int
		args []string
	}{
		{2, nil}, {2, []string{"--mem", "3", "--", "true"}}, {2, []string{"--mem", "1M", "--", "true"}}, {2, []string{"--mem", "3G", "--max", "2G", "--", "true"}}, {2, []string{"--max", "x", "--", "true"}}, {2, []string{"--mem", "-3G", "--", "true"}},
		{2, []string{"--cpus", "0", "--", "true"}}, {2, []string{"--session", "x", "--", "true"}}, {2, []string{"--wait", "-1s", "--", "true"}},
		{127, []string{"--", "no-such-command-here"}},
	} {
		f := &fakeBudget{}
		if code, _, errs := runs(t, f, c.args...); code != c.code || errs == "" || len(f.asked) != 0 {
			t.Errorf("%q: exit %d, %q, asked %d", c.args, code, errs, len(f.asked))
		}
	}
}

func TestTheLabelIsTheProgramItself(t *testing.T) {
	for want, args := range map[string][]string{
		"blender": {"env", "HOME=/x", "A=b", "/opt/blender", "-b"}, "go test": {"go", "test", "./..."}, "sh": {"env", "A=b", "nice", "-n", "15", "sh", "-c", "true"}, "env": {"env", "A=b"},
	} {
		f := &fakeBudget{err: &scope.Refusal{Short: "no"}}
		if runs(t, f, append([]string{"--"}, args...)...); len(f.asked) != 1 && want != "blender" {
			t.Logf("%q is not here", args[0])
		} else if len(f.asked) == 1 && f.asked[0].Label != want {
			t.Errorf("%q: label %q, want %q", args, f.asked[0].Label, want)
		}
	}
}

func TestParseSize(t *testing.T) {
	for s, want := range map[string]uint64{"3G": 3 << 30, "3GB": 3 << 30, "1.5GiB": 3 << 29, "800M": 800 << 20, "800mb": 800 << 20} {
		if n, err := parseSize(s); err != nil || n != want {
			t.Errorf("%s: %d %v", s, n, err)
		}
	}
}

func TestHint(t *testing.T) {
	const gib = 1 << 30
	sized := scope.Job{Grant: scope.Grant{Memory: 3 * gib, Sized: true, Cap: 3 * gib}}
	guessed := scope.Job{Grant: scope.Grant{Memory: gib, Cap: 4 * gib}}
	for name, c := range map[string]struct {
		job          scope.Job
		peak, killed uint64
		took         time.Duration
		want         string
		worked       time.Duration // 0 is all the time
	}{
		"killed":          {sized, 3 * gib, 1, time.Minute, "own cap of 3.0 GB", 0},
		"used it well":    {sized, 2 * gib, 0, time.Minute, "", 0},
		"far too much":    {sized, gib / 2, 0, time.Minute, "--mem 768M --max 3072M would do", 0},
		"over too soon":   {sized, gib / 2, 0, time.Second, "", 0},
		"never measured":  {sized, 0, 0, time.Minute, "", 0},
		"guess held":      {guessed, gib / 2, 0, time.Minute, "", 0},
		"only waited":     {sized, 5 << 20, 0, time.Minute, "run it without hobb run", 200 * time.Millisecond},
		"small, but busy": {sized, 5 << 20, 0, time.Minute, "--mem 256M --max 3072M would do", 30 * time.Second},
		"big, but idle":   {sized, 2 * gib, 0, time.Minute, "", 200 * time.Millisecond},
		"a short wait":    {sized, 5 << 20, 0, 3 * time.Second, "", time.Millisecond},
		"outgrew":         {guessed, 2 * gib, 0, time.Minute, "next time ask with --mem 2560M", 0},
	} {
		if got := hint(c.job, c.peak, c.killed, c.took, cmp.Or(c.worked, c.took)); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestBudgetSaysWhoHoldsWhat(t *testing.T) {
	var out, errs bytes.Buffer
	if code := budgetWith(nil, &fakeBudget{}, &out, &errs); code != 0 {
		t.Fatal(code, errs.String())
	}
	for _, want := range []string{"2 of 4 cpus and 2.5 GB of 8.0 GB", "claude session-9, blender, 3.0 GB, 2 cpus", "using 1.0 GB", "reserved nothing use 1.0 GB",
		"1 in line: codex session-8, go test", "hobb run --mem"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q in\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := budgetWith([]string{"--json"}, &fakeBudget{}, &out, &errs); code != 0 || !strings.Contains(out.String(), `"cpus_free": 2`) {
		t.Errorf("%d %s", code, out.String())
	}
}

// Where systemd cannot be reached, hobb run becomes one that asks the watcher.
func TestRunInASandboxAsksTheWatcher(t *testing.T) {
	var became [][]string
	run := func(f *fakeBudget, args ...string) (int, string) {
		var out bytes.Buffer
		code := runner{f, nil, &out, &out, false, func(path string, args []string) error {
			became = append(became, append([]string{path}, args...))
			return errors.New("not in a test")
		}}.run(args)
		return code, out.String()
	}
	f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager), asks: "{asked}"}
	run(f, "--mem", "1G", "--cpus", "2", "--wait", "5s", "--", "true", "a b")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{exe, "hobb", "run", "--outside", "{asked}", "--wait", "5s", "--cpus", "2", "--", "true", "a b"}
	if len(became) != 1 || !slices.Equal(became[0], want) {
		t.Fatalf("became %q, want %q", became, want)
	}
	// With nobody serving it stays what it is and runs the command.
	became = nil
	if code, out := run(&fakeBudget{err: scope.ErrNoManager}, "--", "sh", "-c", "exit 4"); code != 4 || len(became) != 0 || !strings.Contains(out, "without a budget") {
		t.Errorf("%d %q %q", code, became, out)
	}
	// The one that asks waits, and does not ask again.
	f = &fakeBudget{err: &scope.Refusal{Short: "no room"}}
	if code, _ := run(f, "--outside", "{asked}", "--wait", "5s", "--", "false"); code != 75 || len(f.awaited) != 1 || len(f.asked) != 0 || len(became) != 0 {
		t.Errorf("%d, awaited %q, asked %d, became %q", code, f.awaited, len(f.asked), became)
	}
	// Unanswered, it becomes the command: its own command line must stop asking.
	run(&fakeBudget{err: errors.New("no answer")}, "--outside", "{asked}", "--", "sh", "-c", ":")
	if len(became) != 1 || !slices.Equal(became[0][1:], []string{"sh", "-c", ":"}) {
		t.Errorf("became %q", became)
	}
}

// A strict run never turns a limit setup failure into an unmanaged launch.
func TestRunRequireLimitsNeverFallsBack(t *testing.T) {
	for name, c := range map[string]struct {
		f    fakeBudget
		args []string
		says string
	}{
		"missing systemd":   {fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager)}, nil, "no bus"},
		"left where it is":  {fakeBudget{err: fmt.Errorf("own unit: %w", scope.ErrLeft)}, nil, "own unit"},
		"permission denied": {fakeBudget{err: errors.New("permission denied: busctl")}, nil, "permission denied"},
		"a fault":           {fakeBudget{panics: true}, nil, "a fault in hobb"},
		"outside failed":    {fakeBudget{err: errors.New("no answer")}, []string{"--outside", "{asked}"}, "no answer"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "ran")
			var stdout, stderr bytes.Buffer
			var became [][]string
			args := append([]string{"--require-limits"}, c.args...)
			args = append(args, "--", "sh", "-c", `printf x >>"$1"; exit 3`, "sh", file)
			code := runner{&c.f, strings.NewReader(""), &stdout, &stderr, false, func(path string, args []string) error {
				became = append(became, append([]string{path}, args...))
				return errors.New("not in a test")
			}}.run(args)
			ran, _ := os.ReadFile(file)
			if code != exitNoLimits || len(ran) != 0 || len(became) != 0 ||
				!strings.Contains(stderr.String(), c.says) || !strings.Contains(stderr.String(), "require-limits") ||
				strings.Contains(stderr.String(), "without a budget") || strings.Contains(stderr.String(), "no room") {
				t.Errorf("exit %d, ran %q, became %q, said %q", code, ran, became, stderr.String())
			}
		})
	}
}

func TestRunRequireLimitsKeepsRefusalAndChildExit(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran")
	code, _, errs := runs(t, &fakeBudget{err: &scope.Refusal{Short: "no room for 3.0 GB"}},
		"--require-limits", "--", "sh", "-c", `printf x >>"$1"`, "sh", file)
	if ran, _ := os.ReadFile(file); code != 75 || len(ran) != 0 || !strings.Contains(errs, "NOT started: no room for 3.0 GB") {
		t.Errorf("refused: exit %d, ran %q, said %q", code, ran, errs)
	}
	e := newRunEntrance(t, func(dir string, weight, max uint64) error {
		return writeKernelLimits(t, dir, weight, max)
	})
	code, out, errs := runWithEntrance(t, &e, "--require-limits", "--mem", "3G", "--cpus", "2",
		"--", "sh", "-c", `printf x >>"$1"; echo "$HOBB_CPUS $HOBB_MEMORY"; echo e >&2; exit 7`, "sh", file)
	if ran, _ := os.ReadFile(file); code != 7 || string(ran) != "x" || out != "2 3221225472\n" || errs != "e\n" {
		t.Errorf("allowed: exit %d, ran %q, out %q, said %q", code, ran, out, errs)
	}
}

// In a sandbox a strict run still asks the watcher, and the relaunched process
// keeps the strict flag and explicit --max so a watcher failure or a cap above
// --max cannot become an unmanaged launch.
func TestRunRequireLimitsStillAsksTheWatcher(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran")
	var stdout, stderr bytes.Buffer
	var became [][]string
	f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager), asks: "{asked}"}
	code := runner{f, strings.NewReader(""), &stdout, &stderr, false, func(path string, args []string) error {
		became = append(became, append([]string{path}, args...))
		return errors.New("not in a test")
	}}.run([]string{"--require-limits", "--mem", "1G", "--max", "2G", "--cpus", "2", "--wait", "5s", "--", "sh", "-c", `printf x >>"$1"`, "sh", file})
	ran, _ := os.ReadFile(file)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{exe, "hobb", "run", scope.OutsideFlag, "{asked}", "--wait", "5s", "--cpus", "2", "--max", "2G", "--require-limits", "--", "sh", "-c", `printf x >>"$1"`, "sh", file}
	if len(ran) != 0 || code != exitNoLimits || len(became) != 1 || !slices.Equal(became[0], want) {
		t.Errorf("exit %d, ran %q, became %q, want %q, said %q", code, ran, became, want, stderr.String())
	}
}

// Without --require-limits, a sandbox relaunch keeps its old command line and
// does not add --max.
func TestRunInASandboxDoesNotAddMaxWhenNotStrict(t *testing.T) {
	var out bytes.Buffer
	var became [][]string
	f := &fakeBudget{err: fmt.Errorf("%w: no bus", scope.ErrNoManager), asks: "{asked}"}
	runner{f, nil, &out, &out, false, func(path string, args []string) error {
		became = append(became, append([]string{path}, args...))
		return errors.New("not in a test")
	}}.run([]string{"--mem", "1G", "--max", "2G", "--cpus", "2", "--wait", "5s", "--", "true"})
	if len(became) != 1 || slices.Contains(became[0], "--max") {
		t.Errorf("became %q", became)
	}
}

// A strict run refuses a watcher's job whose cap is above the explicit --max,
// before the command starts.
func TestRunRequireLimitsRejectsJobCapAboveMax(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran")
	var stdout, stderr bytes.Buffer
	var became [][]string
	f := &fakeBudget{job: scope.Job{Grant: scope.Grant{Memory: 1 << 30, Cap: 2 << 30, Sized: true}}}
	code := runner{f, strings.NewReader(""), &stdout, &stderr, false, func(path string, args []string) error {
		became = append(became, append([]string{path}, args...))
		return errors.New("not in a test")
	}}.run([]string{"--require-limits", "--outside", "{asked}", "--mem", "1G", "--max", "1G", "--", "sh", "-c", `printf x >>"$1"`, "sh", file})
	ran, _ := os.ReadFile(file)
	said := stderr.String()
	if code != exitNoLimits || len(ran) != 0 || len(became) != 0 || f.failed != 1 ||
		!strings.Contains(said, "require-limits") || !strings.Contains(said, "cap") || !strings.Contains(said, "above --max") ||
		strings.Contains(said, "without a budget") || strings.Contains(said, "no room") {
		t.Errorf("exit %d, ran %q, became %q, failed %d, said %q", code, ran, became, f.failed, said)
	}
}

// A strict run accepts a watcher's job whose cap matches --max.
func TestRunRequireLimitsAcceptsJobCapAtMax(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran")
	var stdout, stderr bytes.Buffer
	f := &fakeBudget{job: scope.Job{Grant: scope.Grant{Memory: 1 << 30, Cap: 1 << 30, Sized: true}}}
	code := runner{f, strings.NewReader(""), &stdout, &stderr, false, func(string, []string) error {
		return errors.New("not in a test")
	}}.run([]string{"--require-limits", "--outside", "{asked}", "--mem", "1G", "--max", "1G", "--", "sh", "-c", `printf x >>"$1"`, "sh", file})
	ran, _ := os.ReadFile(file)
	if code != exitNoLimits || len(ran) != 0 || f.failed != 1 || strings.Contains(stderr.String(), "above --max") {
		t.Errorf("exit %d, ran %q, failed %d, said %q", code, ran, f.failed, stderr.String())
	}
}

// Without --require-limits, a returned cap above --max still runs the command.
func TestRunWithoutRequireLimitsAcceptsJobCapAboveMax(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran")
	f := &fakeBudget{job: scope.Job{Grant: scope.Grant{Memory: 1 << 30, Cap: 2 << 30, Sized: true}}}
	code, _, errs := runs(t, f, "--outside", "{asked}", "--mem", "1G", "--max", "1G", "--", "sh", "-c", `printf x >>"$1"; exit 7`, "sh", file)
	ran, _ := os.ReadFile(file)
	if code != 7 || string(ran) != "x" || errs != "" {
		t.Errorf("exit %d, ran %q, said %q", code, ran, errs)
	}
}

// runSystemd answers success and records where the pid was moved. start may
// create the kernel files the response claims to have set.
type runSystemd struct {
	groups map[int32]string
	start  func(group string, weight, max uint64) error
}

func (s *runSystemd) Root() (string, error)                   { return "", nil }
func (s *runSystemd) LimitSlice(string, uint64, uint64) error { return nil }
func (s *runSystemd) StartScope(name, slice string, pid int32, weight, max uint64) error {
	group := "/" + slice + "/" + name
	s.groups[pid] = group
	if s.start != nil {
		return s.start(group, weight, max)
	}
	return nil
}

func newRunEntrance(t *testing.T, limits func(dir string, weight, max uint64) error) scope.Entrance {
	t.Helper()
	t.Setenv(home.Env, t.TempDir())
	root := t.TempDir()
	sys := &runSystemd{groups: map[int32]string{}}
	if limits != nil {
		sys.start = func(group string, weight, max uint64) error {
			return limits(filepath.Join(root, group), weight, max)
		}
	}
	e := scope.New()
	e.Systemd, e.CgroupRoot, e.CPUs = sys, root, 4
	pid := int32(os.Getpid())
	e.Cgroup = func(p int32) (string, error) {
		if g := sys.groups[p]; g != "" {
			return g, nil
		}
		return "/system.slice/agent.service", nil
	}
	e.Memory = func() (uint64, uint64, error) { return 8 << 30, 5 << 30, nil }
	snap := newFakeSnap()
	snap.self = pid
	snap.procs = []model.ProcInfo{{Pid: 200, Name: "claude", PPid: 1}, {Pid: pid, Name: "hobb", PPid: 200}}
	e.Processes = func() (scope.Snapshot, error) { return snap, nil }
	e.Born = func(p int32) (uint64, bool) { return uint64(p), true }
	e.Boot = func() string { return "boot" }
	e.Sessions = func(int32) []string { return nil }
	return e
}

func runWithEntrance(t *testing.T, e *scope.Entrance, args ...string) (code int, out, errs string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	var stdout, stderr bytes.Buffer
	code = runner{e, strings.NewReader("typed\n"), &stdout, &stderr, false, func(string, []string) error { return errors.New("no") }}.run(args)
	return code, stdout.String(), stderr.String()
}

func writeKernelLimits(t *testing.T, dir string, weight, max uint64) error {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(fmt.Sprintf("%d\n", max)), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "cpu.weight"), []byte(fmt.Sprintf("%d\n", weight)), 0o600)
}

// A successful systemd answer is not enough when the kernel shows no limits.
func TestRunRequireLimitsRejectsUnverifiedKernelLimits(t *testing.T) {
	for name, c := range map[string]struct {
		limits func(dir string, weight, max uint64) error
		says   string
	}{
		"absent limits": {func(string, uint64, uint64) error { return nil }, "memory.max"},
		"mismatched limit": {func(dir string, weight, max uint64) error {
			return writeKernelLimits(t, dir, weight, max-1)
		}, "memory.max"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRunEntrance(t, c.limits)
			file := filepath.Join(t.TempDir(), "ran")
			code, _, errs := runWithEntrance(t, &e, "--require-limits", "--mem", "3G", "--cpus", "2",
				"--", "sh", "-c", `printf x >>"$1"; exit 7`, "sh", file)
			ran, _ := os.ReadFile(file)
			if code != exitNoLimits || len(ran) != 0 || !strings.Contains(errs, "require-limits") ||
				!strings.Contains(errs, c.says) || strings.Contains(errs, "without a budget") {
				t.Errorf("exit %d, ran %q, said %q", code, ran, errs)
			}
		})
	}
}

// Without the strict flag, kernel verification is not demanded.
func TestRunWithoutRequireLimitsKeepsRunningWhenKernelLimitsAreAbsent(t *testing.T) {
	e := newRunEntrance(t, func(string, uint64, uint64) error { return nil })
	code, out, errs := runWithEntrance(t, &e, "--mem", "3G", "--cpus", "2",
		"--", "sh", "-c", `echo "$HOBB_CPUS $HOBB_MEMORY"; exit 4`)
	if code != 4 || out != "2 3221225472\n" || errs != "" {
		t.Errorf("exit %d, out %q, said %q", code, out, errs)
	}
}

// A nested run only rejects other limits when strict; by default it keeps its
// outer budget for the command's environment.
func TestRunNestedLimitsFollowRequireLimits(t *testing.T) {
	for name, c := range map[string]struct {
		strict    bool
		code      int
		out, errs string
	}{
		"default keeps outer budget": {false, 4, "2 3221225472\n", ""},
		"strict rejects":             {true, exitNoLimits, "", "require-limits"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOBB_CPUS", "")
			t.Setenv("HOBB_MEMORY", "")
			e := newRunEntrance(t, func(dir string, weight, max uint64) error {
				return writeKernelLimits(t, dir, weight, max)
			})
			pid := int32(os.Getpid())
			_, err := e.Start(pid, scope.Request{Session: "session-a", Agent: "claude", Label: "make",
				Memory: 3 << 30, CPUs: 2, Wait: time.Second}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--session", "session-a", "--mem", "2G", "--cpus", "1"}
			if c.strict {
				args = append(args, "--require-limits")
			}
			args = append(args, "--", "sh", "-c", `echo "$HOBB_CPUS $HOBB_MEMORY"; exit 4`)
			code, out, errs := runWithEntrance(t, &e, args...)
			if code != c.code || out != c.out || (c.errs == "" && errs != "") ||
				(c.errs != "" && !strings.Contains(errs, c.errs)) {
				t.Errorf("exit %d, out %q, said %q", code, out, errs)
			}
		})
	}
}
