package reclaim

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/archive"
	"github.com/Erioluwa-dev/hobb/internal/disk"
)

// Live is what is known of the running agent sessions.
type Live struct {
	IDs      map[string]bool
	Sessions int
	Unnamed  int // running Claude sessions whose id is unknown
}

// Config is everything Scan looks at, so that tests can give it their own.
type Config struct {
	Home, Tmp string
	UID       int
	Env       func(string) string
	Using     func([]string) (activity.UsingResult, error)
	Live      func() (Live, error)
	// Worktrees lists git worktrees with their verdicts, and what it missed.
	Worktrees func() ([]archive.Worktree, []string)
	ReadDir   func(string) ([]fs.DirEntry, error) // nil: os.ReadDir
	Budget    time.Duration
	Now       time.Time
	Clock     func() time.Time // nil: time.Now
}

const budget = 20 * time.Second

// logAge is how old a transcript is before it is counted.
const logAge = 30 * 24 * time.Hour

const (
	maxExamples = 3
	maxRepos    = 20
	mediaSize   = 1 << 20
)

var sessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var bundle = regexp.MustCompile(`^remotion-webpack-bundle-[A-Za-z0-9]{6}$`)

var precious = map[string]bool{}

func init() {
	for _, e := range strings.Fields("mp4 mov mkv webm avi m4v wav mp3 m4a flac aac ogg pdf psd ai blend aep prproj " +
		"doc docx xls xlsx ppt pptx odt ods odp key pages numbers png jpg jpeg tif tiff gif webp heic exr raw dng") {
		precious["."+e] = true
	}
}

// Take reads this machine. paths are where to look for worktrees, besides the
// current folder, the home folder and where sessions have worked.
func Take(paths []string, warn func(string)) (Report, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Report{}, fmt.Errorf("find the home directory: %w", err)
	}
	start := time.Now()
	report, liveErr := activity.Take(0, time.Hour, warn)
	live := Live{IDs: map[string]bool{}, Sessions: len(report.Sessions)}
	roots := []string{home}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	for _, s := range report.Sessions {
		if s.ID != "" {
			live.IDs[s.ID] = true
		} else if s.Agent == "claude" && s.Status != activity.Server {
			live.Unnamed++
		}
		roots = append(roots, s.Cwd)
	}
	for _, s := range app.LoadSessions(warn) {
		roots = append(roots, s.Worktree)
	}
	// Temp first: /tmp itself is what os.TempDir names unless TMPDIR moves it.
	tmp := cmp.Or(os.Getenv("CLAUDE_CODE_TMPDIR"), "/tmp")
	return Scan(Config{
		Home: home, Tmp: tmp, UID: os.Getuid(), Env: os.Getenv, Using: activity.Using,
		Live: func() (Live, error) { return live, liveErr },
		Worktrees: func() ([]archive.Worktree, []string) {
			// Capped, or slow repos would leave no time for the caches.
			return worktrees(append(roots, paths...), min(5*time.Second, budget-time.Since(start)))
		},
		Budget: budget - time.Since(start), Now: start,
	}), nil
}

// worktrees asks disk for the repos and archive for the verdicts. git has no
// deadline of its own there, so what is not back in time is left out and said.
func worktrees(roots []string, wait time.Duration) ([]archive.Worktree, []string) {
	type found struct {
		ws    []archive.Worktree
		notes []string
		done  bool
	}
	out := make(chan found, 256)
	go func() {
		var notes []string
		var dirs []string
		for _, r := range roots {
			if st, err := os.Stat(r); r != "" && err == nil && st.IsDir() && !slices.Contains(dirs, r) {
				dirs = append(dirs, r)
			}
		}
		projects := disk.Resolve(dirs, func(w string) {
			if !strings.HasPrefix(w, "no git repo") {
				notes = append(notes, w)
			}
		})
		for _, p := range projects {
			ws, err := archive.Inspect(p.Root)
			if err != nil {
				out <- found{notes: []string{fmt.Sprintf("worktrees of %s not checked: %v", p.Root, err)}}
				continue
			}
			out <- found{ws: ws}
		}
		out <- found{notes: notes, done: true}
	}()
	var ws []archive.Worktree
	var notes []string
	late := time.After(wait)
	for {
		select {
		case f := <-out:
			ws, notes = append(ws, f.ws...), append(notes, f.notes...)
			if f.done {
				return ws, notes
			}
		case <-late:
			return ws, append(notes, "out of time: not all worktrees were checked (see hobb worktrees)")
		}
	}
}

