package disk

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func id(n uint64) FileID { return FileID{Volume: 7, Index: n} }

func TestAccountHardlinkInsideOneWorktreeIsUniqueOnce(t *testing.T) {
	per, total := Account(2, []File{
		{Worktree: 0, Size: 100, ID: id(1), Links: 2},
		{Worktree: 0, Size: 100, ID: id(1), Links: 2},
		{Worktree: 1, Size: 5, ID: id(2), Links: 1},
	})
	if per[0].Total != 100 || per[0].Unique != 100 || per[0].Shared != 0 {
		t.Fatalf("worktree 0 %+v", per[0])
	}
	if total != 105 {
		t.Fatalf("project total %d, want 105", total)
	}
}

func TestAccountHardlinkAcrossWorktreesIsSharedInBothOnceInTotal(t *testing.T) {
	per, total := Account(2, []File{
		{Worktree: 0, Size: 100, ID: id(1), Links: 2, Cat: NodeModules},
		{Worktree: 1, Size: 100, ID: id(1), Links: 2, Cat: NodeModules},
	})
	for i, u := range per {
		if u.Total != 100 || u.Shared != 100 || u.Unique != 0 || u.NodeModules != 100 {
			t.Fatalf("worktree %d %+v", i, u)
		}
	}
	if total != 100 {
		t.Fatalf("project total %d, want 100", total)
	}
}

func TestAccountLinkOutsideEveryWorktreeIsShared(t *testing.T) {
	per, total := Account(1, []File{{Worktree: 0, Size: 40, ID: id(1), Links: 2}})
	if per[0].Shared != 40 || per[0].Unique != 0 || total != 40 {
		t.Fatalf("%+v total %d", per[0], total)
	}
}

func TestAccountUnknownIdentityCountsAsUnlinked(t *testing.T) {
	per, total := Account(1, []File{{Worktree: 0, Size: 9}, {Worktree: 0, Size: 9}})
	if per[0].Unique != 18 || total != 18 {
		t.Fatalf("%+v total %d", per[0], total)
	}
}

func TestChildCategory(t *testing.T) {
	cases := []struct {
		parent Category
		atRoot bool
		name   string
		want   Category
	}{
		{Rest, true, ".git", Git},
		{Rest, false, ".git", Rest},
		{Rest, false, "node_modules", NodeModules},
		{Rest, true, ".next", BuildCache},
		{Rest, false, "target", BuildCache},
		{NodeModules, false, "dist", NodeModules},
		{BuildCache, false, "node_modules", BuildCache},
		{Rest, true, "src", Rest},
	}
	for _, c := range cases {
		if got := childCategory(c.parent, c.atRoot, c.name); got != c.want {
			t.Errorf("childCategory(%v, %v, %q) = %v, want %v", c.parent, c.atRoot, c.name, got, c.want)
		}
	}
}

func write(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(from, to); err != nil {
		t.Fatalf("hardlink: %v", err)
	}
}

type tree struct {
	main, linked, outside string
	project               Project
}

// newTree lays out a main worktree with a linked worktree nested inside it,
// as agent tools do, plus a directory outside both.
func newTree(t *testing.T) tree {
	t.Helper()
	root := t.TempDir()
	tr := tree{
		main:    filepath.Join(root, "proj"),
		outside: filepath.Join(root, "store"),
	}
	tr.linked = filepath.Join(tr.main, ".worktrees", "feat")
	write(t, filepath.Join(tr.main, "src", "a.ts"), 1000)
	write(t, filepath.Join(tr.main, ".git", "objects", "pack"), 300)
	write(t, filepath.Join(tr.main, "node_modules", "lib", "dist", "x.js"), 200)
	write(t, filepath.Join(tr.main, ".next", "cache.bin"), 50)
	link(t, filepath.Join(tr.main, "src", "a.ts"), filepath.Join(tr.main, "src", "a-copy.ts"))
	write(t, filepath.Join(tr.linked, "b.ts"), 70)
	write(t, filepath.Join(tr.linked, "node_modules", "dep.js"), 400)
	link(t, filepath.Join(tr.linked, "node_modules", "dep.js"), filepath.Join(tr.main, "node_modules", "dep.js"))
	write(t, filepath.Join(tr.outside, "pkg.js"), 25)
	link(t, filepath.Join(tr.outside, "pkg.js"), filepath.Join(tr.linked, "node_modules", "pkg.js"))
	tr.project = Project{Root: tr.main, Worktrees: []Worktree{{tr.main, "main"}, {tr.linked, "feat"}}}
	return tr
}

