package archive

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

// What else runs on the machine must not decide these tests.
func init() {
	Using = func(dirs []string) (activity.UsingResult, error) {
		res, err := activity.Using(dirs)
		res.HiddenOur = 0
		return res, err
	}
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func put(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (main, linked string) {
	t.Helper()
	main = filepath.Join(t.TempDir(), "proj")
	put(t, filepath.Join(main, ".gitignore"))
	if err := os.WriteFile(filepath.Join(main, ".gitignore"), []byte(".env\nnode_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(main, "package.json"))
	run(t, main, "init", "-q", "-b", "main")
	run(t, main, "add", ".")
	run(t, main, "commit", "-qm", "one")
	linked = filepath.Join(filepath.Dir(main), "wt")
	run(t, main, "worktree", "add", "-q", "-b", "feat", linked)
	return main, linked
}

func TestRemoveRefusesAnythingThatCouldLoseWork(t *testing.T) {
	cases := map[string]struct {
		set  func(t *testing.T, main, wt string)
		want string
	}{
		"untracked file": {func(t *testing.T, _, wt string) { put(t, filepath.Join(wt, "new.txt")) }, "uncommitted"},
		"ignored secret": {func(t *testing.T, _, wt string) { put(t, filepath.Join(wt, ".env")) }, ".env"},
		"ignored file named build": {func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("build\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, wt, "add", ".gitignore")
			run(t, wt, "commit", "-qm", "ignore build")
			put(t, filepath.Join(wt, "build"))
		}, "build"},
		"sqlite file in ignored dist": {func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("dist/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, wt, "add", ".gitignore")
			run(t, wt, "commit", "-qm", "ignore dist")
			put(t, filepath.Join(wt, "dist", "local.sqlite"))
		}, "dist"},
		"symlink named node_modules": {func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("node_modules\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, wt, "add", ".gitignore")
			run(t, wt, "commit", "-qm", "ignore node_modules")
			real := filepath.Join(t.TempDir(), "nm")
			put(t, filepath.Join(real, "a.js"))
			if err := os.Symlink(real, filepath.Join(wt, "node_modules")); err != nil {
				t.Fatal(err)
			}
		}, "node_modules"},
		"target without CACHEDIR.TAG": {func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("target/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, wt, "add", ".gitignore")
			run(t, wt, "commit", "-qm", "ignore target")
			put(t, filepath.Join(wt, "target", "notes.txt"))
		}, "target"},
		"node_modules without package.json": {func(t *testing.T, _, wt string) {
			run(t, wt, "rm", "-q", "package.json")
			run(t, wt, "commit", "-qm", "no pkg")
			put(t, filepath.Join(wt, "node_modules", "a.js"))
		}, "node_modules"},
		".next with cache dir": {func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".next/\n.env\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, wt, "add", ".gitignore")
			run(t, wt, "commit", "-qm", "ignore .next")
			put(t, filepath.Join(wt, ".next", "cache", "webpack", "0.pack"))
			put(t, filepath.Join(wt, ".env"))
		}, "1 ignored"},
		"locked": {func(t *testing.T, main, wt string) { run(t, main, "worktree", "lock", wt) }, "locked"},
		"detached, lost commit": {func(t *testing.T, _, wt string) {
			run(t, wt, "checkout", "-q", "--detach")
			run(t, wt, "commit", "-q", "--allow-empty", "-m", "loose")
		}, "on no branch"},
		"in use": {func(t *testing.T, _, wt string) {
			cmd := exec.Command("sleep", "30")
			cmd.Dir = wt
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		}, "in use by sleep"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			main, wt := setup(t)
			c.set(t, main, wt)
			if err := Remove(wt); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if _, err := os.Stat(wt); err != nil {
				t.Fatal("the worktree was removed")
			}
		})
	}
	main, _ := setup(t)
	if err := Remove(main); err == nil || !strings.Contains(err.Error(), "main checkout") {
		t.Fatalf("main checkout: %v", err)
	}
}

func TestRemoveKeepsTheBranch(t *testing.T) {
	main, wt := setup(t)
	if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".env\nnode_modules/\ntarget/\n.venv/\nvenv/\n.next/\n__pycache__/\n.pytest_cache/\n.turbo/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, wt, "add", ".gitignore")
	put(t, filepath.Join(wt, "apps", "web", "package.json"))
	run(t, wt, "add", "apps/web/package.json")
	run(t, wt, "commit", "-qm", "ignores")

	put(t, filepath.Join(wt, "node_modules", "a.js"))
	put(t, filepath.Join(wt, "apps", "web", "node_modules", "b.js"))
	put(t, filepath.Join(wt, "target", "CACHEDIR.TAG"))
	put(t, filepath.Join(wt, "target", "debug", "app"))
	put(t, filepath.Join(wt, ".venv", "pyvenv.cfg"))
	put(t, filepath.Join(wt, "venv", "pyvenv.cfg"))
	put(t, filepath.Join(wt, ".next", "BUILD_ID"))
	put(t, filepath.Join(wt, "__pycache__", "m.pyc"))
	put(t, filepath.Join(wt, ".pytest_cache", "v"))
	put(t, filepath.Join(wt, ".turbo", "cookies"))
	if err := Remove(wt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	run(t, main, "rev-parse", "--verify", "feat")
}

func TestIgnoredBlockCountsFilesSizeAndCapsPathsAtFour(t *testing.T) {
	_, wt := setup(t)
	if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".env\ndist/\nbuild\ncoverage/\n.cache/\nextra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, wt, "add", ".gitignore")
	run(t, wt, "commit", "-qm", "ignores")

	if err := os.WriteFile(filepath.Join(wt, ".env"), make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, "dist", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "dist", "a.db"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "dist", "sub", "b.db"), make([]byte, 1048), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(wt, "build"))
	put(t, filepath.Join(wt, "coverage", "index.html"))
	put(t, filepath.Join(wt, ".cache", "blob"))
	put(t, filepath.Join(wt, "extra"))

	w, err := Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Blocks) != 1 {
		t.Fatalf("blocks = %v", w.Blocks)
	}
	b := w.Blocks[0]
	for _, want := range []string{"7 ignored files", "4.0 KB", ".cache", ".env", "build", "coverage", "+2 more"} {
		if !strings.Contains(b, want) {
			t.Fatalf("block %q missing %q", b, want)
		}
	}
	if strings.Contains(b, "extra") {
		t.Fatalf("block %q named more than 4 paths", b)
	}
}

func TestDiscardIgnoredRemovesOnlyWhenIgnoredSetDidNotGrow(t *testing.T) {
	t.Run("removes non-rebuildable ignored files and keeps branch", func(t *testing.T) {
		main, wt := setup(t)
		if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".env\ndist/\nnode_modules/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, wt, "add", ".gitignore")
		run(t, wt, "commit", "-qm", "ignore dist")
		put(t, filepath.Join(wt, ".env"))
		put(t, filepath.Join(wt, "dist", "local.sqlite"))
		put(t, filepath.Join(wt, "node_modules", "pkg", "index.js"))

		planned, err := Find(wt)
		if err != nil {
			t.Fatal(err)
		}
		if len(planned.BlocksWithoutIgnored()) != 0 {
			t.Fatalf("unexpected non-ignored blocks: %v", planned.BlocksWithoutIgnored())
		}
		if err := RemoveDiscardingIgnored(wt, planned.Ignored); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("still there: %v", err)
		}
		run(t, main, "rev-parse", "--verify", "feat")
	})

	t.Run("refuses when a new ignored path appears after plan", func(t *testing.T) {
		_, wt := setup(t)
		if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".env\ndist/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, wt, "add", ".gitignore")
		run(t, wt, "commit", "-qm", "ignore dist")
		put(t, filepath.Join(wt, ".env"))

		planned, err := Find(wt)
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(wt, "dist", "new.sqlite"))

		err = RemoveDiscardingIgnored(wt, planned.Ignored)
		if err == nil || !strings.Contains(err.Error(), "grew") {
			t.Fatalf("got %v, want refusal mentioning grew", err)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatal("the worktree was removed")
		}
	})

	t.Run("refuses when an existing ignored directory gains files or bytes", func(t *testing.T) {
		_, wt := setup(t)
		if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("dist/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, wt, "add", ".gitignore")
		run(t, wt, "commit", "-qm", "ignore dist")
		put(t, filepath.Join(wt, "dist", "a.sqlite"))

		planned, err := Find(wt)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "dist", "a.sqlite"), []byte("more data written after plan"), 0o644); err != nil {
			t.Fatal(err)
		}

		err = RemoveDiscardingIgnored(wt, planned.Ignored)
		if err == nil || !strings.Contains(err.Error(), "grew") {
			t.Fatalf("got %v, want refusal mentioning grew", err)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatal("the worktree was removed")
		}
	})

	t.Run("refuses when an existing ignored file changes content of same size", func(t *testing.T) {
		_, wt := setup(t)
		if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("AAAA"), 0o644); err != nil {
			t.Fatal(err)
		}
		planned, err := Find(wt)
		if err != nil {
			t.Fatal(err)
		}
		future := planned.Ignored[0].Newest.Add(time.Second)
		if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("BBBB"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(wt, ".env"), future, future); err != nil {
			t.Fatal(err)
		}

		err = RemoveDiscardingIgnored(wt, planned.Ignored)
		if err == nil || !strings.Contains(err.Error(), "grew") {
			t.Fatalf("got %v, want refusal mentioning grew", err)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatal("the worktree was removed")
		}
	})

	t.Run("still refuses other blocks like uncommitted files", func(t *testing.T) {
		_, wt := setup(t)
		put(t, filepath.Join(wt, ".env"))
		planned, err := Find(wt)
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(wt, "untracked.txt"))

		err = RemoveDiscardingIgnored(wt, planned.Ignored)
		if err == nil || !strings.Contains(err.Error(), "uncommitted") {
			t.Fatalf("got %v, want uncommitted block", err)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatal("the worktree was removed")
		}
	})
}

