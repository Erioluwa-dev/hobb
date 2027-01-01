package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
	"github.com/Erioluwa-dev/hobb/internal/heavy"
	"github.com/Erioluwa-dev/hobb/internal/label"
	"github.com/Erioluwa-dev/hobb/internal/platform"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const (
	runWait  = 90 * time.Second
	runLeast = 64 << 20
	// The exit code that says limits could not be set or verified and the
	// command did not start: sysexits' EX_UNAVAILABLE, distinct from a busy
	// machine's 75.
	exitNoLimits = 69
	// The exit code that says --auto could not pick a reservation and the
	// command did not start: sysexits' EX_CONFIG, distinct from the command's
	// own 1 and 2.
	exitNoEstimate = 78
	// A shorter job says too little about what the next one needs.
	hintAfter = 10 * time.Second
	hintFrom  = 1 << 30
)

// budgeter is the part of scope.Entrance the commands need.
type budgeter interface {
	Caller(getenv func(string) string) (session, agent string)
	Start(pid int32, r scope.Request, waiting func(scope.Budget)) (scope.Job, error)
	Outside(r scope.Request) (string, bool)
	Await(pid int32, asked string, wait time.Duration, waiting func(scope.Budget)) (scope.Job, error)
	Failed(j scope.Job)
	Budget(look time.Duration) (scope.Budget, error)
}

type runner struct {
	budgeter
	stdin          io.Reader
	stdout, stderr io.Writer
	terminal       bool // ^C reaches the command without us
	// become replaces this program, and only returns when it cannot.
	become func(path string, args []string) error
}

// learned is what an opt-in --learn run records once its command ends.
type learned struct {
	args  []string
	cache string
}

func runJobCmd(args []string, stdout, stderr io.Writer) int {
	return runner{scope.New(), os.Stdin, stdout, stderr, platform.StdinIsTerminal(), become}.run(args)
}

