package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

func killCmd(args []string, stdin io.Reader, interactive bool, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("kill", flag.ContinueOnError)
	fset.SetOutput(stderr)
	orphaned := fset.Bool("orphaned", false, "every orphaned group")
	stale := fset.Bool("stale", false, "every stale group")
	dryRun := fset.Bool("dry-run", false, "print the plan, kill nothing")
	yes := fset.Bool("yes", false, "skip the confirmation prompt")
	sessionID := fset.String("session", "", "every group the agent session with this id (or unique prefix) launched")
	olderThan := fset.Duration("older-than", 0, "only groups older than this (Go duration, e.g. 30m)")

	// stdlib flag stops at the first positional, so `kill 1234 --dry-run`
	// would silently ignore --dry-run; parse the remainder after each one.
	var pos []string
	rest := args
	for {
		if err := fset.Parse(rest); err != nil {
			return 2
		}
		if fset.NArg() == 0 {
			break
		}
		pos = append(pos, fset.Arg(0))
		rest = fset.Args()[1:]
	}

	targets := len(pos)
	if *orphaned {
		targets++
	}
	if *stale {
		targets++
	}
	if *sessionID != "" {
		targets++
	}
	if targets != 1 || len(pos) > 1 {
		fmt.Fprintf(stderr, "kill takes exactly one of <pid>, :<port>, --orphaned, --stale, --session <id>\n%s", usage)
		return 2
	}
	if *olderThan < 0 {
		fmt.Fprintln(stderr, "--older-than must not be negative")
		return 2
	}
	opt := kill.Options{OlderThan: *olderThan, Yes: *yes, DryRun: *dryRun}
	if *sessionID != "" {
		return killSession(*sessionID, opt, stdin, interactive, stdout, stderr)
	}
	switch {
	case *orphaned:
		opt.Target = kill.AllOrphaned
	case *stale:
		opt.Target = kill.AllStale
	case strings.HasPrefix(pos[0], ":"):
		n, err := strconv.ParseUint(pos[0][1:], 10, 16)
		if err != nil || n == 0 {
			fmt.Fprintf(stderr, "invalid port %q\n", pos[0])
			return 2
		}
		opt.Target, opt.Port = kill.ByPort, uint32(n)
	default:
		n, err := strconv.ParseInt(pos[0], 10, 32)
		if err != nil || n <= 0 {
			fmt.Fprintf(stderr, "invalid pid %q (use :<port> for a port)\n", pos[0])
			return 2
		}
		opt.Target, opt.Pid = kill.ByPid, int32(n)
	}

	logPath, err := kill.LogPath()
	if err != nil && !opt.DryRun {
		fmt.Fprintf(stderr, "hobb: %v; refusing to kill without a log\n", err)
		return 1
	}
	cwdWorktree, err := app.OwnWorktree(gitinfo.New(), os.Getwd)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: cannot tell which worktree hobb runs in, so cannot protect it: %v\n", err)
		return 1
	}

	snapshotAt := time.Now()
	sessions := loadSessions(stderr)
	res, snap, err := buildWith(sessions, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	ctx := app.KillContext(snap, sessions, cwdWorktree, time.Now())
	return kill.Run(res.Groups, opt, ctx, kill.Env{
		Stdin:       stdin,
		Stdout:      stdout,
		Stderr:      stderr,
		Interactive: interactive,
		Killer:      platform.Terminator{},
		LogPath:     logPath,
		List:        platform.List,
		SnapshotAt:  snapshotAt,
	})
}

func logCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "log takes no arguments\n%s", usage)
		return 2
	}
	path, err := kill.LogPath()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	entries, bad, err := kill.ReadLog(path)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stdout, "no kills logged yet (%s)\n", path)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: read %s: %v\n", path, err)
		return 1
	}
	for _, b := range bad {
		fmt.Fprintf(stderr, "warning: %s: unreadable entry, %s\n", path, b)
	}
	if err := kill.WriteLog(stdout, entries); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\n%d kills logged in %s\n", len(entries), path)
	return 0
}