func TestUnreadableOwnProcessBlocks(t *testing.T) {
	_, wt := setup(t)
	put(t, filepath.Join(wt, ".env"))
	planned, err := Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	old := Using
	defer func() { Using = old }()
	Using = func([]string) (activity.UsingResult, error) {
		return activity.UsingResult{HiddenOur: 2, HiddenOther: 3}, nil
	}
	w, err := Find(wt)
	if err != nil || w.UncheckedOther != 3 {
		t.Fatalf("%+v %v", w, err)
	}
	for _, err := range []error{Remove(wt), RemoveDiscardingIgnored(wt, planned.Ignored)} {
		if err == nil || !strings.Contains(err.Error(), "2 processes of this user could not be read") {
			t.Errorf("got %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(wt, ".env")); err != nil {
		t.Fatal("a refusal lost a file")
	}
}

func TestDiscardNeverReachesOutsideOrIntoAnotherWorktree(t *testing.T) {
	main, wt := setup(t)
	outside := filepath.Join(t.TempDir(), "keep")
	put(t, filepath.Join(outside, "data"))
	if err := os.Symlink(outside, filepath.Join(wt, ".env")); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(wt, "node_modules", "inner")
	run(t, main, "worktree", "add", "-q", "-b", "inner", inner)
	put(t, filepath.Join(inner, "unsaved"))
	planned, err := Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveDiscardingIgnored(wt, planned.Ignored); err == nil || !strings.Contains(err.Error(), "another worktree") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(inner, "unsaved")); err != nil {
		t.Fatal("work in the inner worktree was lost")
	}
	run(t, main, "worktree", "remove", "--force", inner)
	if err := RemoveDiscardingIgnored(wt, planned.Ignored); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "data")); err != nil {
		t.Fatal("removal followed a link out of the worktree")
	}
}