type inode struct{ dev, ino uint64 }

type scanner struct {
	cfg      Config
	ctx      context.Context
	clock    func() time.Time
	deadline time.Time
	seen     map[inode]bool // files already counted in an earlier item
	notes    []string
}

func (s *scanner) outOfTime() bool {
	return s.ctx.Err() != nil || !s.clock().Before(s.deadline)
}

// measured is one folder's walk, with what looking inside it found.
type measured struct {
	Item
	repos []string // git checkouts, "" for the folder itself
	bare  []string
	media []string
}

func (s *scanner) note(format string, a ...any) {
	s.notes = append(s.notes, fmt.Sprintf(format, a...))
}

func (s *scanner) readDir(p string) ([]fs.DirEntry, error) {
	if s.cfg.ReadDir != nil {
		return s.cfg.ReadDir(p)
	}
	return os.ReadDir(p)
}

// measure walks root without following links or leaving its file system.
// Files older than before only, when before is set.
func (s *scanner) measure(root string, before time.Time) measured {
	m := measured{Item: Item{Path: root, Complete: true, Verdict: CanGo}}
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() {
		m.Complete = false
		m.Unreadable = []string{"."}
		return m
	}
	dev := uint64(st.Sys().(*syscall.Stat_t).Dev)
	// Files with several links: freed only when all of them are inside.
	type linked struct {
		bytes       int64
		seen, links uint64
	}
	multi := map[inode]*linked{}
	add := func(info fs.FileInfo) {
		sys := info.Sys().(*syscall.Stat_t)
		id := inode{uint64(sys.Dev), sys.Ino}
		if s.seen[id] {
			return
		}
		if info.IsDir() || sys.Nlink < 2 {
			m.Bytes += sys.Blocks * 512
			return
		}
		l := multi[id]
		if l == nil {
			l = &linked{bytes: sys.Blocks * 512, links: uint64(sys.Nlink)}
			multi[id] = l
		}
		l.seen++
	}
	add(st)
	stack := []string{""}
	other := 0
walk:
	for len(stack) > 0 {
		rel := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s.outOfTime() {
			m.Complete = false
			break
		}
		ents, err := s.readDir(filepath.Join(root, rel))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.Complete = false
			if len(m.Unreadable) < maxExamples {
				m.Unreadable = append(m.Unreadable, cmp.Or(rel, "."))
			}
		}
		if s.outOfTime() {
			m.Complete = false
			break
		}
		var head, objects, refs bool
		inGit := slices.Contains(strings.Split(rel, "/"), ".git")
		for _, e := range ents {
			if s.outOfTime() {
				m.Complete = false
				break walk
			}
			name := e.Name()
			switch name {
			case "HEAD":
				head = !e.IsDir()
			case "objects":
				objects = e.IsDir()
			case "refs":
				refs = e.IsDir()
			case ".git":
				m.repos = append(m.repos, rel)
			}
			info, err := e.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				m.Complete = false
				continue
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				continue
			}
			if uint64(info.Sys().(*syscall.Stat_t).Dev) != dev {
				other++
				continue
			}
			path := filepath.Join(rel, name)
			if info.IsDir() {
				add(info)
				stack = append(stack, path)
				continue
			}
			if !before.IsZero() && !info.ModTime().Before(before) {
				continue
			}
			m.Files++
			add(info)
			if !inGit && info.Size() > mediaSize && precious[strings.ToLower(filepath.Ext(name))] {
				m.media = append(m.media, path)
			}
		}
		if head && objects && refs && !inGit && filepath.Base(rel) != ".git" {
			m.bare = append(m.bare, rel)
		}
	}
	for id, l := range multi {
		s.seen[id] = true
		if l.seen >= l.links {
			m.Bytes += l.bytes
		} else {
			m.SharedBytes += l.bytes
		}
	}
	if other > 0 {
		// Removing the folder could reach into it, so it is not proven safe.
		m.Reasons = append(m.Reasons, "holds another file system, which was not looked at")
	}
	return m
}

