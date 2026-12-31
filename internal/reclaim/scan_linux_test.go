package reclaim_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/archive"
	"github.com/Erioluwa-dev/hobb/internal/reclaim"
)

const (
	ended = "11111111-1111-1111-1111-111111111111"
	live  = "22222222-2222-2222-2222-222222222222"
)

type box struct {
	t                 *testing.T
	home, tmp, claude string
	cfg               reclaim.Config
}

func newBox(t *testing.T) *box {
	t.Setenv("HOBB_HOME", t.TempDir())
	b := &box{t: t, home: t.TempDir(), tmp: t.TempDir()}
	b.claude = filepath.Join(b.tmp, "claude-7")
	b.cfg = reclaim.Config{
		Home: b.home, Tmp: b.tmp, UID: 7, Budget: time.Minute, Now: time.Now(),
		Env:   func(string) string { return "" },
		Using: func([]string) (activity.UsingResult, error) { return activity.UsingResult{}, nil },
		Live: func() (reclaim.Live, error) {
			return reclaim.Live{IDs: map[string]bool{live: true}, Sessions: 1}, nil
		},
		Worktrees: func() ([]archive.Worktree, []string) { return nil, nil },
	}
	return b
}

func (b *box) write(path string, size int) string {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		b.t.Fatal(err)
	}
	return path
}

func (b *box) scratch(id string, rel string) string {
	return filepath.Join(b.claude, "-p", id, rel)
}

func (b *box) scan() reclaim.Report {
	b.t.Helper()
	return reclaim.Scan(b.cfg)
}

func find(r reclaim.Report, group, path string) (reclaim.Item, bool) {
	for _, g := range r.Groups {
		if g.Name != group {
			continue
		}
		for _, it := range g.Items {
			if it.Path == path {
				return it, true
			}
		}
	}
	return reclaim.Item{}, false
}

func (b *box) item(r reclaim.Report, group, path string) reclaim.Item {
	b.t.Helper()
	it, ok := find(r, group, path)
	if !ok {
		b.t.Fatalf("%s: no %s in %+v", group, path, r.Groups)
	}
	return it
}

const scratch = "scratch of ended sessions"

func TestOnlyEndedSessionsAreListed(t *testing.T) {
	b := newBox(t)
	b.write(b.scratch(ended, "scratchpad/a.txt"), 5000)
	b.write(b.scratch(live, "scratchpad/a.txt"), 5000)
	r := b.scan()
	it := b.item(r, scratch, filepath.Join(b.claude, "-p", ended))
	if it.Verdict != reclaim.CanGo || it.Bytes < 5000 || !it.Complete {
		t.Errorf("%+v", it)
	}
	if _, ok := find(r, scratch, filepath.Join(b.claude, "-p", live)); ok {
		t.Error("a live session's folder is listed")
	}
}

func TestAFolderAProcessUsesIsInUse(t *testing.T) {
	b := newBox(t)
	b.write(b.scratch(ended, "a.txt"), 10)
	dir := filepath.Join(b.claude, "-p", ended)
	b.cfg.Using = func([]string) (activity.UsingResult, error) {
		return activity.UsingResult{ByDir: map[string][]string{dir: {"sh (pid 3)"}}}, nil
	}
	if it := b.item(b.scan(), scratch, dir); it.Verdict != reclaim.InUse || len(it.UsedBy) != 1 {
		t.Errorf("%+v", it)
	}
}

func TestUnsureWhatIsUsedOrLiveIsLookFirst(t *testing.T) {
	for name, change := range map[string]func(*box){
		"hidden process": func(b *box) {
			b.cfg.Using = func([]string) (activity.UsingResult, error) { return activity.UsingResult{HiddenOur: 1}, nil }
		},
		"no process list": func(b *box) {
			b.cfg.Using = func([]string) (activity.UsingResult, error) { return activity.UsingResult{}, errors.New("no") }
		},
		"no session list": func(b *box) {
			b.cfg.Live = func() (reclaim.Live, error) { return reclaim.Live{}, errors.New("no") }
		},
		"unnamed session": func(b *box) {
			b.cfg.Live = func() (reclaim.Live, error) { return reclaim.Live{Sessions: 1, Unnamed: 1}, nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			change(b)
			b.write(b.scratch(ended, "a.txt"), 10)
			if it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended)); it.Verdict != reclaim.LookFirst || len(it.Reasons) == 0 {
				t.Errorf("%+v", it)
			}
		})
	}
}

func TestNumberedFoldersNameNoSession(t *testing.T) {
	b := newBox(t)
	b.write(filepath.Join(b.claude, "s", "123", "scratchpad", "a.txt"), 10)
	dir := filepath.Join(b.claude, "s", "123")
	if it := b.item(b.scan(), scratch, dir); it.Verdict != reclaim.LookFirst {
		t.Errorf("with a live session: %+v", it)
	}
	b.cfg.Live = func() (reclaim.Live, error) { return reclaim.Live{}, nil }
	if it := b.item(b.scan(), scratch, dir); it.Verdict != reclaim.CanGo {
		t.Errorf("with none: %+v", it)
	}
}

