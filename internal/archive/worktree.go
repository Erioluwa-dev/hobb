// Package archive decides whether a git worktree can go, and removes it
// without ever forcing git. The branch and its commits always stay.
package archive

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/home"
)

type Ignored struct {
	Path   string    `json:"path"`
	Files  int       `json:"files"`
	Bytes  int64     `json:"bytes"`
	Newest time.Time `json:"newest"`
}

func (g Ignored) String() string {
	if g.Files <= 1 {
		return fmt.Sprintf("%s (%s)", g.Path, HumanSize(g.Bytes))
	}
	return fmt.Sprintf("%s (%d files, %s)", g.Path, g.Files, HumanSize(g.Bytes))
}

type Worktree struct {
	Path       string    `json:"path"`
	Project    string    `json:"project"`
	Branch     string    `json:"branch"` // empty when detached
	Main       bool      `json:"main"`
	LastCommit time.Time `json:"last_commit"`
	UsedBy     []string  `json:"used_by"`
	// UncheckedOther counts processes of other users that could not be checked.
	UncheckedOther int `json:"unchecked_other_processes,omitempty"`
	// Ignored is every non-rebuildable ignored entry git does not keep.
	Ignored []Ignored `json:"ignored,omitempty"`
	// Blocks is every reason not to remove it; empty means it can go.
	Blocks []string `json:"blocks"`
	// Freed is what removing it would free; -1 when not measured.
	Freed int64 `json:"freed_bytes"`
}

// rebuildable ignored folders come back from an install or a build.
func rebuildable(root, name string) bool {
	p := filepath.Join(root, name)
	st, err := os.Lstat(p)
	if err != nil || !st.IsDir() {
		return false
	}
	hasFile := func(dir, file string) bool {
		st, err := os.Lstat(filepath.Join(dir, file))
		return err == nil && st.Mode().IsRegular()
	}
	hasDir := func(dir, sub string) bool {
		st, err := os.Lstat(filepath.Join(dir, sub))
		return err == nil && st.IsDir()
	}
	switch filepath.Base(name) {
	case "__pycache__", ".pytest_cache", ".turbo":
		return true
	case "node_modules":
		return hasFile(filepath.Dir(p), "package.json")
	case ".venv", "venv":
		return hasFile(p, "pyvenv.cfg")
	case "target":
		return hasFile(p, "CACHEDIR.TAG")
	case ".next":
		return hasFile(p, "BUILD_ID") || hasDir(p, "cache")
	}
	return false
}

// Using is replaceable: whether every process of this user can be read depends
// on the machine, and tests must not.
var Using = activity.Using

// maxInspecting bounds how many worktrees are checked at once.
const maxInspecting = 4

// Inspect looks at every worktree of the repo holding dir.
func Inspect(dir string) ([]Worktree, error) {
	entries, err := gitinfo.Worktrees(dir)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.Path
	}
	used, err := Using(paths)
	if err != nil {
		return nil, err
	}
	out := make([]Worktree, len(entries))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxInspecting)
	for i, e := range entries {
		w := &out[i]
		*w = Worktree{
			Path: e.Path, Project: entries[0].Path, Branch: e.Branch, Main: i == 0,
			UsedBy: used.ByDir[e.Path], UncheckedOther: used.HiddenOther,
			Blocks: []string{}, Freed: -1,
		}
		if w.UsedBy == nil {
			w.UsedBy = []string{}
		}
		for _, o := range entries {
			if strings.HasPrefix(o.Path, e.Path+string(filepath.Separator)) {
				w.block("holds another worktree (%s)", o.Path)
			}
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			w.inspect(used.HiddenOur)
		}()
	}
	wg.Wait()
	return out, nil
}

func (w *Worktree) block(format string, a ...any) {
	w.Blocks = append(w.Blocks, fmt.Sprintf(format, a...))
}

func countProcesses(n int) string {
	if n == 1 {
		return "1 process"
	}
	return fmt.Sprintf("%d processes", n)
}

