// Package engine turns a process snapshot into attributed, grouped and tagged
// process groups. It never touches the OS or git directly; both come in
// through interfaces so the rules can be tested against fakes.
package engine

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/agentkind"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
)

type Snapshot interface {
	Processes() []model.ProcInfo
	Detail(pid int32) model.Detail
	Ports() map[int32][]uint32
	Self() int32
}

type Git interface {
	// Owner returns nil, nil when path is not inside a repo.
	Owner(path string) (*model.Owner, error)
	Merged(o model.Owner) (merged bool, base string, err error)
}

// Sessions answers which agent session recorded launching a group. A launch
// matches only on root pid and creation time together, so a recycled pid
// never inherits a session.
type Sessions interface {
	LaunchedBy(root int32, created int64) (model.SessionFact, bool)
}

// Claims answers what agents have said about a group: a live keep or
// release, an open inquiry, or both. Like Sessions it matches on root pid
// and creation time, and it leaves out keeps that have expired.
type Claims interface {
	ClaimOn(root int32, created int64) (model.Claim, bool)
}

type Result struct {
	Groups   []model.Group
	Warnings []string
}

var devNames = []string{"node", "bun", "deno", "py", "uv", "uvicorn", "cargo", "go", "esbuild", "turbo", "pnpm"}

// Wrappers sit between a dev command and the real server (`npm run dev`
// inserts a cmd); they join a group but never start one on their own. cmd is
// a wrapper only when it runs a command (`/c`); see classify.
var wrapperNames = []string{"cmd", "npm", "npx", "yarn", "bunx"}

// A live ancestor from this list means someone (a terminal, editor or agent)
// still owns the process. cmd is deliberately absent: `npm run dev` inserts a
// `cmd /c` wrapper that outlives its terminal along with the dev server, so
// only an interactive cmd counts as a host.
var hostNames = []string{
	"windowsterminal", "openconsole", "powershell", "pwsh", "bash", "sh", "zsh", "fish", "nu",
	"mintty", "alacritty", "wezterm-gui", "code", "cursor", "windsurf", "zed", "idea64",
	"claude", "codex", "opencode", "explorer", "wsl", "deck",
	"tmux", "tmux: server", "screen",
}

// agentNames are editors with an agent inside; agentkind knows the others.
var agentNames = []string{"cursor", "windsurf"}

// agentScripts identifies agent CLIs that run on a JS runtime, where the
// process name is only node or bun. Each pattern is matched against the
// script being run, never the whole command line, so a dev server that merely
// mentions an agent in an argument is not mistaken for one.
var agentScripts = []struct{ pattern, agent string }{
	{"@anthropic-ai/claude", "claude"},
	{"claude-code", "claude"},
	{"opencode", "opencode"},
	{"codex", "codex"},
}

var jsRuntimes = []string{"node", "bun", "deno"}

type role int

const (
	roleOther role = iota
	roleDev
	roleWrapper
	// roleHost is a terminal, editor, shell or agent: alive, it means someone
	// still owns what runs below it, and it is never part of a group.
	roleHost
)

// maxDepth bounds chain walks; a real chain is a handful of levels, so this
// only guards against a ppid cycle.
const maxDepth = 32

const orphanPrefix = "no live terminal, editor or agent above root: "

type builder struct {
	snap     Snapshot
	git      Git
	sessions Sessions
	self     int32
	table    map[int32]model.ProcInfo
	ports    map[int32][]uint32
	procs    map[int32]*model.Process
	warnings []string
}

// Build groups the snapshot. sessions may be nil when no session facts are
// known.
func Build(snap Snapshot, git Git, sessions Sessions) Result {
	return BuildWith(snap, git, sessions, nil)
}

// BuildWith is Build plus agents' claims; claims may be nil.
func BuildWith(snap Snapshot, git Git, sessions Sessions, claims Claims) Result {
	return build(snap, git, sessions, claims, nil)
}

