package gitinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// run executes git with a fixed identity so commits work on machines with no
// global git config.
func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// longPath expands 8.3 short names (t.TempDir can return them) so paths
// compare equal to what git reports.
func longPath(t *testing.T, p string) string {
	t.Helper()
	l, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("eval %s: %v", p, err)
	}
	return filepath.Clean(l)
}

type fixture struct {
	main, merged, unmerged string
}

// newRepo builds a project on main with two linked worktrees: one whose
// branch was merged back into main, one with a commit main lacks.
func newRepo(t *testing.T) fixture {
	t.Helper()
	root := longPath(t, t.TempDir())
	f := fixture{
		main:     filepath.Join(root, "proj"),
		merged:   filepath.Join(root, "wt-merged"),
		unmerged: filepath.Join(root, "wt-unmerged"),
	}
	if err := os.Mkdir(f.main, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, f.main, "init", "-q", "-b", "main")
	run(t, f.main, "commit", "-q", "--allow-empty", "-m", "first")

	run(t, f.main, "worktree", "add", "-q", "-b", "feat/merged", f.merged)
	run(t, f.merged, "commit", "-q", "--allow-empty", "-m", "merged work")
	run(t, f.main, "merge", "-q", "--ff-only", "feat/merged")

	run(t, f.main, "worktree", "add", "-q", "-b", "feat/open", f.unmerged)
	run(t, f.unmerged, "commit", "-q", "--allow-empty", "-m", "open work")
	return f
}

func TestOwnerMainAndLinkedWorktree(t *testing.T) {
	f := newRepo(t)
	sub := filepath.Join(f.unmerged, "web", "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	r := New()

	o, err := r.Owner(f.main)
	if err != nil || o == nil {
		t.Fatalf("main: %v %v", o, err)
	}
	if !strings.EqualFold(o.Worktree, f.main) || o.Branch != "main" || !o.Main || !strings.EqualFold(o.Project, f.main) {
		t.Fatalf("main owner %+v", o)
	}

	// A file that does not exist yet resolves through its nearest directory.
	o, err = r.Owner(filepath.Join(sub, "missing.ts"))
	if err != nil || o == nil {
		t.Fatalf("linked: %v %v", o, err)
	}
	if !strings.EqualFold(o.Worktree, f.unmerged) || o.Branch != "feat/open" || o.Main || !strings.EqualFold(o.Project, f.main) {
		t.Fatalf("linked owner %+v", o)
	}
}

func TestOwnerOutsideRepoIsQuietNil(t *testing.T) {
	dir := longPath(t, t.TempDir())
	o, err := New().Owner(dir)
	if o != nil || err != nil {
		t.Fatalf("non-repo: owner %+v err %v, want nil nil", o, err)
	}
}

func TestOwnerBrokenRepoIsError(t *testing.T) {
	dir := longPath(t, t.TempDir())
	// A worktree whose .git file points at a deleted gitdir: git fails for a
	// reason other than "no repo here", which must not read as unattributed.
	gitFile := "gitdir: " + filepath.ToSlash(filepath.Join(dir, "gone")) + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte(gitFile), 0o644); err != nil {
		t.Fatal(err)
	}
	o, err := New().Owner(dir)
	if err == nil || o != nil {
		t.Fatalf("broken repo: owner %+v err %v, want an error", o, err)
	}
	// Newer git says "gitfile does not point to a valid repository".
	if !strings.Contains(err.Error(), "fatal: ") {
		t.Fatalf("error should carry git's stderr, got %v", err)
	}
}