func (b *box) git(dir string, args ...string) {
	b.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+b.home, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestUnsavedGitWorkIsLookFirst(t *testing.T) {
	b := newBox(t)
	dir := filepath.Join(b.claude, "-p", ended)
	repo := filepath.Join(dir, "scratchpad", "repo")
	b.write(filepath.Join(repo, "a.txt"), 10)
	b.git(repo, "init", "-q")
	verdict := func() reclaim.Item { return b.item(b.scan(), scratch, dir) }
	if it := verdict(); it.Verdict != reclaim.LookFirst || !strings.Contains(strings.Join(it.Reasons, ";"), "uncommitted") {
		t.Errorf("untracked file: %+v", it)
	}
	b.git(repo, "add", ".")
	b.git(repo, "commit", "-qm", "a")
	if it := verdict(); it.Verdict != reclaim.LookFirst || !strings.Contains(strings.Join(it.Reasons, ";"), "not pushed") || !slices.Contains(it.Examples, "scratchpad/repo") {
		t.Errorf("no remote: %+v", it)
	}
	b.git(repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if it := verdict(); it.Verdict != reclaim.CanGo {
		t.Errorf("clean and pushed: %+v", it)
	}
	// Status would run this filter, so the checkout is not asked.
	ran := filepath.Join(b.home, "ran")
	b.git(repo, "config", "filter.x.clean", "touch "+ran+"; cat")
	b.write(filepath.Join(repo, ".git", "info", "attributes"), 0)
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.write(filepath.Join(repo, "a.txt"), 11)
	if it := verdict(); it.Verdict != reclaim.LookFirst {
		t.Errorf("config that runs commands: %+v", it)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("looking ran a command from the checkout's config")
	}
}

func TestMediaAndDocumentsAreLookFirst(t *testing.T) {
	b := newBox(t)
	for _, n := range []string{"a.mp4", "b.PDF", "c.blend", "d.wav"} {
		b.write(b.scratch(ended, n), 1<<20+1)
	}
	b.write(b.scratch(ended, "small.mp4"), 100)
	it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended))
	if it.Verdict != reclaim.LookFirst || len(it.Examples) != 3 || slices.Contains(it.Examples, "small.mp4") {
		t.Errorf("%+v", it)
	}
}

func TestSymlinksAreNotFollowedOrCounted(t *testing.T) {
	b := newBox(t)
	outside := t.TempDir()
	b.write(filepath.Join(outside, "film.mp4"), 4<<20)
	b.write(b.scratch(ended, "a.txt"), 10)
	if err := os.Symlink(outside, b.scratch(ended, "out")); err != nil {
		t.Fatal(err)
	}
	it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended))
	if it.Verdict != reclaim.CanGo || it.Bytes > 1<<20 || it.Files != 1 {
		t.Errorf("%+v", it)
	}
}

func TestHardlinksCountOnceAndBytesLinkedElsewhereAreNotFreed(t *testing.T) {
	b := newBox(t)
	one := b.write(b.scratch(ended, "one"), 1<<20)
	if err := os.Link(one, b.scratch(ended, "two")); err != nil {
		t.Fatal(err)
	}
	store := b.write(filepath.Join(b.home, ".bun", "install", "cache", "pkg"), 2<<20)
	if err := os.Link(store, filepath.Join(b.home, "project-file")); err != nil {
		t.Fatal(err)
	}
	r := b.scan()
	if it := b.item(r, scratch, filepath.Join(b.claude, "-p", ended)); it.Bytes < 1<<20 || it.Bytes >= 2<<20 || it.SharedBytes != 0 {
		t.Errorf("twice linked inside: %+v", it)
	}
	if it := b.item(r, "rebuildable", filepath.Dir(store)); it.Bytes >= 1<<20 || it.SharedBytes < 2<<20 {
		t.Errorf("linked outside: %+v", it)
	}
}

func TestSizesAreBlocksNotLength(t *testing.T) {
	b := newBox(t)
	p := b.write(b.scratch(ended, "sparse"), 0)
	if err := os.Truncate(p, 1<<30); err != nil {
		t.Fatal(err)
	}
	if it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended)); it.Bytes > 1<<20 {
		t.Errorf("%+v", it)
	}
}

func TestUnreadableFoldersAreSaid(t *testing.T) {
	b := newBox(t)
	b.write(b.scratch(ended, "locked/a"), 10)
	b.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		if filepath.Base(p) == "locked" {
			return nil, fs.ErrPermission
		}
		return os.ReadDir(p)
	}
	it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended))
	if it.Verdict != reclaim.LookFirst || it.Complete || !slices.Contains(it.Unreadable, "locked") {
		t.Errorf("%+v", it)
	}
}

