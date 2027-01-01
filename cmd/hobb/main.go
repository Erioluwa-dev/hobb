// Command hobb shows which project, worktree and agent owns every dev
// process on the machine.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/platform"
	"github.com/Erioluwa-dev/hobb/internal/render"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

const usage = `usage:
  hobb top [--interval 2s] [--once] [--no-color]
                                  show the live machine dashboard
  hobb ps [--all] [--json]   list dev process groups
  hobb port <n> [--json]     show the group listening on port n
  hobb kill <pid|:port> | --orphaned | --stale | --session <id>
                 [--dry-run] [--yes] [--older-than <duration>]
                                  kill whole groups after showing the plan
  hobb agents [--json] [--idle <duration>] [--sample <duration>]
                                  every live agent session, what it is running, and which are unused
  hobb watch [--alerts] [--history] [--act [--dry-run] [--archive-after <duration>]]
                 [--interval <duration>]
                                  one JSON line per session change and machine alert, until stopped;
                                  --act, without asking (Linux): yields a job hogging the CPU and undoes it,
                                  tells sessions of memory kills, and archives sessions unused for 12h
                                  (--archive-after, 0 is off; claude --resume brings one back); deletes nothing
  hobb actions [--days <n>] [--json]
                                  what hobb did by itself, newest last
  hobb history [--days <n>] [--json]
                                  where CPU, memory and disk went, from what watch --history kept
  hobb health [--json]       disk, memory, pressure and failed services right now
  hobb doctor [--json]       read-only platform and install checks: OS/arch, WSL, git, systemd
                                  and cgroup v2 cpu/memory controllers; never launches jobs
  hobb advise [--json]       is the machine short of anything, whose job is behind it, what to do,
                                  and is there room to start more work
  hobb budget [--json]       how much CPU and memory you may use now, who holds what, and who waits
  hobb estimate [--json] [--cache unknown|cold|warm] -- <command>
                                  predict the command's memory from recorded runs; only reads, never runs
                                  the command or writes, and explains when history is not enough
  hobb fleet snapshot --host <name> [--gpu] [--disk]
                                  one JSON snapshot of this host's free capacity
  hobb fleet choose --mem <size> --cpus <n> [--gpu-mem <size>] [--json]
                                  pick a host from newline JSON snapshots on stdin;
                                  exit 75 means no host fits
  hobb run [--mem <size> | --auto --cache cold|warm] [--max <size>] [--cpus <n>] [--for <duration>] [--wait <duration>] [--require-limits] [--learn] -- <command>
                                  wait for a turn, then run the command with that much kept for it;
                                  exit 75 means no room within --wait (90s) and it was not started;
                                  --require-limits refuses to run if limits cannot be set or verified (exit 69);
                                  --learn records the run's measured peak and CPU time for hobb estimate;
                                  --auto uses the learned reserve as --mem and always requires --max, --cpus, a known --cache and strict limits;
                                  exit 78 means --auto could not pick a reservation and it was not started
  hobb connect [--remove] [--yes]
                                  teach Codex, Command Code, Mistral Vibe and other agents to use hobb
  hobb admit --json --pid <n> --id <text> | --release <lease>
                                  may one more agent start now? A few starts at a time, for programs
  hobb limit <job pid> [--weight <1-100>] [--quota <percent>] [--yes]
  hobb limit --list | --undo <id> [--yes]
                                  make a job yield CPU to everything else, or take the limit off again
  hobb enter --session <id> [--wait <duration>] [--background] [--gate]
                                  put the calling shell into a capped scope before a heavy command;
                                  exit 75 means too little memory and the command was not started
  hobb worktrees [path...] [--size] [--json]
                                  git worktrees, who uses them, and which can go
  hobb archive session <id|pid> [--force] [--yes]
  hobb archive worktree <path> [--discard-ignored] [--yes]
                                  stop an unused session (it stays resumable) or remove an unused
                                  worktree (its branch stays); shows the plan unless --yes is given
  hobb archive keep <cwd|session id> | --list | --remove <x>
                                  never archive this folder or session by itself
  hobb sessions [--all] [--json]     agent sessions and the groups they launched
  hobb ask <pid|:port> [--from <name>] [--note <text>] [--wait <duration>] [--json]
                                  open an inquiry: who to ask before killing, and the message to send;
                                  --wait exits 0 when answered, 3 on timeout (a timeout is not consent)
  hobb inbox [--worktree <path>] [--session <id>] [--all] [--json]
                                  open inquiries addressed to you (default: this worktree)
  hobb answer <id> keep|release [--by <name>] [--for <duration>] [--note <text>] [--json]
                                  answer an inquiry; a keep lasts 4h unless --for says otherwise
  hobb claim <pid|:port> [--by <name>] [--for <duration>] [--note <text>]
                                  keep a group nobody asked about (blocks bulk kills while it lasts)
  hobb release <pid|:port> [--by <name>] [--note <text>]
                                  say you are done with a group, so kill may take it
  hobb hook                  handle one Claude Code hook event on stdin
  hobb hooks print           print the Claude Code settings.json hooks snippet
  hobb log                   print the kill log, newest last
  hobb du [path...] [--json] disk per project and worktree, hardlinks counted once
  hobb reclaim [--json] [--min <size>] [path...]
                                  what could be deleted to get disk back, biggest first; deletes nothing
  hobb mcp                   serve these commands as MCP tools on stdio (kill takes kill_plan then kill_confirm)
  hobb mcp print             print the MCP client config snippet for this binary
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "top":
		return topCmd(args[1:], stdout, stderr)
	case "ps":
		return ps(args[1:], stdout, stderr)
	case "port":
		return port(args[1:], stdout, stderr)
	case "kill":
		return killCmd(args[1:], os.Stdin, platform.StdinIsTerminal(), stdout, stderr)
	case "log":
		return logCmd(args[1:], stdout, stderr)
	case "du":
		return duCmd(args[1:], stdout, stderr)
	case "reclaim":
		return reclaimCmd(args[1:], stdout, stderr)
	case "watch":
		return watchCmd(args[1:], stdout, stderr)
	case "actions":
		return actionsCmd(args[1:], stdout, stderr)
	case "history":
		return historyCmd(args[1:], stdout, stderr)
	case "advise":
		return adviseCmd(args[1:], stdout, stderr)
	case "run":
		return runJobCmd(args[1:], stdout, stderr)
	case "connect":
		return connectCmd(args[1:], stdout, stderr)
	case "budget":
		return budgetCmd(args[1:], stdout, stderr)
	case "estimate":
		return estimateCmd(args[1:], stdout, stderr)
	case "fleet":
		return fleetCmd(args[1:], os.Stdin, stdout, stderr)
	case "admit":
		return admitCmd(args[1:], stdout, stderr)
	case "limit":
		return limitCmd(args[1:], stdout, stderr)
	case "enter":
		return enterCmd(args[1:], stderr)
	case "health":
		return healthCmd(args[1:], stdout, stderr)
	case "doctor":
		return doctorCmd(args[1:], stdout, stderr)
	case "worktrees":
		return worktreesCmd(args[1:], stdout, stderr)
	case "archive":
		return archiveCmd(args[1:], stdout, stderr)
	case "agents":
		return agentsCmd(args[1:], stdout, stderr)
	case "sessions":
		return sessionsCmd(args[1:], stdout, stderr)
	case "hook":
		return hookCmd(args[1:], os.Stdin, stdout, stderr)
	case "ask":
		return askCmd(args[1:], stdout, stderr)
	case "inbox":
		return inboxCmd(args[1:], stdout, stderr)
	case "answer":
		return answerCmd(args[1:], stdout, stderr)
	case "claim":
		return claimCmd(args[1:], model.Keep, stdout, stderr)
	case "release":
		return claimCmd(args[1:], model.Release, stdout, stderr)
	case "mcp":
		return mcpCmd(args[1:], os.Stdin, stdout, stderr)
	case "hooks":
		return hooksCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usage)
		return 2
	}
}

func build(stderr io.Writer) (engine.Result, *platform.Snapshot, error) {
	return buildWith(loadSessions(stderr), stderr)
}

func warnTo(stderr io.Writer) func(string) {
	return func(w string) { fmt.Fprintf(stderr, "warning: %s\n", w) }
}

func loadSessions(stderr io.Writer) []session.Session {
	return app.LoadSessions(warnTo(stderr))
}

func buildWith(sessions []session.Session, stderr io.Writer) (engine.Result, *platform.Snapshot, error) {
	return buildFiltered(sessions, stderr, nil)
}

func buildFiltered(sessions []session.Session, stderr io.Writer, port *uint32) (engine.Result, *platform.Snapshot, error) {
	snap, err := platform.Take()
	if err != nil {
		return engine.Result{}, nil, err
	}
	if snap.PortErr != nil {
		fmt.Fprintf(stderr, "warning: ports unavailable: %v\n", snap.PortErr)
	}
	if port != nil {
		return app.BuildForPort(snap, gitinfo.New(), sessions, time.Now(), warnTo(stderr), *port), snap, nil
	}
	return app.Build(snap, gitinfo.New(), sessions, time.Now(), warnTo(stderr)), snap, nil
}

func ps(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ps", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "include active groups that hold no port")
	asJSON := fs.Bool("json", false, "emit JSON groups with their member processes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "ps takes no arguments\n%s", usage)
		return 2
	}
	start := time.Now()
	res, _, err := build(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	shown := engine.Visible(res.Groups, *all)
	if *asJSON {
		if err := render.JSON(stdout, shown); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		return 0
	}
	if err := render.Table(stdout, shown, time.Now()); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	hidden := len(res.Groups) - len(shown)
	fmt.Fprintf(stdout, "\n%d groups shown", len(shown))
	if hidden > 0 {
		fmt.Fprintf(stdout, ", %d active portless hidden (--all)", hidden)
	}
	fmt.Fprintf(stdout, ", %s\n", time.Since(start).Round(time.Millisecond))
	return 0
}

func port(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("port", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "port takes exactly one port number\n%s", usage)
		return 2
	}
	n, err := strconv.ParseUint(pos[0], 10, 16)
	if err != nil || n == 0 {
		fmt.Fprintf(stderr, "invalid port %q\n", pos[0])
		return 2
	}
	portNumber := uint32(n)
	res, snap, err := buildFiltered(loadSessions(stderr), stderr, &portNumber)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	g, found, msg := app.PortHolder(res.Groups, snap, uint32(n))
	if !found {
		fmt.Fprintln(stdout, msg)
		return 1
	}
	if *asJSON {
		return writeJSON(stdout, stderr, g)
	}
	if err := render.Detail(stdout, g, time.Now()); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}