// run runs a command once it is its turn. Whatever goes wrong with hobb itself,
// the command runs once; only a refusal keeps it from running.
func (r runner) run(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(r.stderr)
	mem := fs.String("mem", "", "memory the job needs, such as 3G or 800M; also its cap")
	auto := fs.Bool("auto", false, "use the learned memory estimate as --mem; needs --max, --cpus and --cache cold or warm")
	most := fs.String("max", "", "memory it may grow to, when that can be more than --mem")
	cpus := fs.Int("cpus", 1, "cores the job keeps busy")
	expect := fs.Duration("for", 0, "how long it will take, as a hint to others")
	wait := fs.Duration("wait", runWait, "how long to wait for room")
	require := fs.Bool("require-limits", false, "refuse to run unless hobb can apply and verify the resource limits")
	learnFlag := fs.Bool("learn", false, "record this measured run to learn future memory estimates")
	cache := fs.String("cache", "unknown", "cache state for --learn or --auto: unknown, cold or warm")
	session := fs.String("session", "", "who asks; default: found by itself")
	outside := fs.String(scope.OutsideFlag[2:], "", "used by hobb itself")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	cacheGiven := seen["cache"]
	usageErr := func(format string, a ...any) int {
		fmt.Fprintf(r.stderr, "hobb run: "+format+"\n", a...)
		return 2
	}
	strict := *require || *auto
	req := scope.Request{CPUs: *cpus, For: *expect, Wait: *wait, Strict: strict}
	if *mem != "" {
		n, err := parseSize(*mem)
		if err != nil {
			return usageErr("%v", err)
		}
		req.Memory = n
	}
	if *most != "" {
		n, err := parseSize(*most)
		if err != nil {
			return usageErr("%v", err)
		}
		if req.Max = n; n < req.Memory {
			return usageErr("--max is not less than --mem")
		}
	}
	switch {
	case fs.NArg() == 0:
		return usageErr("no command; write hobb run [--mem 3G] [--cpus 2] -- <command>")
	case *cpus < 1 || *wait < 0 || *expect < 0:
		return usageErr("--cpus is at least 1, and --wait and --for are not negative")
	case *session != "" && !scope.Valid(*session):
		return usageErr("--session takes 8 to 64 letters, digits and dashes")
	case !*learnFlag && !*auto && cacheGiven:
		return usageErr("--cache only goes with --learn or --auto")
	case *cache != "unknown" && *cache != "cold" && *cache != "warm":
		return usageErr("--cache is unknown, cold or warm")
	case *auto && seen["mem"]:
		return usageErr("--auto takes memory from the estimate; do not also pass --mem")
	case *auto && !seen["max"]:
		return usageErr("--auto needs an explicit --max")
	case *auto && !seen["cpus"]:
		return usageErr("--auto needs an explicit --cpus")
	case *auto && *cache == "unknown":
		return usageErr("--auto needs a known --cache: cold or warm")
	}
	// Before the wait: a command that is not there needs no room.
	path, err := exec.LookPath(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(r.stderr, "hobb run: %v\n", err)
		if errors.Is(err, os.ErrPermission) {
			return 126
		}
		return 127
	}
	// The watcher already has the reservation in the original request.
	if *auto && *outside == "" {
		if code := r.applyAuto(&req, *cache, fs.Args()); code != 0 {
			return code
		}
	}
	strictNote := "--require-limits"
	if *auto {
		strictNote = "--auto implies --require-limits"
	}
	started := heavy.Program(fs.Args())
	if len(started) == 0 {
		started = fs.Args()
	}
	req.Label = label.From(strings.Join(started, " "))
	job, err := r.start(req, *session, *outside)
	if errors.Is(err, scope.ErrNoManager) && *outside == "" {
		// Probably in an agent's sandbox: ask the watcher, by what our command
		// line says.
		if asked, ok := r.Outside(r.request(req, *session)); ok {
			if exe, xerr := os.Executable(); xerr == nil {
				again := []string{"hobb", "run", scope.OutsideFlag, asked, "--wait", wait.String(), "--cpus", strconv.Itoa(*cpus)}
				if *auto {
					again = append(again, "--auto")
					if *most != "" {
						again = append(again, "--max", *most)
					}
					again = append(again, "--cache", *cache)
				}
				if strict {
					if *most != "" && !*auto {
						again = append(again, "--max", *most)
					}
					again = append(again, "--require-limits")
				}
				if *learnFlag {
					again = append(again, "--learn")
					if cacheGiven && !*auto {
						again = append(again, "--cache", *cache)
					}
				}
				again = append(again, "--")
				_ = r.become(exe, append(again, fs.Args()...))
			}
		}
	}
	var refused *scope.Refusal
	if errors.As(err, &refused) {
		fmt.Fprintf(r.stderr, "hobb: NOT started: %s. `hobb budget` shows who holds what; ask for less, or wait longer in the background with --wait 1h\n", refused.Short)
		return exitNoRoom
	}
	if strict && err != nil {
		fmt.Fprintf(r.stderr, "hobb: NOT started: limits could not be set (%s): %v; this is a setup failure, not a busy machine\n", strictNote, err)
		return exitNoLimits
	}
	// A service manager may report success while the kernel shows no such
	// limit. Strict runs read the kernel's own files before starting anything.
	if strict {
		if req.Max > 0 && job.Cap > req.Max {
			if !job.Nested {
				r.Failed(job)
			}
			fmt.Fprintf(r.stderr, "hobb: NOT started: limits could not be verified (%s): job cap %s is above --max %s; this is a setup failure, not a busy machine\n", strictNote, scope.Size(job.Cap), scope.Size(req.Max))
			return exitNoLimits
		}
		if verr := job.VerifyLimits(); verr != nil {
			if !job.Nested {
				r.Failed(job)
			}
			fmt.Fprintf(r.stderr, "hobb: NOT started: limits could not be verified (%s): %v; this is a setup failure, not a busy machine\n", strictNote, verr)
			return exitNoLimits
		}
	}
	if err != nil {
		fmt.Fprintf(r.stderr, "hobb: running without a budget: %v\n", err)
		if *outside != "" {
			// Our command line still asks, and a late answer would move only us.
			_ = r.become(path, fs.Args())
		}
	}
	cmd := exec.Command(path, fs.Args()[1:]...)
	cmd.Args[0] = fs.Arg(0)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = r.stdin, r.stdout, r.stderr
	if err == nil {
		cmd.Env = append(os.Environ(), fmt.Sprintf("HOBB_CPUS=%d", job.CPUs), fmt.Sprintf("HOBB_MEMORY=%d", job.Memory))
	}
	var learn *learned
	if *learnFlag {
		learn = &learned{args: fs.Args(), cache: *cache}
	}
	measured := err == nil && !job.Nested
	if learn != nil && !measured {
		fmt.Fprintln(r.stderr, "hobb: --learn: no measurement recorded: this run did not use its own memory scope")
	}
	return r.child(cmd, job, measured, learn)
}

