// Package kill plans and carries out `hobb kill`. Planning is a pure
// function over engine groups so every safety rule is unit-tested; execution
// reaches the OS only through the Killer interface.
package kill

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
	"github.com/Erioluwa-dev/hobb/internal/render"
)

type Target int

const (
	ByPid Target = iota + 1
	ByPort
	AllOrphaned
	AllStale
	// BySession targets the groups one agent session recorded launching.
	BySession
)

type Options struct {
	Target Target
	Pid    int32
	Port   uint32
	// Session is the full session id for BySession.
	Session   string
	OlderThan time.Duration
	Yes       bool
	DryRun    bool
}

// Context is what hobb knows about itself, which decides the hard
// blocks.
type Context struct {
	Now time.Time
	// CwdWorktree is the worktree hobb was run from; "" when outside
	// any repo.
	CwdWorktree string
	// Protected holds hobb's own pid and every live ancestor.
	Protected map[int32]bool
	// Session is the agent session running this kill; "" for a person at a
	// terminal, who is trusted to release and then kill.
	Session string
}

// MinUnattendedAge is the youngest group a bulk `--yes` kill may touch. A
// detached launch looks orphaned the moment it starts while the agent that
// launched it is still using it, so only age separates a leftover from a
// live server.
const MinUnattendedAge = 10 * time.Minute

type Item struct {
	Group    model.Group
	Age      time.Duration
	AgeKnown bool
	// Blocked is why this group will not be killed; "" when it will.
	Blocked string
	// Order is the kill order: deepest member first, root last.
	Order []model.Process
}

type Plan struct {
	Items []Item
	// Refused is why the whole run must not proceed; "" when it may.
	Refused string
}

// ErrNoMatch means no group matched the target; the message says why.
var ErrNoMatch = errors.New("nothing to kill")

func (p Plan) Killable() []Item {
	var out []Item
	for _, it := range p.Items {
		if it.Blocked == "" {
			out = append(out, it)
		}
	}
	return out
}

func MakePlan(groups []model.Group, opt Options, ctx Context) (Plan, error) {
	matched, err := match(ownReleasesIgnored(groups, ctx.Session), opt)
	if err != nil {
		return Plan{}, err
	}
	var plan Plan
	var tooYoung int
	for _, g := range matched {
		it := Item{Group: g, Order: killOrder(g)}
		if !g.StartedAt.IsZero() {
			it.Age, it.AgeKnown = ctx.Now.Sub(g.StartedAt), true
		}
		// An unknown age cannot prove a group is old enough.
		if opt.OlderThan > 0 && (!it.AgeKnown || it.Age <= opt.OlderThan) {
			tooYoung++
			continue
		}
		it.Blocked = blocked(g, ctx, opt.Target == BySession && g.SessionProven)
		if opt.Target == AllStale {
			it.Blocked = joinReasons(it.Blocked, staleBlock(g))
		}
		if kept := Kept(g); kept != "" && opt.Target != ByPid && opt.Target != ByPort {
			it.Blocked = joinReasons(it.Blocked, kept)
		}
		plan.Items = append(plan.Items, it)
	}
	if len(plan.Items) == 0 {
		return Plan{}, fmt.Errorf("%w: %d matching group(s), none older than %s", ErrNoMatch, tooYoung, opt.OlderThan)
	}
	if opt.Yes && !opt.DryRun && (opt.Target == ByPid || opt.Target == ByPort) {
		for _, it := range plan.Items {
			if kept := Kept(it.Group); kept != "" && it.Blocked == "" {
				plan.Refused = fmt.Sprintf("refusing --yes: this group is %s. Ask first (hobb ask), "+
					"or drop --yes and confirm interactively", kept)
				return plan, nil
			}
		}
	}
	bulk := opt.Target == AllOrphaned || opt.Target == AllStale
	// The age rule guards against guessing an agent is done; a release is
	// the agent saying so, which is better evidence than any age.
	if bulk && opt.Yes && !opt.DryRun && opt.OlderThan < MinUnattendedAge && !allReleased(plan.Killable()) {
		plan.Refused = fmt.Sprintf("refusing --yes for a bulk kill without --older-than of at least %s: "+
			"a process an agent started in the background looks orphaned while the agent is still using it. "+
			"Add --older-than %s (or longer), or drop --yes and confirm interactively", render.Age(MinUnattendedAge), render.Age(MinUnattendedAge))
	}
	return plan, nil
}

