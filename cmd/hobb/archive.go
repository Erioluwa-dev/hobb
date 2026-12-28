package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/archive"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/platform"
)

func worktreesCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("worktrees", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	size := fs.Bool("size", false, "measure what removing each would free")
	paths, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	all := []archive.Worktree{}
	freed := map[string]int64{}
	if *size {
		rep, err := app.Du(paths, warnTo(stderr))
		if err != nil && !errors.Is(err, app.ErrNoProjects) {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		for _, p := range rep.Projects {
			for _, w := range p.Worktrees {
				freed[w.Path] = w.Unique
			}
		}
	}
	for _, p := range disk.Resolve(paths, warnTo(stderr)) {
		ws, err := archive.Inspect(p.Root)
		if err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		for _, w := range ws {
			if b, ok := freed[w.Path]; ok {
				w.Freed = b
			}
			all = append(all, w)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(all)
	} else {
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "WORKTREE\tBRANCH\tLAST COMMIT\tFREES\tVERDICT")
		for _, w := range all {
			verdict, frees := "CAN GO", "-"
			if len(w.Blocks) > 0 {
				verdict = "keep: " + strings.Join(w.Blocks, "; ")
			}
			if w.Freed >= 0 {
				frees = disk.Human(w.Freed)
			}
			branch := w.Branch
			if branch == "" {
				branch = "(detached)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", w.Path, branch, activity.Age(time.Since(w.LastCommit)), frees, verdict)
		}
		err = tw.Flush()
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

func archiveCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "keep" {
		return archiveKeep(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	yes := fs.Bool("yes", false, "do it instead of only showing the plan")
	force := fs.Bool("force", false, "also stop a session whose status is unknown; never one with work running")
	discardIgnored := fs.Bool("discard-ignored", false, "delete non-rebuildable ignored files in a worktree")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 2 || pos[0] != "session" && pos[0] != "worktree" {
		fmt.Fprint(stderr, "archive takes `session <id|pid>` or `worktree <path>`\n")
		return 2
	}
	if pos[0] == "session" && *discardIgnored {
		fmt.Fprint(stderr, "--discard-ignored applies only to `archive worktree`\n")
		return 2
	}
	if pos[0] == "worktree" {
		err = archiveWorktree(pos[1], *yes, *discardIgnored, stdout)
	} else {
		err = archiveSession(pos[1], *yes, *force, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: not archived: %v\n", err)
		return 1
	}
	return 0
}

func archiveWorktree(path string, yes, discardIgnored bool, stdout io.Writer) error {
	w, err := archive.Find(path)
	if err != nil {
		return err
	}
	blocks := w.Blocks
	if discardIgnored {
		blocks = w.BlocksWithoutIgnored()
	}
	if len(blocks) > 0 {
		return errors.New(strings.Join(blocks, "; "))
	}
	var allowed []archive.Ignored
	if yes && discardIgnored {
		saved, ok, err := archive.TakeDiscardPlan(w.Path)
		if err != nil {
			return err
		}
		if !ok && len(w.Ignored) > 0 {
			return errors.New("run `hobb archive worktree <path> --discard-ignored` without --yes first to review what would be lost; a plan is good for one hour and one try")
		}
		allowed = saved
		if err := archive.CheckIgnoredDidNotGrow(w.Ignored, allowed); err != nil {
			return err
		}
	}
	if len(w.Ignored) == 0 {
		fmt.Fprintf(stdout, "worktree %s (branch %s): clean and unused\n", w.Path, w.Branch)
	} else {
		fmt.Fprintf(stdout, "worktree %s (branch %s): unused; would permanently lose %d ignored paths git does not keep:\n", w.Path, w.Branch, len(w.Ignored))
		for _, g := range w.Ignored {
			fmt.Fprintf(stdout, "  %s\n", g)
		}
	}
	if w.UncheckedOther > 0 {
		noun := "processes"
		if w.UncheckedOther == 1 {
			noun = "process"
		}
		fmt.Fprintf(stdout, "note: %d %s of other users could not be checked\n", w.UncheckedOther, noun)
	}
	if !yes {
		if discardIgnored && len(w.Ignored) > 0 {
			if err := archive.SaveDiscardPlan(w.Path, w.Ignored); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "nothing removed; add --yes to delete these ignored files, remove the folder and keep the branch")
		} else {
			fmt.Fprintln(stdout, "nothing removed; add --yes to remove the folder and keep the branch")
		}
		return nil
	}
	if discardIgnored && len(w.Ignored) > 0 {
		err = archive.RemoveDiscardingIgnored(path, allowed)
	} else {
		err = archive.Remove(path)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed; to get it back: git -C %s worktree add %s %s\n", w.Project, w.Path, w.Branch)
	return nil
}

func findSession(r activity.Report, ref string) (activity.Session, error) {
	var found []activity.Session
	for _, s := range r.Sessions {
		if strconv.Itoa(int(s.Pid)) == ref || s.ID == ref || len(ref) >= 8 && strings.HasPrefix(s.ID, ref) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		return activity.Session{}, fmt.Errorf("%d live sessions match %q", len(found), ref)
	}
	return found[0], nil
}

func archiveSession(ref string, yes, force bool, stdout, stderr io.Writer) error {
	// The table is read before the report, so its creation times belong to the
	// processes the report saw or to ones the Terminator will refuse.
	procs, err := platform.List()
	if err != nil {
		return err
	}
	r, err := activity.Take(0, 0, warnTo(stderr))
	if err != nil {
		return err
	}
	s, err := findSession(r, ref)
	if err != nil {
		return err
	}
	if kill.Protected(procs, int32(os.Getpid()))[s.Pid] {
		return errors.New("that is the session running this command")
	}
	if !s.Unused && !(force && s.Unsure) {
		return errors.New(s.Why)
	}
	for _, o := range r.Sessions {
		if o.Pid == s.Pid && o.ID != s.ID {
			return fmt.Errorf("process %d also runs session %s", s.Pid, o.ID)
		}
	}
	fmt.Fprintf(stdout, "%s session %s %q in %s: %s\n", s.Agent, s.ID, s.Name, s.Cwd, s.Why)
	if !yes {
		fmt.Fprintf(stdout, "nothing stopped; add --yes to stop it and free %d MB\n", s.Private>>20)
		return nil
	}
	res, err := autoarchive.Stop(s, s.Members(), createdTimes(procs), "archived: "+s.Why, platform.Terminator{}, time.Now())
	if res.LogErr != nil {
		fmt.Fprintf(stderr, "hobb: ERROR: the stop was NOT logged: %v\n", res.LogErr)
	}
	if err != nil {
		return err
	}
	if res.Resume != "" {
		fmt.Fprintf(stdout, "stopped; the conversation is kept: %s\n", res.Resume)
	} else {
		fmt.Fprintln(stdout, "stopped")
	}
	return nil
}

func createdTimes(procs []model.ProcInfo) map[int32]int64 {
	created := map[int32]int64{}
	for _, p := range procs {
		created[p.Pid] = p.Created
	}
	return created
}

// archiveKeep edits the list of sessions never archived unasked.
func archiveKeep(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archive keep", flag.ContinueOnError)
	fs.SetOutput(stderr)
	list := fs.Bool("list", false, "show what is kept")
	remove := fs.String("remove", "", "take a folder or session id off the list")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	n := len(pos)
	if *list {
		n++
	}
	if *remove != "" {
		n++
	}
	if n != 1 {
		fmt.Fprint(stderr, "archive keep takes one of `<folder|session id>`, `--list` or `--remove <x>`\n")
		return 2
	}
	switch {
	case *list:
		var kept []string
		if kept, err = autoarchive.Kept(); err == nil {
			for _, k := range kept {
				fmt.Fprintln(stdout, k)
			}
			if len(kept) == 0 {
				fmt.Fprintln(stdout, "nothing is kept; add one with `hobb archive keep <folder|session id>`")
			}
		}
	case *remove != "":
		var ok bool
		if ok, err = autoarchive.Unkeep(*remove); err == nil {
			if !ok {
				err = fmt.Errorf("%q is not on the list; see `hobb archive keep --list`", *remove)
			} else {
				fmt.Fprintf(stdout, "removed %s from the keep list\n", *remove)
			}
		}
	default:
		var e string
		if e, err = autoarchive.Keep(pos[0]); err == nil {
			fmt.Fprintf(stdout, "kept: %s will not be archived unasked\n", e)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

// autoArchivable is the rule for archiving s with nobody asked.
func autoArchivable(r activity.Report, s activity.Session, f autoarchive.Facts, now time.Time, after time.Duration) (bool, string) {
	return autoarchive.Archivable(r, s, f, now, after)
}

// autoArchive archives the sessions unused for after, for the watcher.
func autoArchive(after time.Duration) ([]autoarchive.Result, error) {
	return autoarchive.Run(autoarchive.Deps{Look: lookForArchive, Killer: platform.Terminator{}, Now: time.Now}, after)
}

// sources is where a look reads the machine from.
type sources struct {
	list      func() ([]model.ProcInfo, error)
	take      func(idle time.Duration, warn func(string)) (activity.Report, error)
	panes     func() ([]byte, error)
	hasTTY    func(int32) (bool, error)
	listening func(int32) ([]uint32, error)
}

var machine = sources{
	list: platform.List,
	take: func(idle time.Duration, warn func(string)) (activity.Report, error) {
		return activity.Take(0, idle, warn)
	},
	panes:     tmuxPanes,
	hasTTY:    autoarchive.HasTTY,
	listening: autoarchive.Listening,
}

func lookForArchive(idle time.Duration) (autoarchive.Look, error) { return machine.look(idle) }

// look reads the machine and every record the rules consult.
func (m sources) look(idle time.Duration) (autoarchive.Look, error) {
	var warnings []string
	warn := func(w string) { warnings = append(warnings, w) }
	// The table is read before the report, as in archiveSession.
	procs, err := m.list()
	if err != nil {
		return autoarchive.Look{}, err
	}
	self := int32(os.Getpid())
	parents := map[int32]int32{}
	for _, p := range procs {
		parents[p.Pid] = p.PPid
	}
	// A table without this process is not the whole table.
	if _, ok := parents[self]; !ok {
		return autoarchive.Look{}, errors.New("the process table was not read whole; try again")
	}
	r, err := m.take(idle, warn)
	if err != nil {
		return autoarchive.Look{}, err
	}
	f := autoarchive.Facts{
		Warnings:  warnings,
		Created:   createdTimes(procs),
		Parents:   parents,
		Listening: m.listening,
		Ancestors: kill.Protected(procs, self),
		Record:    autoarchive.ReadRecord,
		Attached: func(s activity.Session) (bool, error) {
			return autoarchive.Attached(s.Pid, s.Tmux, procs, m.panes, m.hasTTY)
		},
	}
	f.Keep, f.KeepErr = autoarchive.Kept()
	f.Claims, f.ClaimsErr = autoarchive.LoadClaims()
	f.Recorded, f.RecordedErr = autoarchive.LoadRecorded()
	return autoarchive.Look{Report: r, Facts: f}, nil
}

func tmuxPanes() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "tmux", "list-panes", "-a", "-F", "#{pane_pid} #{session_attached}").Output()
}
