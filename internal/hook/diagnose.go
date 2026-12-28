// What the agent is told after a command: why it failed, when hobb knows,
// and the notes waiting for the session. Nothing of the output is kept.
package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/notice"
	"github.com/Erioluwa-dev/hobb/internal/oom"
	"github.com/Erioluwa-dev/hobb/internal/scope"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

const (
	// outputTail is how much of a command's output is looked at: the reason it
	// failed is at the end.
	outputTail = 16 << 10
	// killSlack is how long after the hook runs a kill may be stamped and
	// still count as the command's.
	killSlack = 2 * time.Second
	// notStarted is what enter prints when it refuses a command.
	notStarted = "hobb: NOT started"
)

var (
	// "Port 5173 is in use, trying another one" is no failure, so "already"
	// is required.
	portTaken = regexp.MustCompile(`(?i)EADDRINUSE|address already in use|port(?: \d+)? is already (?:in use|allocated)`)
	// A number counts as a port only after "port" or a host, never a bare
	// one such as an errno or a line number.
	portInMessage = regexp.MustCompile(`(?i)(?:\bport\s+|(?:\d+\.\d+\.\d+\.\d+|localhost|\]|::|\*|\s):)(\d{1,5})\b`)
	portInCommand = regexp.MustCompile(`(?:--port[= ]|(?:^|\s)-p[= ]?|\bPORT=|\bhttp\.server\s+|(?:localhost|\d+\.\d+\.\d+\.\d+|\s):)(\d{2,5})\b`)
	// quoted is a line of a file somebody looked at: grep's "file.go:86:", or text
	// with its escapes still in it. A program that fails prints neither.
	quoted   = regexp.MustCompile(`^\s*[\w./@+-]*\w\.[A-Za-z]\w*[:-]\d+[:-]|\\[nt"]`)
	killHint = regexp.MustCompile(`\bKilled\b|(?i:exit (?:code|status):? 137)\b`)
)

// after tells the agent what it should know now that a Bash call has ended.
func after(in Input, d Deps) error {
	if d.Out == nil {
		return nil
	}
	text, problem := diagnose(in, d)
	if n := notes(in, d); n != "" {
		text = strings.TrimPrefix(text+"\n"+n, "\n")
	}
	if text == "" {
		return problem
	}
	out, err := encode(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": in.Event, "additionalContext": text,
	}})
	if err != nil {
		return errors.Join(problem, err)
	}
	// Built whole and written once: half an object must never reach the agent.
	if _, err := d.Out.Write(out); err != nil {
		return errors.Join(problem, fmt.Errorf("telling the agent about the call: %w", err))
	}
	return problem
}

// deliver prints the waiting notes as plain text, for a prompt.
func deliver(in Input, d Deps) error {
	if d.Out == nil {
		return nil
	}
	if n := notes(in, d); n != "" {
		if _, err := io.WriteString(d.Out, n+"\n"); err != nil {
			return fmt.Errorf("printing the notes: %w", err)
		}
	}
	return nil
}

func notes(in Input, d Deps) string {
	if d.NoticePath == "" {
		return ""
	}
	return notice.Text(notice.Take(d.NoticePath, in.SessionID, d.Now()))
}

// diagnose says why the call failed, "" when hobb cannot tell. The
// expensive looks happen only when the output gives a reason to.
func diagnose(in Input, d Deps) (string, error) {
	failed := in.Event == "PostToolUseFailure"
	output := tail(in.Error)
	if !failed {
		var r struct {
			Stdout string `json:"stdout"`
			Stderr string `json:"stderr"`
		}
		// Another shape of response is nothing to explain, not a problem.
		if json.Unmarshal(in.ToolResponse, &r) != nil {
			return "", nil
		}
		output = tail(r.Stdout + "\n" + r.Stderr)
	}
	var lines []string
	var problems []error
	if port, ok := takenPort(output, in.ToolInput, failed); ok {
		s, err := holder(in, d, port)
		lines, problems = append(lines, s), append(problems, err)
	}
	if d.Kills != nil && (failed || hintsAtKill(output)) && !strings.Contains(output, notStarted) {
		s, err := killed(in, d)
		lines, problems = append(lines, s), append(problems, err)
	}
	lines = slices.DeleteFunc(lines, func(s string) bool { return s == "" })
	return strings.Join(lines, "\n"), errors.Join(problems...)
}