func match(groups []model.Group, opt Options) ([]model.Group, error) {
	var out []model.Group
	for _, g := range groups {
		switch opt.Target {
		case ByPid:
			if slices.ContainsFunc(g.Members, func(m model.Process) bool { return m.Pid == opt.Pid }) {
				out = append(out, g)
			}
		case ByPort:
			if slices.Contains(g.Ports, opt.Port) {
				out = append(out, g)
			}
		case AllOrphaned:
			if g.State == model.Orphaned {
				out = append(out, g)
			}
		case AllStale:
			if g.Merged {
				out = append(out, g)
			}
		case BySession:
			if g.Session != "" && g.Session == opt.Session && !g.SessionEnv {
				out = append(out, g)
			}
		default:
			return nil, fmt.Errorf("unknown kill target %d", opt.Target)
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	switch opt.Target {
	case ByPid:
		return nil, fmt.Errorf("%w: pid %d is not in any dev process group", ErrNoMatch, opt.Pid)
	case ByPort:
		return nil, fmt.Errorf("%w: no dev process group is listening on %d", ErrNoMatch, opt.Port)
	case AllOrphaned:
		return nil, fmt.Errorf("%w: no orphaned groups", ErrNoMatch)
	case BySession:
		return nil, fmt.Errorf("%w: session %s has no live groups", ErrNoMatch, opt.Session)
	default:
		return nil, fmt.Errorf("%w: no groups in merged worktrees", ErrNoMatch)
	}
}

// blocked returns every hard-block reason for g, joined; these are never
// overridden by --yes. Session attribution can be inferred from worktree.
func blocked(g model.Group, ctx Context, bySession bool) string {
	var reasons []string
	if g.Owner == nil {
		reasons = append(reasons, "unattributed: hobb cannot tell whose it is")
	} else if g.Owner.Worktree == "" {
		reasons = append(reasons, "unattributed: owner worktree is unknown, so hobb cannot tell whose it is")
	} else if !bySession && ctx.CwdWorktree != "" && pathkey.Equal(g.Owner.Worktree, ctx.CwdWorktree) {
		reasons = append(reasons, "owned by the worktree hobb is running in ("+ctx.CwdWorktree+")")
	}
	for _, m := range g.Members {
		if ctx.Protected[m.Pid] {
			reasons = append(reasons, fmt.Sprintf("contains hobb or one of its ancestors (pid %d)", m.Pid))
			break
		}
	}
	return strings.Join(reasons, "; ")
}

// staleBlock spares a merged group that someone may still be watching: a bulk
// kill by merge status alone would take down a server in active use. Only an
// orphaned group, with nothing live above it or in its worktree, is fair game.
func staleBlock(g model.Group) string {
	switch g.State {
	case model.Orphaned:
		return ""
	case model.Detached:
		if g.SessionEnv {
			return "merged, but its environment names a live session"
		}
		if g.Session != "" {
			return "merged, but the agent session that launched it is still live"
		}
		for _, r := range g.Reasons {
			if _, live, ok := strings.Cut(r, model.LiveInWorktree); ok {
				return "merged, but someone is live in the worktree: " + live
			}
		}
		return "merged, but someone is live in the worktree"
	default:
		return "merged, but its launcher is still live"
	}
}

// ownReleasesIgnored undoes, for this run only, releases given by the
// session running the kill: an agent must not waive the detached protection
// or the age rule on its own say-so. The engine still applies them, so `ps`
// shows the release as it was recorded. Keeps are honoured whoever gave them.
func ownReleasesIgnored(groups []model.Group, session string) []model.Group {
	if session == "" {
		return groups
	}
	out := slices.Clone(groups)
	for i := range out {
		g := &out[i]
		c := g.Claim
		if c == nil || c.Verdict != model.Release || c.Session != session {
			continue
		}
		released := model.ClaimText(*c)
		reasons := []string{"release by " + c.By + " ignored: given by the session running this kill"}
		for _, r := range g.Reasons {
			if r != released {
				reasons = append(reasons, r)
			}
		}
		g.Reasons = reasons
		if c.Overrode != "" {
			g.State = c.Overrode
		}
		g.Claim = nil
		if c.Inquiry != "" {
			g.Claim = &model.Claim{Inquiry: c.Inquiry}
		}
	}
	return out
}

// Kept is the live keep on g in words, or "" when there is none. The
// engine only attaches keeps that have not expired.
func Kept(g model.Group) string {
	if g.Claim == nil || g.Claim.Verdict != model.Keep {
		return ""
	}
	return model.ClaimText(*g.Claim)
}

// ReleasedBy names who released g, or "" when nobody did.
func ReleasedBy(g model.Group) string {
	if g.Claim == nil || g.Claim.Verdict != model.Release {
		return ""
	}
	return g.Claim.By
}

func allReleased(items []Item) bool {
	if len(items) == 0 {
		return false
	}
	for _, it := range items {
		if ReleasedBy(it.Group) == "" {
			return false
		}
	}
	return true
}

func joinReasons(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// killOrder puts the deepest members first and the root last. Windows does
// not kill children with their parent, and a parent killed first can leave a
// child running unseen; children first also keeps a wrapper like npm from
// noticing and respawning.
func killOrder(g model.Group) []model.Process {
	byPid := map[int32]model.Process{}
	for _, m := range g.Members {
		byPid[m.Pid] = m
	}
	depth := func(m model.Process) int {
		d := 0
		for cur := m; cur.Pid != g.Root && d < len(g.Members); d++ {
			parent, ok := byPid[cur.PPid]
			if !ok || cur.Created <= 0 || parent.Created <= 0 || parent.Created > cur.Created {
				break
			}
			cur = parent
		}
		return d
	}
	order := slices.Clone(g.Members)
	slices.SortStableFunc(order, func(a, b model.Process) int {
		if a.Pid == g.Root || b.Pid == g.Root {
			return cmp.Compare(boolInt(a.Pid == g.Root), boolInt(b.Pid == g.Root))
		}
		return cmp.Or(cmp.Compare(depth(b), depth(a)), cmp.Compare(b.Pid, a.Pid))
	})
	return order
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Protected returns self and every live ancestor of self. A parent created
// after its child is a recycled pid, not an ancestor, and ends the walk.
func Protected(procs []model.ProcInfo, self int32) map[int32]bool {
	table := map[int32]model.ProcInfo{}
	for _, p := range procs {
		table[p.Pid] = p
	}
	out := map[int32]bool{self: true}
	cur, ok := table[self]
	for range 64 {
		if !ok || cur.PPid == 0 || out[cur.PPid] {
			break
		}
		parent, found := table[cur.PPid]
		if !found || (parent.Created != 0 && cur.Created != 0 && parent.Created > cur.Created) {
			break
		}
		out[parent.Pid] = true
		cur = parent
	}
	return out
}