// applyAuto fills req.Memory from the trusted estimate for the command and
// cache state once, before asking the budget or starting anything.
func (r runner) applyAuto(req *scope.Request, cache string, args []string) int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(r.stderr, "hobb run: NOT started: --auto cannot determine the working directory; pass --mem <size> instead of --auto and --cache")
		return exitNoEstimate
	}
	key, err := estimate.Key(dir, args, cache)
	if err != nil {
		fmt.Fprintln(r.stderr, "hobb run: NOT started: --auto cannot use an estimate for this command; it is not supported or is invalid; pass --mem <size> instead of --auto and --cache")
		return exitNoEstimate
	}
	samples, err := estimate.Load(key)
	if err != nil {
		fmt.Fprintln(r.stderr, "hobb run: NOT started: --auto cannot read recorded estimate history; pass --mem <size> instead of --auto and --cache")
		return exitNoEstimate
	}
	f := estimate.Predict(samples)
	if f.Reserve == 0 {
		fmt.Fprintf(r.stderr, "hobb run: NOT started: --auto has no trusted memory estimate: %s; pass --mem <size> --learn instead of --auto to record a run\n", f.Reason)
		return exitNoEstimate
	}
	if f.Reserve > req.Max {
		fmt.Fprintf(r.stderr, "hobb run: NOT started: --auto estimate reserve %s is above --max %s; raise --max, or pass --mem <size> instead of --auto and --cache\n", scope.Size(f.Reserve), scope.Size(req.Max))
		return exitNoEstimate
	}
	req.Memory = f.Reserve
	return 0
}

func (r runner) request(req scope.Request, session string) scope.Request {
	req.Session, req.Agent = r.Caller(os.Getenv)
	if session != "" {
		req.Session = session
	}
	return req
}

func (r runner) start(req scope.Request, session, outside string) (job scope.Job, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("a fault in hobb: %v", p)
		}
	}()
	asked := time.Now()
	waited := false
	tell := func(b scope.Budget) {
		waited = true
		fmt.Fprintf(r.stderr, "hobb: waiting for room, at most %s; %s\n", req.Wait, freeNow(b))
		for _, u := range b.Holding {
			fmt.Fprintf(r.stderr, "hobb:   held: %s\n", u.Line(time.Now()))
		}
	}
	if outside != "" {
		job, err = r.Await(int32(os.Getpid()), outside, req.Wait, tell)
	} else {
		job, err = r.Start(int32(os.Getpid()), r.request(req, session), tell)
	}
	if err == nil && waited {
		fmt.Fprintf(r.stderr, "hobb: started after %s\n", time.Since(asked).Round(time.Second))
	}
	return job, err
}