// settle turns doubts into the verdict: anything not proven is look first.
func settle(it *Item) {
	if len(it.Unreadable) > 0 {
		it.Reasons = append(it.Reasons, "some folders could not be read")
	} else if !it.Complete {
		it.Reasons = append(it.Reasons, "not fully looked at in time")
	}
	switch {
	case it.Verdict == Keep:
	case len(it.UsedBy) > 0:
		it.Verdict = InUse
	case len(it.Reasons) > 0:
		it.Verdict = LookFirst
	default:
		it.Verdict = CanGo
	}
}

// inUse marks the items a process uses, or says why that cannot be told.
func (s *scanner) inUse(items []*Item) {
	dirs := make([]string, len(items))
	for i, it := range items {
		dirs[i] = it.Path
	}
	if len(dirs) == 0 {
		return
	}
	used, err := s.cfg.Using(dirs)
	for _, it := range items {
		switch {
		case err != nil:
			it.Reasons = append(it.Reasons, "cannot tell whether a process uses it")
		case len(used.ByDir[it.Path]) > 0:
			it.UsedBy = used.ByDir[it.Path]
		case used.HiddenOur > 0:
			it.Reasons = append(it.Reasons, "some processes could not be read, one may use it")
		}
	}
}

type cache struct{ path, cost string }

const download = "the next install downloads it again"

func (s *scanner) caches() []cache {
	env, home := s.cfg.Env, s.cfg.Home
	at := func(key, def string) string { return cmp.Or(env(key), def) }
	xdg := at("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	under := func(dir string, rest ...string) string { return filepath.Join(append([]string{dir}, rest...)...) }
	gopath := cmp.Or(filepath.SplitList(env("GOPATH"))...)
	gopath = cmp.Or(gopath, under(home, "go"))
	list := []cache{
		{at("GOCACHE", under(xdg, "go-build")), "the next build compiles everything again"},
		{under(xdg, "go-build"), "the next build compiles everything again"},
		{at("GOMODCACHE", under(gopath, "pkg", "mod")), "the next build downloads the modules again"},
		{under(at("npm_config_cache", under(home, ".npm")), "_cacache"), download},
		{at("BUN_INSTALL_CACHE_DIR", under(at("BUN_INSTALL", under(home, ".bun")), "install", "cache")), download},
		{at("PIP_CACHE_DIR", under(xdg, "pip")), download},
		{at("UV_CACHE_DIR", under(xdg, "uv")), download},
		{at("YARN_CACHE_FOLDER", under(xdg, "yarn")), download},
		{under(xdg, "pnpm"), download},
		{at("npm_config_store_dir", under(at("XDG_DATA_HOME", under(home, ".local", "share")), "pnpm", "store")), download},
		{at("PLAYWRIGHT_BROWSERS_PATH", under(xdg, "ms-playwright")), "the browsers have to be installed again"},
		{at("PUPPETEER_CACHE_DIR", under(xdg, "puppeteer")), "the browsers are downloaded again"},
		{under(at("CARGO_HOME", under(home, ".cargo")), "registry"), "the next build downloads the crates again"},
	}
	ents, err := s.readDir(s.cfg.Tmp)
	if err != nil {
		s.note("%s could not be read: %v", s.cfg.Tmp, err)
	}
	for _, e := range ents {
		if e.IsDir() && bundle.MatchString(e.Name()) {
			list = append(list, cache{under(s.cfg.Tmp, e.Name()), "the next render bundles again"})
		}
	}
	var out []cache
	done := map[string]bool{}
	for _, c := range list {
		p := filepath.Clean(c.path)
		// An override naming the home folder or above is no cache to offer.
		if !filepath.IsAbs(p) || done[p] || p == "/" || p == home || strings.HasPrefix(home+"/", p+"/") {
			continue
		}
		done[p] = true
		st, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			s.note("%s could not be read: %v", p, err)
		case st.Mode()&fs.ModeSymlink != 0:
			s.note("%s is a link and was not followed", p)
		case st.IsDir():
			out = append(out, cache{p, c.cost})
		}
	}
	return out
}