// hintsAtKill looks for the plain words first: the pattern is slow, and nearly
// every output has neither.
func hintsAtKill(output string) bool {
	return (strings.Contains(output, "Killed") || strings.Contains(output, "137")) && killHint.MatchString(output)
}

func tail(s string) string { return s[max(len(s)-outputTail, 0):] }

// takenPort finds the port a command could not have. It must stand on the
// message's line; only a failed call's command may supply it instead, as a
// call that ended well may merely have printed the words.
func takenPort(output string, input json.RawMessage, failed bool) (uint32, bool) {
	// Almost every output ends here, without the cost of the pattern.
	low := strings.ToLower(output)
	if !strings.Contains(low, "eaddrinuse") && !strings.Contains(low, "already") {
		return 0, false
	}
	found := false
	for line := range strings.SplitSeq(output, "\n") {
		if !portTaken.MatchString(line) || quoted.MatchString(line) {
			continue
		}
		found = true
		if p, ok := lastPort(portInMessage, line); ok {
			return p, true
		}
	}
	if !found || !failed {
		return 0, false
	}
	var call struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &call) != nil {
		return 0, false
	}
	command := call.Command
	// A rewritten command starts with hobb's own line.
	if first, rest, ok := strings.Cut(command, "\n"); ok && strings.Contains(first, " enter --session ") {
		command = rest
	}
	return lastPort(portInCommand, command)
}

func lastPort(re *regexp.Regexp, s string) (uint32, bool) {
	all := re.FindAllStringSubmatch(s, -1)
	for i := len(all) - 1; i >= 0; i-- {
		if n, err := strconv.ParseUint(all[i][1], 10, 16); err == nil && n > 0 {
			return uint32(n), true
		}
	}
	return 0, false
}

// holder says who has the port and what to do about it.
func holder(in Input, d Deps, port uint32) (string, error) {
	sessions, bad, err := session.Load(d.Path)
	warnAll(d, bad)
	if err != nil {
		return "", err
	}
	snap, err := d.Snapshot()
	if err != nil {
		return "", fmt.Errorf("process snapshot: %w", err)
	}
	res := engine.Build(snap, d.Git, session.NewIndex(sessions))
	warnAll(d, res.Warnings)
	var pid int32
	for p, ports := range snap.Ports() {
		if slices.Contains(ports, port) && (pid == 0 || p < pid) {
			pid = p
		}
	}
	g, dev, _ := app.PortHolder(res.Groups, snap, port)
	if pid == 0 && !dev {
		return fmt.Sprintf("hobb: Port %d was taken, but nothing is listening on it now; run the command again.", port), nil
	}
	if pid == 0 {
		pid = g.Root
	}
	procs := snap.Processes()
	name := "a program"
	for _, p := range procs {
		if p.Pid == pid {
			name = clean(p.Name)
		}
	}
	who := fmt.Sprintf("hobb: Port %d is held by %s (pid %d)", port, name, pid)
	id := owner(in, d, sessions, procs, g, pid)
	switch id {
	case in.SessionID:
		return who + fmt.Sprintf(", a server this session started earlier; reuse it instead of starting another (`hobb ask :%d` shows it).", port), nil
	case "":
		return who + ", which no agent session hobb knows of started. Leave it and use another port.", nil
	}
	project := ""
	for _, s := range sessions {
		if s.ID == id && s.Worktree != "" {
			project = s.Worktree
		}
	}
	if project == "" && g.Owner != nil {
		project = g.Owner.Worktree
	}
	if project != "" {
		project = " (" + clean(filepath.Base(project)) + ")"
	}
	return who + fmt.Sprintf(", started by another agent: session %s%s. Ask it with `hobb ask :%d` or use another port; do not kill it.",
		clean(model.ShortID(id)), project, port), nil
}