func scan(t *testing.T, p Project, cacheDir string) (ProjectUsage, Stats, []string) {
	t.Helper()
	var warnings []string
	u, s := Scan(p, Options{CacheDir: cacheDir, Workers: 3, Warn: func(w string) { warnings = append(warnings, w) }})
	return u, s, warnings
}

func TestScanAccountsRealHardlinksAndSkipsNestedWorktree(t *testing.T) {
	tr := newTree(t)
	u, s, warns := scan(t, tr.project, "")
	if len(warns) != 0 {
		t.Fatalf("warnings %v", warns)
	}
	m, l := u.Worktrees[0].Usage, u.Worktrees[1].Usage
	want := Usage{Total: 1950, Unique: 1550, Shared: 400, NodeModules: 600, BuildCaches: 50, Git: 300, Rest: 1000}
	if m != want {
		t.Errorf("main %+v\nwant %+v", m, want)
	}
	want = Usage{Total: 495, Unique: 70, Shared: 425, NodeModules: 425, Rest: 70}
	if l != want {
		t.Errorf("linked %+v\nwant %+v", l, want)
	}
	if u.Total != 1000+300+200+50+400+70+25 {
		t.Errorf("project total %d", u.Total)
	}
	if s.Files != 9 || s.Lookups != 9 || s.CacheHits != 0 {
		t.Errorf("stats %+v", s)
	}
}

func TestScanDoesNotFollowJunctionOrSymlink(t *testing.T) {
	tr := newTree(t)
	big := filepath.Join(t.TempDir(), "big")
	write(t, filepath.Join(big, "huge.bin"), 5000)
	junction := filepath.Join(tr.main, "junction")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, big).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v %s", err, out)
		}
	}
	symlinked := false
	if err := os.Symlink(big, filepath.Join(tr.main, "dirlink")); err == nil {
		symlinked = true
	} else if runtime.GOOS != "windows" {
		t.Fatal(err) // only Windows asks for a privilege
	}
	if err := os.Symlink(filepath.Join(big, "huge.bin"), filepath.Join(tr.main, "filelink")); err == nil {
		symlinked = true
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	u, _, warns := scan(t, tr.project, "")
	if len(warns) != 0 {
		t.Fatalf("warnings %v", warns)
	}
	if got := u.Worktrees[0].Total; got != 1950 {
		t.Fatalf("main total %d, want 1950: a link was followed (symlinks created: %v)", got, symlinked)
	}
}

func TestScanUnreadableDirIsWarningAndSkipped(t *testing.T) {
	tr := newTree(t)
	p := tr.project
	p.Worktrees = append(p.Worktrees, Worktree{Path: filepath.Join(tr.main, "gone"), Branch: "x"})
	u, s, warns := scan(t, p, "")
	if s.Skipped != 1 || len(warns) != 1 || !strings.Contains(warns[0], "gone") {
		t.Fatalf("skipped %d warnings %v", s.Skipped, warns)
	}
	if u.Worktrees[0].Total != 1950 {
		t.Fatalf("other worktrees must still be measured: %+v", u.Worktrees[0])
	}
}

func windowsCacheOnly(t *testing.T) {
	t.Helper()
	if listingHasIdentity {
		t.Skip("only Windows caches identities")
	}
}

func TestScanCacheHitAndStaleDirectory(t *testing.T) {
	windowsCacheOnly(t)
	tr := newTree(t)
	cache := t.TempDir()
	first, s1, _ := scan(t, tr.project, cache)
	if s1.Lookups != 9 {
		t.Fatalf("first run %+v", s1)
	}
	second, s2, warns := scan(t, tr.project, cache)
	if s2.Lookups != 0 || s2.CacheHits != 9 || len(warns) != 0 {
		t.Fatalf("second run %+v warnings %v", s2, warns)
	}
	if first.Total != second.Total || first.Worktrees[1].Usage != second.Worktrees[1].Usage {
		t.Fatalf("cached run differs: %+v vs %+v", first, second)
	}

	// Sizes are never cached: growing a file in place leaves the directory
	// mtime alone yet the new size must show.
	write(t, filepath.Join(tr.linked, "b.ts"), 170)
	// Replacing a hardlinked file with a fresh one changes the directory, so
	// its stale identity must not be reused.
	src := filepath.Join(tr.main, "src")
	if err := os.Remove(filepath.Join(src, "a-copy.ts")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "a-copy.ts"), 1000)
	bump := time.Now().Add(time.Minute)
	if err := os.Chtimes(src, bump, bump); err != nil {
		t.Fatal(err)
	}
	third, s3, _ := scan(t, tr.project, cache)
	if s3.Lookups != 2 || s3.CacheHits != 7 {
		t.Fatalf("third run %+v", s3)
	}
	if got := third.Worktrees[1].Rest; got != 170 {
		t.Fatalf("linked rest %d, want fresh size 170", got)
	}
	if got := third.Worktrees[0].Rest; got != 2000 {
		t.Fatalf("main rest %d, want 2000 now the copy is its own file", got)
	}
}