func (w *Worktree) inspect(hiddenOur int) {
	if w.Main {
		w.block("main checkout")
	}
	if n := len(w.UsedBy); n > 0 {
		w.block("in use by %s", strings.Join(w.UsedBy[:min(n, 4)], ", "))
	}
	if hiddenOur > 0 {
		w.block("%s of this user could not be read", countProcesses(hiddenOur))
	}
	if _, err := os.Stat(w.Path); err != nil {
		w.block("folder is missing; `git worktree prune` clears the entry")
		return
	}
	if s, err := git(w.Path, "log", "-1", "--format=%ct"); err == nil {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			w.LastCommit = time.Unix(n, 0)
		}
	}
	gitDir, err := git(w.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		w.block("%v", err)
		return
	}
	for _, op := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"} {
		if _, err := os.Stat(filepath.Join(gitDir, op)); err == nil {
			w.block("a git operation is unfinished (%s)", op)
		}
	}
	if _, err := os.Stat(filepath.Join(gitDir, "locked")); err == nil && !w.Main {
		w.block("locked with `git worktree lock`")
	}
	if w.Branch == "" {
		refs, err := git(w.Path, "for-each-ref", "--count=1", "--contains", "HEAD", "refs/heads", "refs/remotes", "refs/tags")
		if err != nil {
			w.block("%v", err)
		} else if refs == "" {
			w.block("its commits are on no branch and would be lost")
		}
	}
	st, err := git(w.Path, "status", "--porcelain", "-z", "--ignored")
	if err != nil {
		w.block("%v", err)
		return
	}
	changed := 0
	for f := range strings.SplitSeq(st, "\x00") {
		switch {
		case f == "":
		case strings.HasPrefix(f, "!! "):
			if name := strings.TrimSuffix(f[3:], "/"); !rebuildable(w.Path, name) {
				g, err := measureIgnored(w.Path, name)
				if err != nil {
					w.block("cannot tell what is in %s: %v", name, err)
				}
				w.Ignored = append(w.Ignored, g)
			}
		default:
			changed++
		}
	}
	if changed > 0 {
		w.block("%d uncommitted files", changed)
	}
	if len(w.Ignored) > 0 {
		slices.SortFunc(w.Ignored, func(a, b Ignored) int { return strings.Compare(a.Path, b.Path) })
		w.block("%s", ignoredBlock(w.Ignored))
	}
}

func measureIgnored(root, rel string) (Ignored, error) {
	g := Ignored{Path: rel}
	p := filepath.Join(root, rel)
	info, err := os.Lstat(p)
	if err != nil {
		g.Files = 1
		return g, err
	}
	if !info.IsDir() {
		return Ignored{Path: rel, Files: 1, Bytes: info.Size(), Newest: info.ModTime()}, nil
	}
	g.Newest = info.ModTime()
	var unread error
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				unread = err
			}
			return nil
		}
		st, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // deleted while looking
		}
		if err != nil {
			unread = err
		} else {
			if st.ModTime().After(g.Newest) {
				g.Newest = st.ModTime()
			}
			if !d.IsDir() {
				g.Bytes += st.Size()
			}
		}
		if !d.IsDir() {
			g.Files++
		}
		return nil
	})
	return g, unread
}

func ignoredBlock(list []Ignored) string {
	var files int
	var total int64
	names := make([]string, 0, min(len(list), 4))
	for i, g := range list {
		files += g.Files
		total += g.Bytes
		if i < 4 {
			names = append(names, g.Path)
		}
	}
	noun := "files"
	if files == 1 {
		noun = "file"
	}
	shown := strings.Join(names, ", ")
	if extra := len(list) - len(names); extra > 0 {
		shown = fmt.Sprintf("%s, +%d more", shown, extra)
	}
	return fmt.Sprintf("%d ignored %s (%s) git does not keep (%s)", files, noun, HumanSize(total), shown)
}

// HumanSize formats a byte count in binary units from B up to GB.
func HumanSize(b int64) string {
	const (
		kb = 1 << 10
		mb = 1 << 20
		gb = 1 << 30
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/gb)
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/mb)
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// BlocksWithoutIgnored returns every block other than the ignored-files block.
func (w Worktree) BlocksWithoutIgnored() []string {
	if len(w.Ignored) == 0 {
		return w.Blocks
	}
	want := ignoredBlock(w.Ignored)
	out := make([]string, 0, len(w.Blocks))
	for _, b := range w.Blocks {
		if b != want {
			out = append(out, b)
		}
	}
	return out
}

// Remove checks the worktree once more and removes it.
func Remove(path string) error {
	return remove(path, func(w Worktree) error {
		if len(w.Blocks) > 0 {
			return errors.New(strings.Join(w.Blocks, "; "))
		}
		return nil
	})
}

// planLife is how long a shown plan can be acted on.
const planLife = time.Hour

type discardPlan struct {
	At      time.Time `json:"at"`
	Ignored []Ignored `json:"ignored"`
}

// planKey tells a worktree from a later one at the same path by its .git file,
// which git writes when it makes the worktree.
func planKey(worktree string) string {
	st, err := os.Lstat(filepath.Join(worktree, ".git"))
	if err != nil {
		return worktree
	}
	return worktree + " " + st.ModTime().UTC().Format(time.RFC3339Nano)
}

