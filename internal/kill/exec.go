package kill

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/render"
)

// ErrGone is what a Killer returns when no process has the pid.
var ErrGone = errors.New("process is gone")

// ReusedError means the pid now belongs to a different process than the one
// in the snapshot.
type ReusedError struct {
	// Created is the creation time of the process that holds the pid now.
	Created int64
}

func (e *ReusedError) Error() string {
	return "pid reused: now a process created at " + stamp(e.Created)
}

// Killer is the OS seam for execution.
type Killer interface {
	// Kill terminates pid only if it is still the process created at created
	// (ms since epoch), else returns ErrGone or a *ReusedError. The identity
	// check and the terminate must act on one process handle: checking by pid
	// and then killing by pid leaves a gap in which the pid can be recycled.
	Kill(pid int32, created int64) error
}

type Skip struct {
	Pid    int32  `json:"pid"`
	Reason string `json:"reason"`
}

type Result struct {
	Item    Item
	Killed  []model.Process
	Skipped []Skip
	// killedAt is a conservative upper bound on when each killed pid was
	// signalled, taken just before the kill call. Sweep spares any child whose
	// creation time is at or after this bound, so a pid recycled while the kill
	// call is in flight cannot have its new children mistaken for late children.
	// The cost is that a genuine child spawned in the same millisecond as the
	// cutoff is also spared.
	killedAt map[int32]int64
}

// Execute kills every killable item in plan order. A pid is killed only if
// its creation time still matches the snapshot, so a pid recycled since the
// snapshot is never hit.
func Execute(plan Plan, k Killer) []Result {
	return execute(plan, k, time.Now)
}

func execute(plan Plan, k Killer, now func() time.Time) []Result {
	var out []Result
	for _, it := range plan.Killable() {
		r := Result{Item: it, killedAt: map[int32]int64{}}
		for _, p := range it.Order {
			at := now().UnixMilli()
			if reason := killOne(k, p.ProcInfo); reason != "" {
				r.Skipped = append(r.Skipped, Skip{p.Pid, reason})
				continue
			}
			r.Killed = append(r.Killed, p)
			r.killedAt[p.Pid] = at
		}
		out = append(out, r)
	}
	return out
}

// killOne returns why p was not killed; "" when it was.
func killOne(k Killer, p model.ProcInfo) string {
	if p.Pid <= 0 {
		return "invalid pid in the snapshot, so identity is uncertain"
	}
	if p.Created <= 0 {
		return "creation time was unreadable in the snapshot, so pid reuse cannot be ruled out"
	}
	err := k.Kill(p.Pid, p.Created)
	var reused *ReusedError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrGone):
		return "already gone"
	case errors.As(err, &reused):
		return fmt.Sprintf("%v, snapshot had %s", err, stamp(p.Created))
	default:
		return "kill failed: " + err.Error()
	}
}

// sweepRounds bounds how often Sweep re-reads the process table; each round
// catches one more generation of late children.
const sweepRounds = 5

// Sweep kills processes that killed members spawned after the snapshot (a
// dev server restarting a worker, say), which the plan could not contain and
// which would otherwise survive their group. list re-reads the process table.
// A child counts only if it was created after since and before its parent
// was killed, so a child that predates the plan (and was left out of the
// group on purpose) and a child of a recycled parent pid are both spared.
//
// Each generation's cutoff is taken before signalling that process, not after
// the kill call returns. A pid can be recycled while the kill call is in
// flight, and the child then counts as a late child of the old process if the
// cutoff is taken after the call returns. Since process creation times have
// millisecond resolution, a child born in the same millisecond as the cutoff
// is ambiguous and is spared: that can leave a genuine late child alive, which
// is the conservative trade over killing a recycled pid's child.
func Sweep(results []Result, k Killer, list func() ([]model.ProcInfo, error), since time.Time) error {
	return sweep(results, k, list, since, time.Now)
}

func sweep(results []Result, k Killer, list func() ([]model.ProcInfo, error), since time.Time, now func() time.Time) error {
	type parent struct {
		result   int
		created  int64
		killedAt int64
	}
	parents := map[int32]parent{}
	cutoff := now().UnixMilli()
	for i, r := range results {
		for _, p := range r.Killed {
			at := r.killedAt[p.Pid]
			if at == 0 {
				at = cutoff
			}
			parents[p.Pid] = parent{i, p.Created, at}
		}
	}
	if len(parents) == 0 {
		return nil
	}
	tried := map[int32]bool{}
	for range sweepRounds {
		procs, err := list()
		if err != nil {
			return fmt.Errorf("re-read processes: %w", err)
		}
		found := false
		for _, p := range procs {
			par, ok := parents[p.PPid]
			if _, done := parents[p.Pid]; !ok || done || tried[p.Pid] {
				continue
			}
			r := &results[par.result]
			if p.Created <= 0 {
				tried[p.Pid] = true
				r.Skipped = append(r.Skipped, Skip{p.Pid, "spawned after the plan; " + killOne(k, p)})
				continue
			}
			// A child must be created after its parent and before that parent
			// died; otherwise it belongs to an earlier or recycled pid.
			if p.Created < since.UnixMilli() || p.Created < par.created || p.Created >= par.killedAt {
				continue
			}
			tried[p.Pid] = true
			found = true
			at := now().UnixMilli()
			reason := killOne(k, p)
			switch reason {
			case "":
				if r.killedAt == nil {
					r.killedAt = map[int32]int64{}
				}
				r.killedAt[p.Pid] = at
				r.Killed = append(r.Killed, model.Process{ProcInfo: p})
				parents[p.Pid] = parent{par.result, p.Created, at}
			case "already gone":
			default:
				r.Skipped = append(r.Skipped, Skip{p.Pid, "spawned after the plan; " + reason})
			}
		}
		if !found {
			return nil
		}
	}
	return nil
}