func (s *scanner) rebuildable() []Item {
	var out []Item
	for _, c := range s.caches() {
		m := s.measure(c.path, time.Time{})
		m.Cost = c.cost
		out = append(out, m.Item)
	}
	s.inUse(pointers(out))
	return out
}

func pointers(items []Item) []*Item {
	out := make([]*Item, len(items))
	for i := range items {
		out[i] = &items[i]
	}
	return out
}

// subdirs lists the folders of dir, saying when it cannot.
func (s *scanner) subdirs(dir string) []string {
	ents, err := s.readDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.note("%s could not be read: %v", dir, err)
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func (s *scanner) scratch() []Item {
	live, liveErr := s.cfg.Live()
	var out []Item
	var numbered []bool
	root := filepath.Join(s.cfg.Tmp, fmt.Sprintf("claude-%d", s.cfg.UID))
	for _, project := range s.subdirs(root) {
		for _, name := range s.subdirs(filepath.Join(root, project)) {
			n := project == "s"
			if !n && (!sessionID.MatchString(name) || live.IDs[name]) {
				continue
			}
			out = append(out, Item{Path: filepath.Join(root, project, name)})
			numbered = append(numbered, n)
		}
	}
	// Use is asked first, so that looking inside is not taken for it.
	s.inUse(pointers(out))
	for i, it := range out {
		m := s.measure(it.Path, time.Time{})
		m.UsedBy, m.Reasons = it.UsedBy, append(it.Reasons, m.Reasons...)
		switch {
		case liveErr != nil:
			m.Reasons = append(m.Reasons, "cannot tell which sessions are running")
		case numbered[i] && live.Sessions > 0:
			m.Reasons = append(m.Reasons, "its name does not say whose it is, and sessions are running")
		case !numbered[i] && live.Unnamed > 0:
			m.Reasons = append(m.Reasons, "a running Claude session could not be identified")
		}
		s.inside(&m)
		out[i] = m.Item
	}
	return out
}

// inside looks for work that is nowhere else: unsaved git work, and media and
// documents.
func (s *scanner) inside(m *measured) {
	example := func(p string) {
		p = cmp.Or(p, ".")
		if len(m.Examples) < maxExamples && !slices.Contains(m.Examples, p) {
			m.Examples = append(m.Examples, p)
		}
	}
	why := func(reason string) {
		if !slices.Contains(m.Reasons, reason) {
			m.Reasons = append(m.Reasons, reason)
		}
	}
	slices.Sort(m.repos)
	for i, rel := range m.repos {
		if i == maxRepos {
			why(fmt.Sprintf("more than %d git checkouts, not all checked", maxRepos))
			break
		}
		for _, reason := range s.unsaved(filepath.Join(m.Path, rel)) {
			why(reason)
			example(rel)
		}
	}
	for _, rel := range m.bare {
		why("holds a bare git repository")
		example(rel)
	}
	slices.Sort(m.media)
	for _, p := range m.media {
		why("media or documents over 1 MB")
		example(p)
	}
}

// unsaved says why the checkout at dir holds work, or could not be asked.
func (s *scanner) unsaved(dir string) []string {
	at := []string{"-C", dir}
	// Named outright, so a broken .git cannot send git to a repo further up.
	if st, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && st.IsDir() {
		at = append(at, "--git-dir="+filepath.Join(dir, ".git"), "--work-tree="+dir)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(s.ctx, "git", append(slices.Clone(at),
			append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		cmd.WaitDelay = time.Second
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		return strings.TrimSpace(out.String()), err
	}
	failed := []string{"a git checkout that could not be checked"}
	config, err := run("config", "--list", "--show-scope", "--name-only")
	if err != nil {
		return failed
	}
	for line := range strings.Lines(config) {
		scope, key, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if (scope == "local" || scope == "worktree") &&
			(strings.HasPrefix(key, "filter.") || strings.HasPrefix(key, "include")) {
			return []string{"a git checkout whose config runs commands, so it was not checked"}
		}
	}
	var out []string
	if st, err := run("status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=all"); err != nil {
		return failed
	} else if st != "" {
		out = append(out, "uncommitted work in a git checkout")
	}
	if n, err := run("rev-list", "--count", "--all", "--not", "--remotes"); err != nil {
		return failed
	} else if n != "0" {
		out = append(out, "commits not pushed from a git checkout")
	}
	return out
}

func (s *scanner) worktrees() []Item {
	ws, notes := s.cfg.Worktrees()
	s.notes = append(s.notes, notes...)
	var out []Item
	done := map[string]bool{}
	for _, w := range ws {
		if w.Main || len(w.Blocks) > 0 || done[w.Path] {
			continue
		}
		done[w.Path] = true
		m := s.measure(w.Path, time.Time{})
		m.Cost = "the branch and its commits stay; remove it with hobb archive worktree"
		out = append(out, m.Item)
	}
	return out
}

// logs only counts: transcripts are the owner's history.
func (s *scanner) logs() []Item {
	var out []Item
	for _, dir := range []string{
		filepath.Join(cmp.Or(s.cfg.Env("CLAUDE_CONFIG_DIR"), filepath.Join(s.cfg.Home, ".claude")), "projects"),
		filepath.Join(cmp.Or(s.cfg.Env("CODEX_HOME"), filepath.Join(s.cfg.Home, ".codex")), "sessions"),
	} {
		if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
			continue
		}
		m := s.measure(dir, s.cfg.Now.Add(-logAge))
		if m.Files == 0 && m.Complete {
			continue
		}
		m.Verdict = Keep
		m.Reasons = []string{"files older than 30 days; your conversation history: keep unless you are sure"}
		out = append(out, m.Item)
	}
	return out
}

// Scan reads what cfg names and never changes it.
func Scan(cfg Config) Report {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Budget)
	defer cancel()
	s := &scanner{cfg: cfg, ctx: ctx, clock: clock, deadline: clock().Add(cfg.Budget), seen: map[inode]bool{}}
	r := Report{}
	// In this order for the time limit: what needs looking inside comes first.
	for _, g := range []struct {
		name  string
		items func() []Item
	}{{"scratch of ended sessions", s.scratch}, {"worktrees", s.worktrees}, {"rebuildable", s.rebuildable}, {"logs", s.logs}} {
		group := Group{Name: g.name, Complete: true, Items: []Item{}}
		for _, it := range g.items() {
			settle(&it)
			group.TotalBytes += it.Bytes
			if it.Verdict == CanGo {
				group.CanGoBytes += it.Bytes
			}
			group.Complete = group.Complete && it.Complete
			group.Items = append(group.Items, it)
		}
		slices.SortFunc(group.Items, byteOrder)
		r.Groups = append(r.Groups, group)
	}
	slices.SortStableFunc(r.Groups, func(a, b Group) int { return cmp.Compare(b.TotalBytes, a.TotalBytes) })
	r.Notes = s.notes
	r.DurationMs = time.Since(start).Milliseconds()
	return r
}