// owner is the session a listening process belongs to, "" for none: its scope
// is the surest sign, then a recorded launch, then what its environment says,
// which still holds for a detached server in a folder without a worktree, then
// a guess from the worktree, then a live agent above it.
func owner(in Input, d Deps, sessions []session.Session, procs []model.ProcInfo, g model.Group, pid int32) string {
	if d.ScopeOf != nil {
		if id, ok := d.ScopeOf(pid); ok {
			return id
		}
	}
	if g.Session != "" && g.SessionProven {
		return g.Session
	}
	if d.EnvSessions != nil {
		if ids := d.EnvSessions(pid); len(ids) > 0 {
			// Nested agents leave both ids; the caller's own wins.
			if slices.Contains(ids, in.SessionID) {
				return in.SessionID
			}
			return ids[0]
		}
	}
	if g.Session != "" {
		return g.Session
	}
	alive := map[int32]int64{}
	for _, p := range procs {
		alive[p.Pid] = p.Created
	}
	above := kill.Protected(procs, pid)
	id := ""
	for _, s := range sessions {
		if s.Ended.IsZero() && s.AgentPid != 0 && alive[s.AgentPid] == s.AgentCreated && above[s.AgentPid] {
			// One agent may hold several records; the caller's own wins.
			if s.ID == in.SessionID {
				return s.ID
			}
			id = s.ID
		}
	}
	return id
}

// killed explains a memory kill of one of this session's jobs while the call
// ran. Without the kernel's record of one it says nothing: exit 137 and
// "Killed" have other causes.
func killed(in Input, d Deps) (string, error) {
	sessions, bad, err := session.Load(d.Path)
	warnAll(d, bad)
	if err != nil {
		return "", err
	}
	s, err := session.Find(sessions, in.SessionID)
	if err != nil || s.ID != in.SessionID {
		return "", nil // post has said so
	}
	i, ok := s.MarkIndex(in.ToolUseID)
	if !ok || s.Marks[i].ToolUse != in.ToolUseID {
		return "", nil
	}
	from, to := s.Marks[i].At, d.Now().Add(killSlack)
	kills, err := d.Kills(from)
	if err != nil {
		err = fmt.Errorf("looking for a memory kill: %w", err)
	}
	var worst *oom.Kill
	for _, k := range kills {
		if k.At.Before(from) || k.At.After(to) {
			continue
		}
		id, scoped := scope.Session(k.Group)
		job := slices.ContainsFunc(s.Groups, func(g session.Group) bool {
			return int(g.Root) == k.Pid && g.Created <= k.At.UnixMilli()
		})
		if (scoped && id == s.ID || job) && (worst == nil || k.RSS > worst.RSS) {
			worst = &k
		}
	}
	if worst == nil {
		return "", err
	}
	// The watcher posts its own notice of this kill; told here, it is not news.
	if d.NoticePath != "" && d.Out != nil {
		if e := notice.Drop(d.NoticePath, s.ID, worst.Key(), d.Now()); e != nil {
			err = errors.Join(err, fmt.Errorf("dropping the watcher's notice of the kill: %w", e))
		}
	}
	return fmt.Sprintf("hobb: the kernel killed %s for memory while this command ran: it held %s and %s ran out. "+
		"Do not run it the same way again; run it smaller (fewer threads or workers, lower resolution, or in parts).",
		clean(worst.Program), size(worst.RSS), ranOut(*worst)), err
}

func ranOut(k oom.Kill) string {
	switch {
	case k.Limit == "" || k.Limit == "/":
		return "the memory of the whole machine"
	case path.Base(k.Limit) == scope.Slice:
		return "the cap shared by all heavy jobs"
	case k.Limit == k.Group:
		return "this job's own cap"
	}
	return "a memory cap above the job"
}

func size(b uint64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", b>>20)
}

// clean keeps a name that any program can choose from steering a terminal or
// passing for more than a name.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
}
