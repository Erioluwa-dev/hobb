package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/platform"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// parseMixed lets flags follow positionals (`ask 1234 --wait 1m`); stdlib
// flag stops at the first positional and would ignore the rest silently.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
}

func inquiryPath(stderr io.Writer) (string, bool) {
	path, err := inquiry.Path()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return "", false
	}
	return path, true
}

func writeJSON(stdout, stderr io.Writer, v any) int {
	enc := json.NewEncoder(stdout)
	// Command lines are full of => and <, which must stay readable.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

// exitTimeout is ask --wait's exit code when nobody answered in time.
const exitTimeout = 3

func askCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("from", "", "who is asking (default: your agent session, else your user name)")
	note := fs.String("note", "", "what you intend to do with the process")
	wait := fs.Duration("wait", 0, "wait this long for an answer (exit 0 answered, 3 timed out)")
	asJSON := fs.Bool("json", false, "emit JSON")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 || *wait < 0 {
		fmt.Fprintf(stderr, "ask takes exactly one <pid|:port> and a non-negative --wait\n%s", usage)
		return 2
	}
	path, ok := inquiryPath(stderr)
	if !ok {
		return 1
	}
	sessions := loadSessions(stderr)
	res, snap, err := buildWith(sessions, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	g, err := app.ResolveGroup(res.Groups, pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	me, mySession := app.WhoAmI(snap, sessions)
	if *from != "" {
		me = *from
		// --from naming a session is how an agent without hooks keeps its
		// own question out of its own context.
		if s, err := session.Find(sessions, *from); err == nil {
			mySession = s.ID
		}
	}
	now := time.Now()
	q, created, err := inquiry.Open(path, inquiry.Request{Group: g, From: me, FromSession: mySession, Note: *note}, now)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	out := app.AskResult{Asked: inquiry.NewAsked(q, created, now)}
	if !*asJSON {
		writeAsked(stdout, out.Asked, now)
	}
	if *wait == 0 {
		if *asJSON {
			return writeJSON(stdout, stderr, out)
		}
		return 0
	}
	if !*asJSON {
		fmt.Fprintf(stdout, "\nwaiting up to %s for an answer...\n", *wait)
	}
	answered, err := inquiry.Wait(path, q.ID, *wait, inquiry.Clock{Now: time.Now, Sleep: time.Sleep})
	code := 0
	switch {
	case errors.Is(err, inquiry.ErrTimeout):
		out.TimedOut = true
		code = exitTimeout
	case err != nil:
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	default:
		out.Answer = answered.Answer
	}
	if *asJSON {
		if c := writeJSON(stdout, stderr, out); c != 0 {
			return c
		}
		return code
	}
	if out.TimedOut {
		fmt.Fprintf(stdout, "no answer to %s within %s; a timeout is not consent, so leave the process alone or ask again\n", q.ID, *wait)
		return code
	}
	fmt.Fprintf(stdout, "answered: %s\n", verdictText(*out.Answer))
	return 0
}

func writeAsked(w io.Writer, a inquiry.Asked, now time.Time) {
	q := a.Inquiry
	if a.Created {
		fmt.Fprintf(w, "inquiry %s opened on group %d\n", q.ID, q.Root)
	} else {
		fmt.Fprintf(w, "inquiry %s is already open on group %d (asked %s ago by %s)\n", q.ID, q.Root, ageSince(now, q.Asked), q.From)
	}
	wt := "unattributed (no worktree to reach)"
	if q.Worktree != "" {
		wt = q.Worktree + " @ " + q.Branch
	}
	if q.Session != "" {
		fmt.Fprintf(w, "ask:     %s session %s, in %s\n", agentOr(q.Agent), model.ShortID(q.Session), wt)
	} else {
		fmt.Fprintf(w, "ask:     whoever works in %s (agent %s; no session recorded the launch)\n", wt, agentOr(q.Agent))
	}
	fmt.Fprintf(w, "\nmessage to send:\n\n%s\n", indent(a.Message))
	fmt.Fprintf(w, "deliver it:\n  - %s\n  - %s\n  - %s\n", a.Deliver.Deck, a.Deliver.Dami, a.Deliver.Hooks)
}

func agentOr(a string) string {
	if a == "" {
		return "unknown"
	}
	return a
}

func ageSince(now, t time.Time) string {
	return (now.Sub(t)).Round(time.Second).String()
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "    " + l
	}
	return strings.Join(lines, "\n") + "\n"
}

func verdictText(v inquiry.Verdict) string {
	s := model.ClaimText(model.Claim{Verdict: v.Verdict, By: v.By, Until: v.Until})
	if v.Note != "" {
		s += " (" + v.Note + ")"
	}
	return s
}

func inboxCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	fs.SetOutput(stderr)
	worktree := fs.String("worktree", "", "inquiries addressed to this worktree (default: the cwd's)")
	sessionID := fs.String("session", "", "inquiries addressed to this agent session (id or prefix)")
	all := fs.Bool("all", false, "every open inquiry, whoever it is addressed to")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "inbox takes no arguments\n%s", usage)
		return 2
	}
	path, ok := inquiryPath(stderr)
	if !ok {
		return 1
	}
	f, err := app.InboxFilter(gitinfo.New(), *worktree, *sessionID, *all, os.Getwd)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	st, warnings, err := inquiry.Load(path)
	for _, w := range warnings {
		fmt.Fprintf(stderr, "warning: inquiries: %s\n", w)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	snap, err := platform.Take()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	qs := app.Inbox(st, f, *sessionID != "", snap, loadSessions(stderr))
	if *asJSON {
		return writeJSON(stdout, stderr, qs)
	}
	if len(qs) == 0 {
		fmt.Fprintln(stdout, "no open inquiries for you")
		return 0
	}
	fmt.Fprint(stdout, inquiry.InboxText(qs, time.Now()))
	return 0
}

func answerCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("answer", flag.ContinueOnError)
	fs.SetOutput(stderr)
	by := fs.String("by", "", "who is answering (default: your agent session, else your user name)")
	keepFor := fs.Duration("for", 0, "how long a keep lasts (default 4h)")
	note := fs.String("note", "", "why")
	asJSON := fs.Bool("json", false, "emit JSON")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 2 || (pos[1] != string(model.Keep) && pos[1] != string(model.Release)) || *keepFor < 0 {
		fmt.Fprintf(stderr, "answer takes <id> keep|release and a non-negative --for\n%s", usage)
		return 2
	}
	path, ok := inquiryPath(stderr)
	if !ok {
		return 1
	}
	// The session is detected even when --by names someone, because it is
	// what stops an agent answering its own question.
	snap, err := platform.Take()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	who, mySession := app.WhoAmI(snap, loadSessions(stderr))
	if *by != "" {
		who = *by
	}
	q, err := inquiry.Reply(path, pos[0], model.Verdict(pos[1]), who, mySession, *keepFor, *note, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	if *asJSON {
		return writeJSON(stdout, stderr, q)
	}
	fmt.Fprintf(stdout, "inquiry %s (group %d): %s\n", q.ID, q.Root, verdictText(*q.Answer))
	return 0
}

// claimCmd is `claim` (an unasked keep) and `release` (an unasked release).
func claimCmd(args []string, v model.Verdict, stdout, stderr io.Writer) int {
	name := "claim"
	if v == model.Release {
		name = "release"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	by := fs.String("by", "", "who (default: your agent session, else your user name)")
	note := fs.String("note", "", "why")
	keepFor := new(time.Duration)
	if v == model.Keep {
		keepFor = fs.Duration("for", 0, "how long the claim lasts (default 4h)")
	}
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 || *keepFor < 0 {
		fmt.Fprintf(stderr, "%s takes exactly one <pid|:port>\n%s", name, usage)
		return 2
	}
	path, ok := inquiryPath(stderr)
	if !ok {
		return 1
	}
	sessions := loadSessions(stderr)
	res, snap, err := buildWith(sessions, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	g, err := app.ResolveGroup(res.Groups, pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	who, mySession := app.WhoAmI(snap, sessions)
	if *by != "" {
		who = *by
	}
	got, err := inquiry.Put(path, g, v, who, mySession, *keepFor, *note, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "group %d (%s): %s\n", g.Root, strings.Join(strings.Fields(g.Command), " "), verdictText(got))
	return 0
}