func TestOutOfTimeSaysWhatIsIncomplete(t *testing.T) {
	b := newBox(t)
	b.write(b.scratch(ended, "slow/a"), 10)
	b.write(filepath.Join(b.home, ".npm", "_cacache", "x"), 10)
	b.cfg.Budget = 100 * time.Millisecond
	b.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		if filepath.Base(p) == "slow" {
			time.Sleep(200 * time.Millisecond)
		}
		return os.ReadDir(p)
	}
	r := b.scan()
	for group, path := range map[string]string{scratch: filepath.Join(b.claude, "-p", ended), "rebuildable": filepath.Join(b.home, ".npm", "_cacache")} {
		if it := b.item(r, group, path); it.Complete || it.Verdict == reclaim.CanGo {
			t.Errorf("%+v", it)
		}
	}
	for _, g := range r.Groups {
		if len(g.Items) > 0 && g.Complete {
			t.Errorf("group %s claims a whole total", g.Name)
		}
	}
}

func TestDeadlineCountsAfterReadDirEvenIfTimerLags(t *testing.T) {
	b := newBox(t)
	if err := os.MkdirAll(b.scratch(ended, "slow"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.cfg.Budget = 100 * time.Millisecond
	now := time.Now()
	b.cfg.Clock = func() time.Time { return now }
	b.cfg.ReadDir = func(p string) ([]fs.DirEntry, error) {
		if filepath.Base(p) == "slow" {
			now = now.Add(200 * time.Millisecond)
		}
		return os.ReadDir(p)
	}
	it := b.item(b.scan(), scratch, filepath.Join(b.claude, "-p", ended))
	if it.Complete || it.Verdict == reclaim.CanGo {
		t.Errorf("%+v", it)
	}
}

func TestCachesFollowTheirEnvOverrides(t *testing.T) {
	b := newBox(t)
	other := t.TempDir()
	env := map[string]string{"GOCACHE": filepath.Join(other, "go"), "GOMODCACHE": filepath.Join(other, "mod"),
		"CARGO_HOME": filepath.Join(other, "cargo"), "XDG_CACHE_HOME": filepath.Join(other, "xdg"),
		// Never offered: it holds the home folder.
		"PIP_CACHE_DIR": filepath.Dir(b.home)}
	b.cfg.Env = func(k string) string { return env[k] }
	want := []string{env["GOCACHE"], env["GOMODCACHE"], filepath.Join(env["CARGO_HOME"], "registry"), filepath.Join(env["XDG_CACHE_HOME"], "uv")}
	for _, d := range want {
		b.write(filepath.Join(d, "f"), 10)
	}
	bundle := filepath.Join(b.tmp, "remotion-webpack-bundle-Ab12Cd")
	b.write(filepath.Join(bundle, "f"), 10)
	b.write(filepath.Join(b.tmp, "remotion-webpack-bundle-mine-keep", "f"), 10)
	r := b.scan()
	for _, d := range append(want, bundle) {
		if it := b.item(r, "rebuildable", d); it.Verdict != reclaim.CanGo || it.Cost == "" {
			t.Errorf("%+v", it)
		}
	}
	for _, g := range r.Groups {
		for _, it := range g.Items {
			if g.Name == "rebuildable" && !slices.Contains(append(want, bundle), it.Path) {
				t.Errorf("offered %s", it.Path)
			}
		}
	}
}

func TestWorktreesThatCanGoAreListed(t *testing.T) {
	b := newBox(t)
	gone, kept := t.TempDir(), t.TempDir()
	b.write(filepath.Join(gone, "a"), 10)
	b.cfg.Worktrees = func() ([]archive.Worktree, []string) {
		return []archive.Worktree{{Path: gone, Branch: "x"}, {Path: kept, Blocks: []string{"1 uncommitted files"}}, {Path: t.TempDir(), Main: true}}, []string{"not all checked"}
	}
	r := b.scan()
	if it := b.item(r, "worktrees", gone); it.Verdict != reclaim.CanGo {
		t.Errorf("%+v", it)
	}
	for _, g := range r.Groups {
		if g.Name == "worktrees" && len(g.Items) != 1 {
			t.Errorf("%+v", g.Items)
		}
	}
	if !slices.Contains(r.Notes, "not all checked") {
		t.Errorf("%v", r.Notes)
	}
}

func TestOldLogsAreOnlyCounted(t *testing.T) {
	b := newBox(t)
	dir := filepath.Join(b.home, ".claude", "projects")
	old := b.write(filepath.Join(dir, "-p", "a.jsonl"), 5000)
	b.write(filepath.Join(dir, "-p", "new.jsonl"), 5000)
	then := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	it := b.item(b.scan(), "logs", dir)
	if it.Verdict != reclaim.Keep || it.Files != 1 || !strings.Contains(strings.Join(it.Reasons, ";"), "conversation history") {
		t.Errorf("%+v", it)
	}
}