func TestNotARepo(t *testing.T) {
	cases := map[string]bool{
		"fatal: not a git repository (or any of the parent directories): .git":    true,
		"fatal: not a git repository (or any parent up to mount point /mnt)":      true,
		"fatal: not a git repository: C:/x/gone":                                  false,
		"fatal: detected dubious ownership in repository at 'C:/src/app'":         false,
		"fatal: unsafe repository ('C:/src/app' is owned by someone else)":        false,
		"error: could not lock config file C:/src/app/.git/config: Access denied": false,
	}
	for msg, want := range cases {
		if got := notARepo(msg); got != want {
			t.Errorf("notARepo(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestMerged(t *testing.T) {
	f := newRepo(t)
	r := New()
	for _, c := range []struct {
		dir  string
		want bool
	}{{f.merged, true}, {f.unmerged, false}} {
		o, err := r.Owner(c.dir)
		if err != nil || o == nil {
			t.Fatalf("%s: %v %v", c.dir, o, err)
		}
		merged, base, err := r.Merged(*o)
		if err != nil {
			t.Fatalf("%s: %v", c.dir, err)
		}
		if merged != c.want || base != "main" {
			t.Fatalf("%s: merged %v base %q, want %v main", c.dir, merged, base, c.want)
		}
	}
}

func TestMergedWorktreeWithUncommittedWorkIsNotMerged(t *testing.T) {
	f := newRepo(t)
	if err := os.WriteFile(filepath.Join(f.merged, "wip.txt"), []byte("in progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := New()
	o, err := r.Owner(f.merged)
	if err != nil || o == nil {
		t.Fatalf("%v %v", o, err)
	}
	merged, _, err := r.Merged(*o)
	if err != nil || merged {
		t.Fatalf("merged %v err %v, want false nil", merged, err)
	}
}

func TestWorktreesListsMainFirstFromAnyWorktree(t *testing.T) {
	f := newRepo(t)
	run(t, f.main, "worktree", "add", "-q", "--detach", filepath.Join(filepath.Dir(f.main), "wt-detached"))
	list, err := Worktrees(f.unmerged)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("got %d worktrees: %+v", len(list), list)
	}
	// git lists linked worktrees sorted by path, after the main one.
	want := []struct {
		path, branch string
		detached     bool
	}{
		{f.main, "main", false},
		{filepath.Join(filepath.Dir(f.main), "wt-detached"), "", true},
		{f.merged, "feat/merged", false},
		{f.unmerged, "feat/open", false},
	}
	for i, w := range want {
		e := list[i]
		if !strings.EqualFold(e.Path, w.path) || e.Branch != w.branch || e.Detached != w.detached || e.Bare {
			t.Errorf("entry %d = %+v, want %+v", i, e, w)
		}
	}
}

func TestWorktreesOutsideRepoIsQuietNil(t *testing.T) {
	list, err := Worktrees(longPath(t, t.TempDir()))
	if list != nil || err != nil {
		t.Fatalf("got %+v %v, want nil nil", list, err)
	}
}

func TestParseWorktreesBareAndPrunable(t *testing.T) {
	out := "worktree C:/src/app.git\nbare\n\nworktree C:/src/app-wt\nHEAD abc\nbranch refs/heads/feat/x\nprunable gitdir file points to non-existent location\n\n"
	got := parseWorktrees(out)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if got[0].Path != filepath.FromSlash("C:/src/app.git") || !got[0].Bare {
		t.Errorf("bare entry %+v", got[0])
	}
	if got[1].Branch != "feat/x" || !got[1].Prunable || got[1].Bare {
		t.Errorf("linked entry %+v", got[1])
	}
}

func TestMergedNoBaseBranch(t *testing.T) {
	dir := longPath(t, t.TempDir())
	run(t, dir, "init", "-q", "-b", "trunk")
	run(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	o, err := New().Owner(dir)
	if err != nil || o == nil {
		t.Fatalf("%v %v", o, err)
	}
	if _, _, err := New().Merged(*o); err == nil || !strings.Contains(err.Error(), "no base branch") {
		t.Fatalf("want no-base-branch error, got %v", err)
	}
}

func TestLookupBaseLocalBranches(t *testing.T) {
	for _, tc := range []struct {
		name     string
		branches []string
		want     string
	}{
		{name: "master fallback", branches: []string{"master"}, want: "master"},
		{name: "main preferred", branches: []string{"main", "master"}, want: "main"},
		{name: "nested main ignored", branches: []string{"main/sub", "master"}, want: "master"},
		{name: "nested main alone", branches: []string{"main/sub"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := longPath(t, t.TempDir())
			run(t, dir, "init", "-q", "-b", "trunk")
			run(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
			for _, branch := range tc.branches {
				run(t, dir, "branch", branch)
			}
			got, err := lookupBase(dir)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "no base branch") {
					t.Fatalf("got base %q error %v, want no base branch", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got base %q error %v, want %q", got, err, tc.want)
			}
		})
	}
}
