package inquiry

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/render"
)

// Recipient is who an inquiry should reach.
type Recipient struct {
	Agent    string `json:"agent,omitempty"`
	Session  string `json:"session,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`
}

// Delivery is how to send the message over buses hobb does not own.
type Delivery struct {
	Deck  string `json:"deck"`
	Dami  string `json:"dami"`
	Hooks string `json:"hooks"`
}

// Asked is everything `hobb ask` reports, as data so the CLI and a
// later MCP server print the same thing.
type Asked struct {
	Inquiry Inquiry   `json:"inquiry"`
	Created bool      `json:"created"`
	To      Recipient `json:"to"`
	Message string    `json:"message"`
	Deliver Delivery  `json:"deliver"`
}

func NewAsked(q Inquiry, created bool, now time.Time) Asked {
	msg := Message(q, now)
	to := cmp.Or(q.Agent, "all")
	// The message itself is printed once above; repeating it JSON-escaped
	// inside the args would only bury the instruction.
	args := `{"to": ` + strconv.Quote(to) + `, "message": <the message above>}`
	return Asked{
		Inquiry: q,
		Created: created,
		To:      Recipient{Agent: q.Agent, Session: q.Session, Worktree: q.Worktree, Branch: q.Branch},
		Message: msg,
		Deliver: Delivery{
			Deck:  "in a Deck thread: execute with op thread.send and args " + args,
			Dami:  "through the dami hub: team_ask with the message above",
			Hooks: "an agent with hobb hooks in " + cmp.Or(q.Worktree, "that worktree") + " sees it on its next turn anyway",
		},
	}
}

// Message is the ready-to-send question: what the process is, what the
// asker intends, and the exact commands to answer.
func Message(q Inquiry, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "hobb inquiry %s from %s: is this process still in use?\n", q.ID, cmp.Or(q.From, "another agent"))
	fmt.Fprintf(&b, "  process:  %s (root pid %d)\n", strings.Join(strings.Fields(q.Command), " "), q.Root)
	age := "unknown"
	if !q.StartedAt.IsZero() {
		age = render.Age(now.Sub(q.StartedAt))
	}
	fmt.Fprintf(&b, "  ports %s, %d MB private, age %s\n", ports(q.Ports), render.MB(q.PrivateBytes), age)
	wt := "unattributed"
	if q.Worktree != "" {
		wt = q.Worktree + " @ " + q.Branch
	}
	fmt.Fprintf(&b, "  worktree: %s\n", wt)
	if q.Session != "" {
		fmt.Fprintf(&b, "  launched by: %s session %s\n", cmp.Or(q.Agent, "agent"), model.ShortID(q.Session))
	}
	fmt.Fprintf(&b, "  intent:   %s\n", cmp.Or(q.Note, "wants to kill this process group to clean up"))
	fmt.Fprintf(&b, "Answer with one of:\n")
	fmt.Fprintf(&b, "  hobb answer %s keep [--for 4h] [--note \"why\"]   still using it\n", q.ID)
	fmt.Fprintf(&b, "  hobb answer %s release                          done with it, may be killed\n", q.ID)
	return b.String()
}

// HookText is what an agent's SessionStart or UserPromptSubmit hook puts in
// its context; "" when there is nothing to say.
func HookText(qs []Inquiry, now time.Time) string {
	if len(qs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "hobb: %d open inquiry(ies) about processes in your worktree or session. Another agent wants to stop them and is waiting for your answer:\n\n", len(qs))
	for _, q := range qs {
		b.WriteString(Message(q, now))
		b.WriteString("\n")
	}
	return b.String()
}

func ports(ps []uint32) string {
	if len(ps) == 0 {
		return "-"
	}
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = strconv.FormatUint(uint64(p), 10)
	}
	return strings.Join(parts, ",")
}

// InboxText is inquiries as a short list.
func InboxText(qs []Inquiry, now time.Time) string {
	w := &strings.Builder{}
	for _, q := range qs {
		wt := "unattributed"
		if q.Worktree != "" {
			wt = filepath.Base(q.Worktree) + " @ " + q.Branch
		}
		fmt.Fprintf(w, "%s  asked %s ago by %s  pid %d  ports %s  %s\n    %s\n",
			q.ID, render.Age(now.Sub(q.Asked)), cmp.Or(q.From, "-"), q.Root, ports(q.Ports), wt,
			strings.Join(strings.Fields(q.Command), " "))
		if q.Note != "" {
			fmt.Fprintf(w, "    intent: %s\n", q.Note)
		}
		fmt.Fprintf(w, "    answer: hobb answer %s keep|release\n", q.ID)
	}
	return w.String()
}
