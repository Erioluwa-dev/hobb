package activity

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type fakeProc struct {
	root string
	t    *testing.T
}

// add writes a process of uid working in cwd; links that must fail are left to
// the caller.
func (f fakeProc) add(pid, ppid, uid int, cwd string, args ...string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, strconv.Itoa(pid))
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (p%d) S %d%s %d", pid, pid, ppid, strings.Repeat(" 0", 17), pid)
	for name, text := range map[string]string{
		"stat": stat, "status": fmt.Sprintf("Name:\tp\nUid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid),
		"cmdline": strings.Join(args, "\x00") + "\x00",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	for name, to := range map[string]string{"cwd": cwd, "exe": "/usr/bin/p"} {
		if to == "" {
			continue
		}
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			f.t.Fatal(err)
		}
	}
	return dir
}

func TestUsingFindsEveryKindOfUse(t *testing.T) {
	const wt, spaced = "/a/wt", "/a/my wt"
	f := fakeProc{t.TempDir(), t}
	f.add(10, 1, 7, wt)
	f.add(11, 1, 7, "/a/wt2", "vim", "/a/wt2/x", "/b/a/wt")
	f.add(12, 1, 7, "/", "node", "--root="+wt+"/src")
	f.add(13, 1, 7, "/", "bash", "-c", "cd '/a/my wt/src' && make")
	if err := os.Symlink(wt+"/log.txt (deleted)", filepath.Join(f.add(14, 1, 7, "/"), "fd", "3")); err != nil {
		t.Fatal(err)
	}
	f.add(16, 1, 7, "/", "bash", "-c", "while ls "+wt+"; do sleep 1; done")
	f.add(17, 1, 7, "/", "tar", "-C"+wt, "x")
	f.add(18, 1, 7, "/", "ls", wt+".bak", wt+"-old", "./b"+wt)
	f.add(2, 0, 0, "")
	f.add(15, 2, 0, wt) // a kernel thread
	res, err := usingFrom(f.root, 7, 999, []string{wt, spaced})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.ByDir[wt]; !slices.Equal(got, []string{"p10 (pid 10)", "p12 (pid 12)", "p14 (pid 14)", "p16 (pid 16)", "p17 (pid 17)"}) {
		t.Errorf("%s: %v", wt, got)
	}
	if got := res.ByDir[spaced]; !slices.Equal(got, []string{"p13 (pid 13)"}) {
		t.Errorf("%s: %v", spaced, got)
	}
	if res.HiddenOur != 0 || res.HiddenOther != 0 {
		t.Errorf("hidden: %+v", res)
	}
}

func TestUsingIgnoresTheCommandThatAsks(t *testing.T) {
	const wt = "/a/wt"
	f := fakeProc{t.TempDir(), t}
	f.add(20, 1, 7, wt, "claude") // the agent works in it: that counts
	f.add(21, 20, 7, "/", "bash", "-c", "hobb archive worktree "+wt)
	f.add(22, 21, 7, "/", "hobb", "archive", "worktree", wt)
	f.add(23, 20, 7, "/", "make", "-C", wt)
	res, err := usingFrom(f.root, 7, 22, []string{wt})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.ByDir[wt]; !slices.Equal(got, []string{"p20 (pid 20)", "p23 (pid 23)"}) {
		t.Errorf("%v", got)
	}
}

func TestUsingCountsRefusalsNotEndings(t *testing.T) {
	f := fakeProc{t.TempDir(), t}
	f.add(30, 1, 7, "") // its cwd is gone: it is ending
	refuse := func(pid, uid int) {
		// Reading a link through a file fails with ENOTDIR, for root as well.
		dir := f.add(pid, 1, uid, "")
		if err := os.RemoveAll(filepath.Join(dir, "fd")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "fd"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refuse(31, 7)
	refuse(32, 8)
	refuse(33, 8)
	res, err := usingFrom(f.root, 7, 999, []string{"/a/wt"})
	if err != nil || res.HiddenOur != 1 || res.HiddenOther != 2 {
		t.Errorf("%+v %v, want 1 of ours and 2 of others", res, err)
	}
	// Not even its stat can be read: a folder in its place fails for root too.
	if err := os.MkdirAll(filepath.Join(f.root, "34", "stat"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err = usingFrom(f.root, os.Getuid(), 999, []string{"/a/wt"})
	if err != nil || res.HiddenOur != 1 || res.HiddenOther != 3 {
		t.Errorf("%+v %v, want the unreadable one as ours", res, err)
	}
}
