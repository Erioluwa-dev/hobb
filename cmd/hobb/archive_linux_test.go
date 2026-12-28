//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/archive"
)

// What else runs on the machine must not decide these tests.
func init() {
	archive.Using = func(dirs []string) (activity.UsingResult, error) {
		res, err := activity.Using(dirs)
		res.HiddenOur = 0
		return res, err
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func makeWorktreeWithIgnored(t *testing.T) (main, wt string) {
	t.Helper()
	t.Setenv("HOBB_HOME", t.TempDir())
	main = filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, ".gitignore"), []byte(".env\ndist/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "init", "-q", "-b", "main")
	gitRun(t, main, "add", ".gitignore")
	gitRun(t, main, "commit", "-qm", "init")
	wt = filepath.Join(filepath.Dir(main), "wt")
	gitRun(t, main, "worktree", "add", "-q", "-b", "feat", wt)

	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "dist", "local.sqlite"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	return main, wt
}

func TestArchiveWorktreeDiscardIgnoredPlanAndRemove(t *testing.T) {
	main, wt := makeWorktreeWithIgnored(t)
	if err := os.WriteFile(filepath.Join(wt, "dist", "second.sqlite"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}

	// Without --discard-ignored, ignored files still block.
	var out, errOut bytes.Buffer
	if code := archiveCmd([]string{"worktree", wt}, &out, &errOut); code != 1 {
		t.Fatalf("without flag: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), ".env") || !strings.Contains(errOut.String(), "dist") {
		t.Fatalf("stderr missing ignored paths: %q", errOut.String())
	}

	// Plan with --discard-ignored lists every non-rebuildable ignored path and its size before --yes.
	out.Reset()
	errOut.Reset()
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored"}, &out, &errOut); code != 0 {
		t.Fatalf("plan code %d, stderr %q", code, errOut.String())
	}
	plan := out.String()
	for _, want := range []string{wt, ".env (9 B)", "dist (2 files, 3.0 KB)", "nothing removed", "--yes"} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan %q missing %q", plan, want)
		}
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("plan removed worktree: %v", err)
	}

	// Other blocks (untracked file) are NOT lifted by --discard-ignored.
	untracked := filepath.Join(wt, "notes.txt")
	if err := os.WriteFile(untracked, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored", "--yes"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "uncommitted") {
		t.Fatalf("untracked not blocked: code %d, stderr %q", code, errOut.String())
	}
	if err := os.Remove(untracked); err != nil {
		t.Fatal(err)
	}

	// Direct --discard-ignored --yes without a saved plan refuses if the ignored set grows between Find and Remove.
	// And after a saved plan, re-running --discard-ignored updates the plan so --yes succeeds.
	out.Reset()
	errOut.Reset()
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored"}, &out, &errOut); code != 0 {
		t.Fatalf("re-plan code %d, stderr %q", code, errOut.String())
	}

	// With --discard-ignored --yes, removes the worktree and keeps the branch.
	out.Reset()
	errOut.Reset()
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored", "--yes"}, &out, &errOut); code != 0 {
		t.Fatalf("remove code %d, stderr %q", code, errOut.String())
	}
	for _, want := range []string{".env (9 B)", "dist (2 files, 3.0 KB)", "removed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("stdout %q missing %q", out.String(), want)
		}
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
	gitRun(t, main, "rev-parse", "--verify", "feat")
}

func TestArchiveWorktreeDiscardIgnoredRefusesWithoutPriorPlan(t *testing.T) {
	_, wt := makeWorktreeWithIgnored(t)
	var out, errOut bytes.Buffer
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored", "--yes"}, &out, &errOut); code != 1 || out.Len() != 0 {
		t.Fatalf("direct --yes without plan: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "without --yes") {
		t.Fatalf("stderr %q should ask to run without --yes first", errOut.String())
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree was removed without prior plan: %v", err)
	}
}

func TestArchiveWorktreeDiscardIgnoredRefusesWhenSetGrewAfterPlan(t *testing.T) {
	_, wt := makeWorktreeWithIgnored(t)
	var out, errOut bytes.Buffer
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored"}, &out, &errOut); code != 0 {
		t.Fatalf("plan code %d, stderr %q", code, errOut.String())
	}
	if err := os.WriteFile(filepath.Join(wt, "dist", "added_after_plan.sqlite"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := archiveCmd([]string{"worktree", wt, "--discard-ignored", "--yes"}, &out, &errOut); code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "grew") {
		t.Fatalf("expected grew refusal with empty stdout: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree was removed despite grown ignored set: %v", err)
	}
}

func TestArchiveSessionRejectsDiscardIgnored(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := archiveCmd([]string{"session", "12345", "--discard-ignored"}, &out, &errOut); code != 2 {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
}