// SaveDiscardPlan records the ignored entries a plan showed for worktree, so a
// separate `--discard-ignored --yes` run can refuse if the ignored set grew.
func SaveDiscardPlan(worktree string, list []Ignored) error {
	plans, file, err := loadDiscardPlans()
	if err != nil {
		return err
	}
	plans[planKey(worktree)] = discardPlan{time.Now(), list}
	return writeDiscardPlans(file, plans)
}

// TakeDiscardPlan returns the plan last shown for worktree, if it is recent,
// and forgets it: each plan is good for one try.
func TakeDiscardPlan(worktree string) ([]Ignored, bool, error) {
	plans, file, err := loadDiscardPlans()
	if err != nil {
		return nil, false, err
	}
	p, ok := plans[planKey(worktree)]
	if !ok {
		return nil, false, nil
	}
	delete(plans, planKey(worktree))
	return p.Ignored, true, writeDiscardPlans(file, plans)
}

// loadDiscardPlans leaves out the plans that are too old, or from the future.
func loadDiscardPlans() (map[string]discardPlan, string, error) {
	file, err := home.File("archive-plans.json")
	if err != nil {
		return nil, "", err
	}
	plans := map[string]discardPlan{}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return plans, file, nil
	}
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(b, &plans); err != nil {
		return nil, "", fmt.Errorf("%s: %w", file, err)
	}
	maps.DeleteFunc(plans, func(_ string, p discardPlan) bool {
		age := time.Since(p.At)
		return age < 0 || age > planLife
	})
	return plans, file, nil
}

// writeDiscardPlans keeps the names of private files from other users.
func writeDiscardPlans(file string, plans map[string]discardPlan) error {
	b, err := json.MarshalIndent(plans, "", "  ")
	if err != nil {
		return err
	}
	return home.Write(file, b)
}

// CheckIgnoredDidNotGrow returns an error if current contains a path not in
// allowed, or more files, more bytes, or a newer modification time than allowed.
func CheckIgnoredDidNotGrow(current, allowed []Ignored) error {
	plan := make(map[string]Ignored, len(allowed))
	for _, g := range allowed {
		plan[g.Path] = g
	}
	for _, g := range current {
		old, ok := plan[g.Path]
		if !ok || g.Files > old.Files || g.Bytes > old.Bytes || (!old.Newest.IsZero() && g.Newest.After(old.Newest)) {
			return fmt.Errorf("ignored files grew since the plan (%s); re-run without --yes to review", g)
		}
	}
	return nil
}

// RemoveDiscardingIgnored checks the worktree once more, refuses if any other
// block applies or if the ignored set grew beyond allowed, and removes it. Git
// deletes the ignored files itself, after its own check for uncommitted work,
// so a refusal has lost nothing.
func RemoveDiscardingIgnored(path string, allowed []Ignored) error {
	return remove(path, func(w Worktree) error {
		if blocks := w.BlocksWithoutIgnored(); len(blocks) > 0 {
			return errors.New(strings.Join(blocks, "; "))
		}
		return CheckIgnoredDidNotGrow(w.Ignored, allowed)
	})
}

// remove checks the worktree, moves it aside, checks again and only then lets
// git delete it. Once it is aside no program can find it by its path, so what is
// written between the first check and the move is still seen, and moved back.
func remove(path string, check func(Worktree) error) error {
	w, err := Find(path)
	if err != nil {
		return err
	}
	if err := check(w); err != nil {
		return err
	}
	aside := filepath.Join(filepath.Dir(w.Path), "."+filepath.Base(w.Path)+".removing-"+rand.Text()[:8])
	if _, err := git(w.Project, "worktree", "move", "--", w.Path, aside); err != nil {
		return err
	}
	moved, err := Find(aside)
	if err == nil {
		err = check(moved)
	}
	if err == nil {
		_, err = git(w.Project, "worktree", "remove", "--", aside)
	}
	if err != nil {
		if _, back := git(w.Project, "worktree", "move", "--", aside, w.Path); back != nil {
			return errors.Join(err, fmt.Errorf("it is now at %s: %w", aside, back))
		}
	}
	return err
}

// Find returns the worktree whose root is path.
func Find(path string) (Worktree, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Worktree{}, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	all, err := Inspect(abs)
	if err != nil {
		return Worktree{}, err
	}
	for _, w := range all {
		if w.Path == abs {
			return w, nil
		}
	}
	return Worktree{}, fmt.Errorf("%s is not the root of a git worktree", abs)
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	// Looking must not take the index lock an agent may need.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimRight(out.String(), "\n"), nil
}