// child runs cmd to its end, passes signals on and answers with its exit code.
func (r runner) child(cmd *exec.Cmd, job scope.Job, measured bool, learn *learned) int {
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	// Killed outright we can pass nothing on, and the command must not stay behind.
	runtime.LockOSThread() // the kernel goes by the thread that starts it
	defer runtime.UnlockOSThread()
	dieWithUs(cmd)
	if err := cmd.Start(); err != nil {
		if measured {
			r.Failed(job)
		}
		fmt.Fprintf(r.stderr, "hobb run: %v\n", err)
		return 126
	}
	began, peak, done := time.Now(), atomic.Uint64{}, make(chan struct{})
	go func() {
		look := time.NewTicker(time.Second)
		defer look.Stop()
		for {
			select {
			case <-done:
				return
			case s := <-signals:
				if !r.terminal || s != os.Interrupt && s != syscall.SIGQUIT {
					_ = cmd.Process.Signal(s) // it may have ended just now
				}
			case <-look.C:
				if n, err := job.Used(); measured && err == nil {
					peak.Store(max(peak.Load(), n))
				}
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	if measured {
		success := cmd.ProcessState != nil && cmd.ProcessState.Success()
		if !success {
			r.Failed(job)
		}
		var worked time.Duration
		if st := cmd.ProcessState; st != nil {
			worked = st.UserTime() + st.SystemTime()
		}
		if learn != nil {
			r.recordLearning(job, *learn, began, worked, success)
		}
		if h := hint(job, peak.Load(), job.Killed(), time.Since(began), worked); h != "" {
			fmt.Fprintln(r.stderr, h)
		}
	}
	// Stopped: end the same way, or a service manager takes an ordinary stop for
	// a failure. Whether we were told too is no question: we may hear it later.
	if st := cmd.ProcessState; st != nil {
		if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() && slices.Contains([]syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP}, ws.Signal()) {
			dieBy(ws.Signal())
		}
	}
	return exitCode(cmd, err)
}

// recordLearning stores one measured run from a budgeted, non-nested launch.
// An error here is only warned about and never changes the child's status.
func (r runner) recordLearning(job scope.Job, l learned, began time.Time, worked time.Duration, success bool) {
	say := func(err error) { fmt.Fprintf(r.stderr, "hobb: this run was not recorded for learning: %v\n", err) }
	dir, err := os.Getwd()
	if err != nil {
		say(err)
		return
	}
	key, err := estimate.Key(dir, l.args, l.cache)
	if err != nil {
		say(err)
		return
	}
	peak, err := job.Peak()
	if err != nil {
		say(errors.New("memory peak is unavailable"))
		return
	}
	s := estimate.Sample{
		Peak:     peak,
		Reserved: job.Memory,
		Cap:      job.Cap,
		CPU:      worked,
		Elapsed:  time.Since(began),
		Success:  success,
		Capped:   job.Killed() > 0,
	}
	if err := estimate.Record(key, s); err != nil {
		say(err)
	}
}

func exitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState == nil {
		return 1
	}
	if st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		return 128 + int(st.Signal())
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 || err == nil {
		return code
	}
	return 1 // it ended well, but its output could not be passed on
}

// hint is what the next run of this job should do differently, or "".
// worked is the CPU time of the command and all it started and waited for.
func hint(job scope.Job, peak, killed uint64, took, worked time.Duration) string {
	switch {
	case killed > 0:
		return fmt.Sprintf("hobb: a process of this job was killed at the job's own cap of %s: ask for more with --mem or --max, or run it smaller", scope.Size(job.Cap))
	case took >= hintAfter && peak > 0 && peak < runLeast && worked < took/50:
		// Less --mem would be the wrong advice: it held a turn for nothing.
		return fmt.Sprintf("hobb: this job hardly worked itself (up to %s, %s of CPU in %s) but kept %s and %d cpus from others. If it only waits for work done elsewhere, run it without hobb run",
			scope.Size(peak), worked.Round(100*time.Millisecond), took.Round(time.Second), scope.Size(job.Memory), job.CPUs)
	case !job.Sized && peak > job.Memory:
		return fmt.Sprintf("hobb: this job used up to %s but had only %s kept for it: next time ask with --mem %s", scope.Size(peak), scope.Size(job.Memory), roomy(peak))
	// The peak is of one run, seen once a second: the next may need more, so the
	// cap stays where it was.
	case job.Sized && took >= hintAfter && peak > 0 && job.Memory >= hintFrom && peak < job.Memory/2:
		return fmt.Sprintf("hobb: this job used up to %s of the %s kept for it: --mem %s --max %s would do", scope.Size(peak), scope.Size(job.Memory), roomy(peak), megabytes(max(job.Cap, job.Memory)))
	}
	return ""
}

func megabytes(n uint64) string { return fmt.Sprintf("%dM", n>>20) }

// roomy is a size to ask for after a peak: a fifth more, in steps of 256 MiB.
func roomy(peak uint64) string {
	const step = 256
	return fmt.Sprintf("%dM", (peak/5*6>>20/step+1)*step)
}

var size = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*([MmGg])(?:[Ii]?[Bb])?$`)

func parseSize(s string) (uint64, error) {
	m := size.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q is no size; write 800M or 3G", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	unit := float64(1 << 20)
	if strings.EqualFold(m[2], "g") {
		unit = 1 << 30
	}
	if n *= unit; err != nil || n < runLeast || n > math.MaxInt64/2 {
		return 0, fmt.Errorf("%q is not a size a job can have; the least is %s", s, scope.Size(runLeast))
	}
	return uint64(n), nil
}

func freeNow(b scope.Budget) string {
	return fmt.Sprintf("free now: %d of %d cpus and %s of %s memory", b.Cores, b.CPUs, scope.Size(b.Memory), scope.Size(b.Total))
}

func budgetCmd(args []string, stdout, stderr io.Writer) int {
	return budgetWith(args, scope.New(), stdout, stderr)
}

func budgetWith(args []string, e budgeter, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("budget", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "budget takes only --json")
		return 2
	}
	b, err := e.Budget(scope.Look)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	now := time.Now()
	hint := firstWait(b, now)
	if *asJSON {
		if hint == 0 {
			return writeJSON(stdout, stderr, b)
		}
		return writeJSON(stdout, stderr, struct {
			scope.Budget
			FirstWait time.Duration `json:"first_wait_estimate_ns"`
		}{b, hint})
	}
	fmt.Fprintln(stdout, freeNow(b))
	for _, u := range b.Holding {
		fmt.Fprintf(stdout, "  held: %s, using %s\n", u.Line(now), scope.Size(u.Used))
	}
	if b.Unreserved >= runLeast {
		fmt.Fprintf(stdout, "  heavy jobs that reserved nothing use %s\n", scope.Size(b.Unreserved))
	}
	for i, u := range b.Waiting {
		fmt.Fprintf(stdout, "  waiting, %d in line: %s\n", i+1, u.Line(now))
	}
	if hint > 0 {
		fmt.Fprintf(stdout, "  first job may fit in about %s if current jobs finish on schedule\n", max(time.Second, hint.Round(time.Second)))
	}
	fmt.Fprintln(stdout, "nothing is reserved by looking; to take it: hobb run --mem <size> --cpus <n> -- <command>")
	return 0
}