func stamp(ms int64) string { return time.UnixMilli(ms).Format(time.RFC3339) }

// Env is everything Run needs from the outside world.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Interactive is whether Stdin is a terminal a person can answer from.
	Interactive bool
	Killer      Killer
	LogPath     string
	// List re-reads the process table for Sweep; nil skips the sweep.
	List func() ([]model.ProcInfo, error)
	// SnapshotAt is a time just before the snapshot the groups came from.
	SnapshotAt time.Time
}

// Run plans, confirms, executes and logs a kill, returning the exit code.
func Run(groups []model.Group, opt Options, ctx Context, env Env) int {
	plan, err := MakePlan(groups, opt, ctx)
	if err != nil {
		fmt.Fprintf(env.Stdout, "%v\n", err)
		return 1
	}
	if err := WritePlan(env.Stdout, plan); err != nil {
		fmt.Fprintf(env.Stderr, "hobb: %v\n", err)
		return 1
	}
	if plan.Refused != "" {
		fmt.Fprintf(env.Stderr, "hobb: %s\n", plan.Refused)
		return 1
	}
	killable := plan.Killable()
	if len(killable) == 0 {
		fmt.Fprintln(env.Stdout, "every targeted group is blocked; nothing killed")
		return 1
	}
	if opt.DryRun {
		fmt.Fprintln(env.Stdout, "dry run: nothing killed")
		return 0
	}
	if !opt.Yes {
		if !env.Interactive {
			fmt.Fprintln(env.Stderr, "hobb: stdin is not a terminal, so there is no one to confirm; re-run with --yes or --dry-run")
			return 1
		}
		ok, err := confirm(env.Stdin, env.Stdout, killable)
		if err != nil {
			fmt.Fprintf(env.Stderr, "hobb: reading confirmation: %v\n", err)
			return 1
		}
		if !ok {
			fmt.Fprintln(env.Stdout, "aborted; nothing killed")
			return 1
		}
	}

	code := 0
	out := Carry(plan, env.Killer, env.List, env.SnapshotAt, env.LogPath, time.Now)
	if out.SweepErr != nil {
		fmt.Fprintf(env.Stderr, "hobb: could not check for processes spawned during the kill: %v\n", out.SweepErr)
		code = 1
	}
	logErrs := map[int]error{}
	for _, le := range out.LogErrs {
		logErrs[le.Result] = le.Err
	}
	for i, r := range out.Results {
		for _, p := range r.Killed {
			fmt.Fprintf(env.Stdout, "killed %d %s\n", p.Pid, p.Name)
		}
		for _, s := range r.Skipped {
			fmt.Fprintf(env.Stdout, "skipped %d: %s\n", s.Pid, s.Reason)
		}
		if err, ok := logErrs[i]; ok {
			fmt.Fprintf(env.Stderr, "hobb: ERROR: kill of group %d was NOT logged: %v\n", r.Item.Group.Root, err)
			code = 1
		}
	}
	fmt.Fprintf(env.Stdout, "killed %d processes, about %d MB private freed\n", out.KilledProcs, render.MB(out.Freed))
	if out.KilledProcs == 0 {
		return 1
	}
	return code
}

// LogError is a group that was killed but could not be logged.
type LogError struct {
	// Result indexes Outcome.Results.
	Result int
	Err    error
}

// Outcome is what Carry did.
type Outcome struct {
	Results     []Result
	SweepErr    error
	LogErrs     []LogError
	KilledProcs int
	Freed       uint64
}

// Carry executes an already confirmed plan, sweeps late children and logs
// every group that lost a process. It is the one kill path shared by the CLI
// and the MCP server, so both log the same way.
func Carry(plan Plan, k Killer, list func() ([]model.ProcInfo, error), since time.Time, logPath string, now func() time.Time) Outcome {
	var out Outcome
	out.Results = execute(plan, k, now)
	if list != nil {
		out.SweepErr = sweep(out.Results, k, list, since, now)
	}
	for i, r := range out.Results {
		for _, p := range r.Killed {
			out.Freed += p.PrivateBytes
		}
		out.KilledProcs += len(r.Killed)
		if len(r.Killed) == 0 {
			continue
		}
		// The kill already happened; a log failure must be loud but cannot
		// undo it.
		if err := AppendLog(logPath, NewEntry(r, now())); err != nil {
			out.LogErrs = append(out.LogErrs, LogError{Result: i, Err: err})
		}
	}
	return out
}