func TestDiscardPlanIsPrivateRecentAndUsedOnce(t *testing.T) {
	home := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOBB_HOME", home)
	list := []Ignored{{Path: ".env", Files: 1}}
	if err := SaveDiscardPlan("/a/wt", list); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "archive-plans.json")
	for path, want := range map[string]os.FileMode{home: 0o700, file: 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", path, st.Mode(), err, want)
		}
	}
	if got, ok, err := TakeDiscardPlan("/a/wt"); err != nil || !ok || len(got) != 1 || got[0].Path != ".env" {
		t.Fatalf("%v %v %v", got, ok, err)
	}
	if _, ok, err := TakeDiscardPlan("/a/wt"); err != nil || ok {
		t.Fatalf("used twice: %v %v", ok, err)
	}
	for age, want := range map[time.Duration]bool{59 * time.Minute: true, 61 * time.Minute: false, -time.Minute: false} {
		if err := writeDiscardPlans(file, map[string]discardPlan{"/a/wt": {time.Now().Add(-age), list}}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := TakeDiscardPlan("/a/wt"); err != nil || ok != want {
			t.Errorf("%v old: usable %v (%v), want %v", age, ok, err, want)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 1 {
		t.Errorf("left behind: %v %v", entries, err)
	}
}

// A program that writes, or opens the folder, between the check and the removal.
func TestLateChangeIsSeenAndMovedBack(t *testing.T) {
	old := Using
	defer func() { Using = old }()
	for name, c := range map[string]struct {
		late func(dir string, res *activity.UsingResult)
		want string
	}{
		"new ignored file": {func(dir string, _ *activity.UsingResult) { put(t, filepath.Join(dir, ".env")) }, "ignored"},
		"new work":         {func(dir string, _ *activity.UsingResult) { put(t, filepath.Join(dir, "work.txt")) }, "uncommitted"},
		"new user":         {func(dir string, res *activity.UsingResult) { res.ByDir[dir] = []string{"vim (pid 7)"} }, "in use by vim"},
	} {
		for how, discard := range map[string]bool{"plain": false, "discarding": true} {
			t.Run(name+" "+how, func(t *testing.T) {
				main, wt := setup(t)
				Using = func(dirs []string) (activity.UsingResult, error) {
					res, err := old(dirs)
					for _, d := range dirs {
						if d != main && d != wt {
							c.late(d, &res)
						}
					}
					return res, err
				}
				remove := Remove
				if discard {
					remove = func(path string) error { return RemoveDiscardingIgnored(path, nil) }
				}
				if err := remove(wt); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("got %v, want %q", err, c.want)
				}
				if _, err := os.Stat(filepath.Join(wt, "package.json")); err != nil {
					t.Fatal("not moved back")
				}
				run(t, wt, "status")
			})
		}
	}
}

func TestDiscardPlanIsForThatWorktreeOnly(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	tree := t.TempDir()
	file := filepath.Join(tree, ".git")
	if err := os.WriteFile(file, []byte("gitdir: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := []Ignored{{Path: ".env", Files: 1}}
	if err := SaveDiscardPlan(tree, list); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(file, later, later); err != nil { // another one, made since
		t.Fatal(err)
	}
	if _, ok, err := TakeDiscardPlan(tree); err != nil || ok {
		t.Fatalf("plan of an earlier worktree accepted: %v %v", ok, err)
	}
	if err := SaveDiscardPlan(tree, list); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TakeDiscardPlan(tree); err != nil || !ok {
		t.Fatalf("own plan refused: %v %v", ok, err)
	}
}

// The git shim holds each `status` until a second one has started, so checks
// that run one at a time leave an "alone" file behind.
func TestInspectChecksWorktreesTogetherAndKeepsOrder(t *testing.T) {
	main, wt := setup(t)
	third := filepath.Join(filepath.Dir(main), "wt3")
	run(t, main, "worktree", "add", "-q", "-b", "three", third)
	put(t, filepath.Join(wt, "new.txt"))
	put(t, filepath.Join(third, ".env"))

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, seen := t.TempDir(), t.TempDir()
	shim := `#!/bin/sh
wait_for_second() {
	: > "$SEEN/status.$$"
	n=0
	while [ "$(ls "$SEEN" | grep -c '^status')" -lt 2 ]; do
		n=$((n+1))
		if [ $n -ge 100 ]; then : > "$SEEN/alone"; return; fi
		sleep 0.05
	done
}
[ "$3" = status ] && wait_for_second
exec "$REAL" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL", real)
	t.Setenv("SEEN", seen)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	all, err := Inspect(main)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(seen, "alone")); err == nil {
		t.Error("worktrees were checked one at a time")
	}
	want := []struct{ path, block string }{{main, "main checkout"}, {wt, "1 uncommitted"}, {third, "1 ignored file"}}
	if len(all) != len(want) {
		t.Fatalf("got %d worktrees", len(all))
	}
	for i, c := range want {
		if all[i].Path != c.path || len(all[i].Blocks) != 1 || !strings.Contains(all[i].Blocks[0], c.block) {
			t.Errorf("%d: %s %v, want %s %q", i, all[i].Path, all[i].Blocks, c.path, c.block)
		}
	}
}