// BuildForPort groups only roots with a member listening on port.
func BuildForPort(snap Snapshot, git Git, sessions Sessions, claims Claims, port uint32) Result {
	return build(snap, git, sessions, claims, &port)
}

func build(snap Snapshot, git Git, sessions Sessions, claims Claims, port *uint32) Result {
	b := &builder{
		snap:     snap,
		git:      git,
		sessions: sessions,
		self:     snap.Self(),
		table:    map[int32]model.ProcInfo{},
		ports:    snap.Ports(),
		procs:    map[int32]*model.Process{},
	}
	for _, p := range snap.Processes() {
		b.table[p.Pid] = p
	}

	rootOf := map[int32]int32{}
	var devPids []int32
	for pid, info := range b.table {
		if pid != b.self && b.classify(info) == roleDev {
			devPids = append(devPids, pid)
		}
	}
	slices.Sort(devPids)
	for _, pid := range devPids {
		b.assignRoot(pid, rootOf)
	}

	byRoot := map[int32][]int32{}
	for member, root := range rootOf {
		byRoot[root] = append(byRoot[root], member)
	}
	groups := make([]model.Group, 0, len(byRoot))
	for root, members := range byRoot {
		if port != nil {
			match := false
			for _, member := range members {
				if slices.Contains(b.ports[member], *port) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		groups = append(groups, b.group(root, members))
	}
	b.attachSessions(groups)
	b.detach(groups)
	applyClaims(groups, claims)
	slices.SortFunc(groups, func(a, b model.Group) int {
		return cmp.Or(cmp.Compare(ownerKey(a.Owner), ownerKey(b.Owner)), cmp.Compare(a.Root, b.Root))
	})
	return Result{Groups: groups, Warnings: b.warnings}
}

// Visible applies the default `ps` filter: an active group with no port is
// agent plumbing (MCP servers, tsserver) rather than something to look at.
func Visible(groups []model.Group, all bool) []model.Group {
	if all {
		return groups
	}
	var out []model.Group
	for _, g := range groups {
		if g.State != model.Active || len(g.Ports) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func ByPort(groups []model.Group, port uint32) (model.Group, bool) {
	for _, g := range groups {
		if slices.Contains(g.Ports, port) {
			return g, true
		}
	}
	return model.Group{}, false
}

func ByPid(groups []model.Group, pid int32) (model.Group, bool) {
	for _, g := range groups {
		if slices.ContainsFunc(g.Members, func(m model.Process) bool { return m.Pid == pid }) {
			return g, true
		}
	}
	return model.Group{}, false
}

func ownerKey(o *model.Owner) string {
	if o == nil {
		return "\xff" // sorts unattributed groups last
	}
	return pathkey.Of(o.Worktree)
}

// assignRoot climbs from pid while the parent is a dev process or wrapper
// with the same owner, and records the topmost one as the group root for
// every process on the way.
func (b *builder) assignRoot(pid int32, rootOf map[int32]int32) {
	if _, done := rootOf[pid]; done {
		return
	}
	path := []int32{pid}
	cur := pid
	root := int32(-1)
	for range maxDepth {
		parent, gone := b.parent(b.table[cur])
		if gone != "" || parent.Pid == b.self {
			break
		}
		if r := b.classify(parent); r != roleDev && r != roleWrapper {
			break
		}
		if !sameOwner(b.process(cur).Owner, b.process(parent.Pid).Owner) {
			break
		}
		if r, ok := rootOf[parent.Pid]; ok {
			root = r
			break
		}
		cur = parent.Pid
		path = append(path, cur)
	}
	if root < 0 {
		root = cur
	}
	for _, p := range path {
		rootOf[p] = root
	}
}

func (b *builder) group(root int32, members []int32) model.Group {
	r := b.process(root)
	g := model.Group{
		Root:     root,
		Command:  r.Cmdline,
		Owner:    r.Owner,
		OwnerVia: r.OwnerVia,
		Ports:    []uint32{},
	}
	if g.Command == "" {
		g.Command = r.Name
	}
	if r.Created != 0 {
		// Whole seconds keep the JSON a plain RFC3339 timestamp.
		g.StartedAt = time.UnixMilli(r.Created).Truncate(time.Second)
	}
	slices.SortFunc(members, func(x, y int32) int {
		if x == root {
			return -1
		}
		if y == root {
			return 1
		}
		return cmp.Compare(x, y)
	})
	for _, pid := range members {
		p := b.process(pid)
		g.Members = append(g.Members, *p)
		g.PrivateBytes += p.PrivateBytes
		for _, port := range p.Ports {
			if !slices.Contains(g.Ports, port) {
				g.Ports = append(g.Ports, port)
			}
		}
	}
	slices.Sort(g.Ports)

	var orphanReason string
	g.Chain, orphanReason, g.Agent = b.ancestry(root)
	if orphanReason != "" {
		g.Reasons = append(g.Reasons, orphanReason)
	}
	staleReason := b.staleReason(g.Owner)
	if staleReason != "" {
		g.Reasons = append(g.Reasons, staleReason)
		g.Merged = true
	}
	switch {
	case orphanReason != "":
		g.State = model.Orphaned
	case staleReason != "":
		g.State = model.Stale
	default:
		g.State = model.Active
	}
	return g
}

// attachSessions applies recorded session attribution. Proven records match
// the agent chain; inferred records use the worktree fallback. While the
// session's agent is alive a group is detached; after it the group is orphaned.
func (b *builder) attachSessions(groups []model.Group) {
	if b.sessions == nil {
		return
	}
	for i := range groups {
		g := &groups[i]
		created := b.table[g.Root].Created
		if created == 0 {
			continue
		}
		s, ok := b.sessions.LaunchedBy(g.Root, created)
		if !ok {
			continue
		}
		g.Session = s.ID
		g.SessionProven = s.Proven
		kind := cmp.Or(s.Agent, "agent")
		label := fmt.Sprintf("%s session %s", kind, model.ShortID(s.ID))
		liveReason := fmt.Sprintf("launched by %s, still live", label)
		endedReason := fmt.Sprintf("its %s ended", label)
		if !s.Proven {
			liveReason = fmt.Sprintf("inferred from worktree for %s, still live", label)
			endedReason = fmt.Sprintf("inferred from worktree for %s, which ended", label)
		}
		if g.Agent == "" {
			g.Agent = s.Agent
		}
		agent, alive := b.table[s.AgentPid]
		live := !s.Ended && alive && s.AgentPid != 0 && agent.Created == s.AgentCreated
		switch {
		case live && g.State == model.Orphaned:
			g.State = model.Detached
			for j, r := range g.Reasons {
				if strings.HasPrefix(r, orphanPrefix) {
					g.Reasons[j] = "launcher " + strings.TrimPrefix(r, orphanPrefix)
				}
			}
			g.Reasons = append([]string{liveReason}, g.Reasons...)
		case !live:
			g.State = model.Orphaned
			g.Reasons = append([]string{endedReason}, g.Reasons...)
		}
	}
}

// applyClaims runs last because a release overrides both kinds of detached
// evidence: the agent that could have been using the group said it is done.
// It never touches an active or stale group's state, since those have a
// live launcher, and a release only speaks for the agent, not the launcher.
func applyClaims(groups []model.Group, claims Claims) {
	if claims == nil {
		return
	}
	for i := range groups {
		g := &groups[i]
		if len(g.Members) == 0 || g.Members[0].Pid != g.Root || g.Members[0].Created == 0 {
			continue
		}
		c, ok := claims.ClaimOn(g.Root, g.Members[0].Created)
		if !ok {
			continue
		}
		g.Claim = &c
		switch c.Verdict {
		case model.Keep:
			g.Reasons = append(g.Reasons, model.ClaimText(c))
		case model.Release:
			switch g.State {
			case model.Detached, model.Orphaned:
				if g.State == model.Detached {
					g.Claim.Overrode = model.Detached
				}
				g.State = model.Orphaned
				g.Reasons = append([]string{model.ClaimText(c)}, g.Reasons...)
			default:
				g.Reasons = append(g.Reasons, model.ClaimText(c)+", but its launcher is still live")
			}
		}
	}
}

// detach turns an orphaned group into a detached one when a live host has its
// cwd in the group's worktree: a server backgrounded from a shell that is still
// open there loses its parent but not its user. Host cwds cost a query each,
// so they are read only when some group is orphaned.
func (b *builder) detach(groups []model.Group) {
	if !slices.ContainsFunc(groups, func(g model.Group) bool { return g.State == model.Orphaned && g.Owner != nil && g.Session == "" }) {
		return
	}
	var hosts []model.ProcInfo
	for _, info := range b.table {
		if b.classify(info) == roleHost {
			hosts = append(hosts, info)
		}
	}
	// Lowest pid first keeps the named process stable between runs.
	slices.SortFunc(hosts, func(x, y model.ProcInfo) int { return cmp.Compare(x.Pid, y.Pid) })
	cwds := map[int32]string{}
	for _, h := range hosts {
		cwds[h.Pid] = b.snap.Detail(h.Pid).Cwd
	}
	for i := range groups {
		g := &groups[i]
		if g.State != model.Orphaned || g.Owner == nil || g.Session != "" {
			continue
		}
		for _, h := range hosts {
			cwd := cwds[h.Pid]
			// within is a cheap prefilter; the owner check rejects a host
			// sitting in a worktree nested below this one.
			if cwd == "" || !within(cwd, g.Owner.Worktree) || !sameOwner(b.owner(cwd), g.Owner) {
				continue
			}
			name := cmp.Or(baseName(h.Name), "unknown")
			live := fmt.Sprintf("%s%s (pid %d)", model.LiveInWorktree, name, h.Pid)
			for j, r := range g.Reasons {
				if strings.HasPrefix(r, orphanPrefix) {
					g.Reasons[j] = "launcher " + strings.TrimPrefix(r, orphanPrefix) + "; " + live
				}
			}
			g.State = model.Detached
			break
		}
	}
}

// AgentAncestor returns the nearest agent process above pid (pid itself
// excluded) and its kind, walking the same live-parent chain as ancestry.
func AgentAncestor(snap Snapshot, pid int32) (model.ProcInfo, string, bool) {
	b := &builder{snap: snap, table: map[int32]model.ProcInfo{}}
	for _, p := range snap.Processes() {
		b.table[p.Pid] = p
	}
	cur, ok := b.table[pid]
	if !ok {
		return model.ProcInfo{}, "", false
	}
	for range maxDepth {
		parent, gone := b.parent(cur)
		if gone != "" {
			return model.ProcInfo{}, "", false
		}
		if a := b.agentOf(parent); a != "" {
			return parent, a, true
		}
		cur = parent
	}
	return model.ProcInfo{}, "", false
}

// AgentKind is what kind of agent p is, "" for none.
func AgentKind(snap Snapshot, p model.ProcInfo) string {
	return (&builder{snap: snap}).agentOf(p)
}

func (b *builder) staleReason(o *model.Owner) string {
	if o == nil || o.Main {
		return ""
	}
	merged, base, err := b.git.Merged(*o)
	if err != nil {
		b.warn(err.Error())
		return ""
	}
	if !merged {
		return ""
	}
	return fmt.Sprintf("%s is merged into %s", o.Branch, base)
}

// parent returns the live parent of info, or a non-empty reason it is gone.
// Windows never reparents, so a dead parent leaves a dangling ppid that may
// since have been reused; a "parent" created after its child is a recycled
// pid and counts as gone.
func (b *builder) parent(info model.ProcInfo) (model.ProcInfo, string) {
	parent, ok := b.table[info.PPid]
	switch {
	case !ok || info.PPid == 0:
		return model.ProcInfo{}, "parent gone"
	case parent.Created != 0 && info.Created != 0 && parent.Created > info.Created:
		return model.ProcInfo{}, "parent gone, pid reused"
	}
	return parent, ""
}

// ancestry walks up from the group root and decides whether anything still
// owns it. The first live host settles the state, but the walk continues past
// it: an agent's server usually sits under a shell the agent spawned, so the
// agent is one or more levels above the first host.
func (b *builder) ancestry(pid int32) (chain []string, orphanReason, agent string) {
	chain = []string{baseName(b.table[pid].Name)}
	cur := b.table[pid]
	live := cur.Supervised
	for range maxDepth {
		parent, gone := b.parent(cur)
		if gone != "" {
			// Past a live host a dead ancestor is normal (explorer's own
			// parent exits at logon) and says nothing about ownership.
			if live {
				return chain, "", agent
			}
			chain = append(chain, "("+gone+")")
			return chain, orphanPrefix + gone, agent
		}
		name := baseName(parent.Name)
		if name == "" {
			name = fmt.Sprintf("pid %d (inaccessible)", parent.Pid)
		}
		a := b.agentOf(parent)
		if a != "" && a != name {
			name += " (" + a + ")"
		}
		chain = append(chain, name)
		if b.classify(parent) == roleHost || parent.Supervised {
			live = true
		}
		if a != "" {
			return chain, "", a
		}
		if baseName(parent.Name) == "explorer" {
			return chain, "", agent
		}
		cur = parent
	}
	// A chain this deep is not a broken one; calling it orphaned would offer
	// it up for killing on no evidence.
	return chain, "", agent
}

func (b *builder) process(pid int32) *model.Process {
	if p, ok := b.procs[pid]; ok {
		return p
	}
	d := b.snap.Detail(pid)
	p := &model.Process{ProcInfo: b.table[pid], Detail: d, Ports: b.ports[pid], OwnerVia: "none"}
	if p.Ports == nil {
		p.Ports = []uint32{}
	}
	byCwd, byCmd := b.owner(d.Cwd), b.cmdlineOwner(d.Cmdline)
	switch {
	case byCwd == nil && byCmd != nil:
		p.Owner, p.OwnerVia = byCmd, "cmdline"
	// A tool launched from one checkout but pointed at a sibling worktree is
	// working for the sibling; the cwd is only where it was typed. The
	// exception is a worktree nested inside the other one: node resolves
	// node_modules upward, so a process in a nested worktree routinely runs
	// tools out of the enclosing checkout while working for the nested one.
	case byCwd != nil && byCmd != nil && byCmd.Project == byCwd.Project && byCmd.Worktree != byCwd.Worktree &&
		!within(byCwd.Worktree, byCmd.Worktree):
		p.Owner, p.OwnerVia = byCmd, "cmdline"
	case byCwd != nil:
		p.Owner, p.OwnerVia = byCwd, "cwd"
	}
	b.procs[pid] = p
	return p
}

func (b *builder) owner(path string) *model.Owner {
	if path == "" {
		return nil
	}
	o, err := b.git.Owner(path)
	if err != nil {
		b.warn(err.Error())
		return nil
	}
	return o
}

var (
	quotedPath = regexp.MustCompile(`(?i)"((?:[a-z]:[\\/]|/)[^"]*)"`)
	barePath   = regexp.MustCompile(`(?i)(?:^|\s|=)((?:[a-z]:[\\/]|/)[^\s"]*)`)
)

// cmdlineOwner takes the first absolute path in the command line that lives
// in a repo.
func (b *builder) cmdlineOwner(cmdline string) *model.Owner {
	var candidates []string
	for _, m := range quotedPath.FindAllStringSubmatch(cmdline, -1) {
		candidates = append(candidates, m[1])
	}
	for _, m := range barePath.FindAllStringSubmatch(cmdline, -1) {
		candidates = append(candidates, m[1])
	}
	// A path under node_modules is the tool being run; any other path is what
	// it was pointed at, and says more about who it works for.
	slices.SortStableFunc(candidates, func(a, b string) int { return cmp.Compare(toolPath(a), toolPath(b)) })
	for _, c := range candidates {
		// On Windows a leading slash is a switch such as /c, not a path.
		if runtime.GOOS == "windows" && c[0] == '/' {
			continue
		}
		if o := b.owner(c); o != nil {
			return o
		}
	}
	return nil
}

func toolPath(p string) int {
	if strings.Contains(strings.ReplaceAll(p, `\`, "/"), "/node_modules/") {
		return 1
	}
	return 0
}

func (b *builder) warn(msg string) {
	if !slices.Contains(b.warnings, msg) {
		b.warnings = append(b.warnings, msg)
	}
}

func sameOwner(a, b *model.Owner) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Worktree == b.Worktree
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(pathkey.Of(dir), pathkey.Of(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, `..`+string(filepath.Separator))
}

func baseName(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
}

func isDev(name string) bool {
	n := baseName(name)
	// python3.12.exe and friends
	return strings.HasPrefix(n, "python") || slices.Contains(devNames, n)
}

// classify decides what a process is to grouping and ancestry. Agent and
// shell checks come first because an agent CLI on node is still a host, and
// an interactive cmd is a shell someone is typing in, not a wrapper.
func (b *builder) classify(info model.ProcInfo) role {
	n := baseName(info.Name)
	switch {
	case b.agentOf(info) != "":
		return roleHost
	case n == "cmd":
		if runsCommand(b.snap.Detail(info.Pid).Cmdline) {
			return roleWrapper
		}
		return roleHost
	case slices.Contains(hostNames, n):
		return roleHost
	case isDev(info.Name):
		return roleDev
	case slices.Contains(wrapperNames, n):
		return roleWrapper
	}
	return roleOther
}

// agentOf names the agent a process is, by executable name or, for a JS
// runtime, by the script it runs; "" when it is not an agent.
func (b *builder) agentOf(info model.ProcInfo) string {
	n := baseName(info.Name)
	if a := agentkind.Name(n); a != "" {
		return a
	}
	if slices.Contains(agentNames, n) {
		return n
	}
	if !slices.Contains(jsRuntimes, n) {
		return ""
	}
	path := scriptArg(b.snap.Detail(info.Pid).Cmdline)
	if path == "" {
		return ""
	}
	script := strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
	for _, s := range agentScripts {
		if strings.Contains(script, s.pattern) {
			return s.agent
		}
	}
	return agentkind.Script(path)
}

// runsCommand reports whether a cmd command line carries /c, i.e. cmd runs
// one command and exits rather than waiting for a user.
func runsCommand(cmdline string) bool {
	for _, f := range strings.Fields(strings.ToLower(cmdline)) {
		if f == "/c" || strings.HasPrefix(f, `/c"`) {
			return true
		}
	}
	return false
}

// scriptArg returns the first non-flag argument after the executable, which
// for node and bun is the script being run.
func scriptArg(cmdline string) string {
	args := splitArgs(cmdline)
	for _, a := range args[min(1, len(args)):] {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// splitArgs splits a Windows command line on whitespace, honouring double
// quotes. It ignores backslash-escaped quotes, which agent launch lines do not
// use; a mis-split only means an agent goes unrecognised.
func splitArgs(cmdline string) []string {
	var args []string
	var cur strings.Builder
	inQuote, started := false, false
	for _, r := range cmdline {
		switch {
		case r == '"':
			inQuote = !inQuote
			started = true
		case (r == ' ' || r == '\t') && !inQuote:
			if started {
				args = append(args, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started {
		args = append(args, cur.String())
	}
	return args
}