func confirm(in io.Reader, out io.Writer, killable []Item) (bool, error) {
	procs := 0
	for _, it := range killable {
		procs += len(it.Order)
	}
	fmt.Fprintf(out, "Kill %d groups (%d processes)? [y/N] ", len(killable), procs)
	line, err := bufio.NewReader(in).ReadString('\n')
	// EOF with no answer is a "no", not a failure.
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// WritePlan prints every item with what a person needs to judge it, age
// first since age is the main evidence an orphan is really left over.
func WritePlan(w io.Writer, plan Plan) error {
	var groups, procs int
	var bytes uint64
	blockedN := 0
	for i, it := range plan.Items {
		g := it.Group
		age := "unknown"
		if it.AgeKnown {
			age = render.Age(it.Age) + " (started " + g.StartedAt.Format(time.RFC3339) + ")"
		}
		head := fmt.Sprintf("[%d] %s  AGE %s", i+1, g.State, age)
		if it.Blocked != "" {
			head = fmt.Sprintf("[%d] BLOCKED (%s): %s  AGE %s", i+1, it.Blocked, g.State, age)
			blockedN++
		} else {
			groups++
			procs += len(it.Order)
			bytes += g.PrivateBytes
		}
		if _, err := fmt.Fprintln(w, head); err != nil {
			return err
		}
		if it.AgeKnown && it.Age < MinUnattendedAge && g.State == model.Orphaned {
			fmt.Fprintf(w, "    WARNING: younger than %s; a background launch looks orphaned while its agent still uses it\n", render.Age(MinUnattendedAge))
		}
		switch {
		case it.Blocked != "" || g.State != model.Detached:
		case g.SessionEnv:
			fmt.Fprintln(w, "    WARNING: detached; its environment names a live session that may be using it")
		case g.Session != "" && g.SessionProven:
			fmt.Fprintln(w, "    WARNING: detached; the agent session that launched it is still live and may be using it")
		case g.Session != "":
			fmt.Fprintln(w, "    WARNING: detached; this group was inferred from its worktree and may still be in use")
		default:
			fmt.Fprintln(w, "    WARNING: detached; a live process has its cwd in this worktree, so someone may still be using it")
		}
		if c := g.Claim; c != nil {
			switch c.Verdict {
			case model.Keep:
				fmt.Fprintf(w, "    CLAIMED:  %s", model.ClaimText(*c))
				if c.Note != "" {
					fmt.Fprintf(w, " (%s)", c.Note)
				}
				fmt.Fprintln(w, "; still in use")
			case model.Release:
				fmt.Fprintf(w, "    released: by %s at %s\n", c.By, c.At.Local().Format("2006-01-02 15:04"))
			}
			if c.Inquiry != "" {
				fmt.Fprintf(w, "    inquiry:  %s is open and unanswered (hobb ask --wait)\n", c.Inquiry)
			}
		}
		for _, r := range g.Reasons {
			fmt.Fprintf(w, "    reason:   %s\n", r)
		}
		owner := "unattributed"
		if g.Owner != nil {
			owner = g.Owner.Worktree + " @ " + g.Owner.Branch + " (via " + g.OwnerVia + ")"
		}
		fmt.Fprintf(w, "    owner:    %s\n", owner)
		fmt.Fprintf(w, "    agent:    %s\n", cmp.Or(g.Agent, "-"))
		fmt.Fprintf(w, "    private:  %d MB\n", render.MB(g.PrivateBytes))
		fmt.Fprintf(w, "    ports:    %s\n", portList(g.Ports))
		fmt.Fprintf(w, "    command:  %s\n", strings.Join(strings.Fields(g.Command), " "))
		pids := make([]string, len(it.Order))
		for j, p := range it.Order {
			pids[j] = strconv.Itoa(int(p.Pid)) + " " + p.Name
		}
		fmt.Fprintf(w, "    pids:     %s (kill order, root %d last)\n", strings.Join(pids, ", "), g.Root)
	}
	if plan.Refused != "" {
		_, err := fmt.Fprintf(w, "\ntotal: %d groups matched (%d blocked); nothing will be killed, see the refusal below\n",
			len(plan.Items), blockedN)
		return err
	}
	_, err := fmt.Fprintf(w, "\ntotal: %d groups to kill (%d processes, %d MB private); %d blocked\n",
		groups, procs, render.MB(bytes), blockedN)
	return err
}

func portList(ps []uint32) string {
	if len(ps) == 0 {
		return "-"
	}
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = strconv.FormatUint(uint64(p), 10)
	}
	return strings.Join(parts, ",")
}