func TestScanCorruptCacheIsIgnoredAndRewritten(t *testing.T) {
	windowsCacheOnly(t)
	tr := newTree(t)
	cache := t.TempDir()
	for _, wt := range tr.project.Worktrees {
		if err := os.WriteFile(cacheFile(cache, wt.Path), []byte("not gob"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	u, s, warns := scan(t, tr.project, cache)
	if len(warns) != 2 || s.Lookups != 9 || u.Worktrees[0].Total != 1950 {
		t.Fatalf("corrupt cache run: %+v warnings %v", s, warns)
	}
	_, s, warns = scan(t, tr.project, cache)
	if len(warns) != 0 || s.CacheHits != 9 {
		t.Fatalf("cache was not rewritten: %+v warnings %v", s, warns)
	}
}

func TestCacheDir(t *testing.T) {
	t.Setenv("HOBB_HOME", `C:\fp`)
	if d, err := CacheDir(); err != nil || d != filepath.Join(`C:\fp`, "du-cache") {
		t.Fatalf("%q %v", d, err)
	}
	t.Setenv("HOBB_HOME", "")
	t.Setenv("LOCALAPPDATA", `C:\Users\me\AppData\Local`)
	if d, err := CacheDir(); err != nil || d != filepath.Join(`C:\Users\me\AppData\Local`, "hobb", "du-cache") {
		t.Fatalf("%q %v", d, err)
	}
}

func TestHuman(t *testing.T) {
	for b, want := range map[int64]string{0: "0.0 MB", 5 << 20: "5.0 MB", 3 << 29: "1.50 GB"} {
		if got := Human(b); got != want {
			t.Errorf("Human(%d) = %q, want %q", b, got, want)
		}
	}
}

// A link made elsewhere leaves the file's directory mtime alone, so a cached
// link count would still call the file unique.
func TestScanSeesLinkAddedInAnotherDirectory(t *testing.T) {
	if !listingHasIdentity {
		t.Skip("the Windows identity cache only notices changes to the file's own directory")
	}
	tr := newTree(t)
	cache := t.TempDir()
	before, _, _ := scan(t, tr.project, cache)
	link(t, filepath.Join(tr.linked, "b.ts"), filepath.Join(tr.outside, "b.ts"))
	after, _, warns := scan(t, tr.project, cache)
	if len(warns) != 0 {
		t.Fatalf("warnings %v", warns)
	}
	got, was := after.Worktrees[1].Usage, before.Worktrees[1].Usage
	if got.Unique != was.Unique-70 || got.Shared != was.Shared+70 {
		t.Fatalf("after %+v\nbefore %+v: b.ts must now be shared", got, was)
	}
}

func TestScanAvoidsPerFileAllocationsOnUnix(t *testing.T) {
	if !listingHasIdentity {
		t.Skip("Windows needs an identity lookup per uncached file")
	}
	root := t.TempDir()
	const dirs, perDir = 20, 25
	for d := 0; d < dirs; d++ {
		for n := 0; n < perDir; n++ {
			write(t, filepath.Join(root, fmt.Sprintf("d%02d", d), fmt.Sprintf("f%02d", n)), 16)
		}
	}
	files := dirs * perDir
	p := Project{Root: root, Worktrees: []Worktree{{root, "main"}}}
	opt := Options{Workers: 1}
	var last Stats
	allocs := testing.AllocsPerRun(5, func() {
		_, last = Scan(p, opt)
	})
	if last.Files != files {
		t.Fatalf("scanned %d files, want %d", last.Files, files)
	}
	if allocs >= 6.5*float64(files) {
		t.Fatalf("scan of %d files averaged %.0f allocations, want fewer than 6.5 per file", files, allocs)
	}
}
