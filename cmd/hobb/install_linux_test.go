package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// installer runs install.sh with a fake HOME, and with a systemctl that only
// writes down what it was asked, so no test can reach the real systemd.
type installer struct {
	t                           *testing.T
	root, home, bin, units, log string
	env                         []string
}

func newInstaller(t *testing.T, uid string, extra ...string) *installer {
	t.Helper()
	root := t.TempDir()
	i := &installer{
		t:     t,
		root:  root,
		home:  filepath.Join(root, "home"),
		bin:   filepath.Join(root, "home", ".local", "bin", "hobb"),
		units: filepath.Join(root, "system-units"),
		log:   filepath.Join(root, "systemctl.log"),
	}
	fakes := filepath.Join(root, "fakes")
	for _, d := range []string{i.home, i.units, fakes} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"id": "echo " + uid,
		"systemctl": `echo "$*" >> "$SYSTEMCTL_LOG"
case "$*" in *list-units*) printf '%s' "$FAKE_RUNNING" ;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(fakes, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gotool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(gotool, "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output()
	if err != nil {
		t.Fatal(err)
	}
	dirs := strings.Split(strings.TrimSpace(string(out)), "\n")
	i.env = append([]string{
		"HOME=" + i.home,
		"PATH=" + fakes + ":" + filepath.Dir(gotool) + ":/usr/bin:/bin",
		"HOBB_SYSTEM_UNIT_DIR=" + i.units,
		"SYSTEMCTL_LOG=" + i.log,
		"GOCACHE=" + dirs[0], "GOMODCACHE=" + dirs[1], "GOPATH=" + dirs[2],
		"GOFLAGS=" + os.Getenv("GOFLAGS"),
	}, extra...)
	return i
}

func (i *installer) run(args ...string) (string, int) {
	i.t.Helper()
	script, err := filepath.Abs("../../install.sh")
	if err != nil {
		i.t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env, cmd.Dir = i.env, i.root
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		i.t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func (i *installer) must(args ...string) string {
	i.t.Helper()
	out, code := i.run(args...)
	if code != 0 {
		i.t.Fatalf("install.sh %v: exit %d\n%s", args, code, out)
	}
	return out
}

// changes is every systemctl call that would change something.
func (i *installer) changes() []string {
	i.t.Helper()
	b, err := os.ReadFile(i.log)
	if err != nil && !os.IsNotExist(err) {
		i.t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line != "" && !strings.Contains(line, "list-units") {
			calls = append(calls, line)
		}
	}
	return calls
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wants(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing %q in:\n%s", p, text)
		}
	}
}

func empty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s should be empty, holds %v", dir, entries)
	}
}

func TestInstallDryRunPrintsEveryStepAndChangesNothing(t *testing.T) {
	i := newInstaller(t, "0")
	for _, args := range [][]string{{"--dry-run", "--watcher"}, {"--dry-run", "--uninstall"}} {
		out := i.must(args...)
		wants(t, out, "would", i.bin)
		empty(t, i.home)
		empty(t, i.units)
		if c := i.changes(); len(c) != 0 {
			t.Errorf("%v called systemctl %q", args, c)
		}
	}
	wants(t, i.must("--dry-run", "--watcher"), "go build", "hobb-watch.service", "daemon-reload", "enable", "restart", "watch --act --alerts --history")
}

func TestInstallBuildsTheBinaryAndOnlySaysHowToStartTheWatcher(t *testing.T) {
	i := newInstaller(t, "0")
	out := i.must()
	wants(t, out, i.bin, "is not on your PATH", "--watcher", "plugin install hobb@hobb",
		"Bash("+i.bin+" enter:*)", "Bash(exit 75)")
	before, err := os.Stat(i.bin)
	if err != nil {
		t.Fatal(err)
	}
	if help, err := exec.Command(i.bin, "help").CombinedOutput(); err != nil {
		t.Fatalf("built binary: %v\n%s", err, help)
	}

	// A second run puts a new file in place; it never writes into the running one.
	held := filepath.Join(i.root, "running")
	if err := os.Link(i.bin, held); err != nil {
		t.Fatal(err)
	}
	i.must()
	after, err := os.Stat(i.bin)
	if err != nil {
		t.Fatal(err)
	}
	if before.Sys().(*syscall.Stat_t).Ino == after.Sys().(*syscall.Stat_t).Ino {
		t.Error("the binary was overwritten in place")
	}
	left, err := os.ReadDir(filepath.Dir(i.bin))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Errorf("leftovers beside the binary: %v", left)
	}
	empty(t, i.units)
	if c := i.changes(); len(c) != 0 {
		t.Errorf("called systemctl %q without --watcher", c)
	}
	if _, err := os.Stat(filepath.Join(i.home, ".claude")); !os.IsNotExist(err) {
		t.Errorf("touched ~/.claude: %v", err)
	}
}

func TestInstallWatcherService(t *testing.T) {
	for _, c := range []struct{ name, uid, scope, wantedBy string }{
		{"root", "0", "", "multi-user.target"},
		{"user", "1000", "--user ", "default.target"},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "state %h $X")
			i := newInstaller(t, c.uid, "HOBB_HOME="+state)
			i.must("--watcher")
			path := filepath.Join(i.units, "hobb-watch.service")
			if c.uid != "0" {
				path = filepath.Join(i.home, ".config", "systemd", "user", "hobb-watch.service")
				empty(t, i.units)
			}
			unit := read(t, path)
			wants(t, unit,
				`ExecStart="`+i.bin+`" watch --act --alerts --history`,
				`Environment="HOME=`+i.home+`"`,
				`Environment="HOBB_HOME=`+strings.ReplaceAll(state, "%", "%%")+`"`,
				"Restart=on-failure", "CPUQuota=", "MemoryMax=", "WantedBy="+c.wantedBy)
			// Each of these would stop it renicing, reading the kernel log,
			// reaching tmux and the agents' files, or writing its state.
			for _, banned := range []string{"Protect", "Private", "NoNewPrivileges", "ReadOnly", "Inaccessible", "Restrict", "Capability", "SystemCall", "DynamicUser"} {
				if strings.Contains(unit, banned) {
					t.Errorf("unit sandboxes itself with %s:\n%s", banned, unit)
				}
			}
			want := []string{
				c.scope + "daemon-reload",
				c.scope + "enable hobb-watch.service",
				c.scope + "restart hobb-watch.service",
			}
			if got := i.changes(); !slices.Equal(got, want) {
				t.Errorf("systemctl calls %q, want %q", got, want)
			}
			// The flags the unit passes exist: this stops at the last check.
			out, err := exec.Command(i.bin, "watch", "--act", "--alerts", "--history", "--interval", "0s").CombinedOutput()
			if err == nil || !strings.Contains(string(out), "--interval") {
				t.Errorf("watch did not take the unit's flags: %v\n%s", err, out)
			}
			if analyze, err := exec.LookPath("systemd-analyze"); err == nil {
				out, err := exec.Command(analyze, "verify", path).CombinedOutput()
				if err != nil || strings.Contains(string(out), "hobb-watch.service:") {
					t.Errorf("systemd-analyze verify: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestInstallAllSetsUpTheAgentsThatAreHere(t *testing.T) {
	i := newInstaller(t, "0")
	calls, fakes := filepath.Join(i.root, "claude.log"), filepath.Join(i.root, "fakes")
	fake := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(fakes, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("claude", `echo "$*" >> "`+calls+`"`)
	fake("codex", "exit 0")
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	i.must("--dry-run", "--all")
	empty(t, i.home)
	if _, err := os.Stat(calls); err == nil {
		t.Error("a dry run called claude")
	}
	wants(t, i.must("--all"), "Restart Claude Code")
	if got, want := read(t, calls), "plugin marketplace add "+repo+"\nplugin install hobb@hobb\n"; got != want {
		t.Errorf("claude was asked %q, want %q", got, want)
	}
	skill, codex := filepath.Join(i.home, ".agents/skills/hobb/SKILL.md"), filepath.Join(i.home, ".codex/AGENTS.md")
	wants(t, read(t, codex), "hobb run")
	wants(t, read(t, skill), "name: hobb")
	wants(t, strings.Join(i.changes(), "\n"), "restart hobb-watch.service")
	// A plugin that cannot be installed holds up nothing else.
	fake("claude", "exit 1")
	wants(t, i.must("--all"), "was not installed", "claude plugin install hobb@hobb")
	i.must("--uninstall")
	for _, f := range []string{skill, codex, i.bin} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}

func TestInstallLeavesAnotherHobbServiceAlone(t *testing.T) {
	i := newInstaller(t, "0", "FAKE_RUNNING=hobb-agent.service loaded active running Hobb agent\n")
	out := i.must("--watcher")
	wants(t, out, "hobb-agent.service is already running", "not touched")
	for _, call := range i.changes() {
		if strings.Contains(call, "hobb-agent") {
			t.Errorf("touched the other service: %s", call)
		}
	}
}

func TestInstallUninstallKeepsState(t *testing.T) {
	i := newInstaller(t, "0")
	i.must("--watcher")
	state := filepath.Join(i.home, ".local", "state", "hobb")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(i.log); err != nil {
		t.Fatal(err)
	}
	out := i.must("--uninstall")
	wants(t, out, state)
	for _, gone := range []string{i.bin, filepath.Join(i.units, "hobb-watch.service")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", gone, err)
		}
	}
	if _, err := os.Stat(state); err != nil {
		t.Errorf("state folder: %v", err)
	}
	want := []string{"disable --now hobb-watch.service", "daemon-reload"}
	if got := i.changes(); !slices.Equal(got, want) {
		t.Errorf("systemctl calls %q, want %q", got, want)
	}
	// Nothing left to remove is not an error.
	i.must("--uninstall")
}

func TestInstallRefusesWhatItDoesNotKnow(t *testing.T) {
	i := newInstaller(t, "0")
	for _, args := range [][]string{{"--watch"}, {"--watcher", "--uninstall"}} {
		if out, code := i.run(args...); code != 2 {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	empty(t, i.home)
}

// put leaves something of the user's at path: a file, a link to one, or a folder.
func put(t *testing.T, path, kind string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	switch kind {
	case "file":
		err = os.WriteFile(path, []byte("#!/bin/sh\n# mine\n"), 0o755)
	case "folder":
		err = os.Mkdir(path, 0o755)
	case "link", "dangling link":
		target := path + "-target"
		if kind == "link" {
			put(t, target, "file")
		}
		err = os.Symlink(target, path)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// state is what is at path, enough to see that nothing touched it.
func state(t *testing.T, path string) string {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		return "gone"
	}
	body := ""
	if fi.Mode().IsRegular() {
		body = read(t, path)
	} else if fi.Mode()&os.ModeSymlink != 0 {
		body, _ = os.Readlink(path)
	}
	return fi.Mode().String() + " " + body
}

func TestInstallLeavesABinaryThatIsNotHobb(t *testing.T) {
	for _, kind := range []string{"file", "folder", "link", "dangling link"} {
		t.Run(kind, func(t *testing.T) {
			i := newInstaller(t, "0")
			put(t, i.bin, kind)
			before := state(t, i.bin)
			for _, args := range [][]string{nil, {"--watcher"}, {"--uninstall"}} {
				out, code := i.run(args...)
				if code == 0 {
					t.Errorf("%v: exit 0\n%s", args, out)
				}
				wants(t, out, i.bin)
				if got := state(t, i.bin); got != before {
					t.Fatalf("%v: %q became %q", args, before, got)
				}
			}
			empty(t, i.units)
		})
	}
}

func TestInstallLeavesAUnitItDidNotWrite(t *testing.T) {
	for _, kind := range []string{"file", "folder", "link", "dangling link"} {
		t.Run(kind, func(t *testing.T) {
			i := newInstaller(t, "0")
			unit := filepath.Join(i.units, "hobb-watch.service")
			put(t, unit, kind)
			before := state(t, unit)
			out, code := i.run("--watcher")
			if code == 0 {
				t.Errorf("--watcher: exit 0\n%s", out)
			}
			wants(t, out, unit)
			if _, err := os.Stat(i.bin); !os.IsNotExist(err) {
				t.Errorf("built the binary before refusing: %v", err)
			}
			// The program is still removable; the unit and its service stay.
			i.must()
			out, _ = i.run("--uninstall")
			wants(t, out, unit)
			if got := state(t, unit); got != before {
				t.Errorf("%q became %q", before, got)
			}
			if c := i.changes(); len(c) != 0 {
				t.Errorf("called systemctl %q", c)
			}
			if _, err := os.Stat(i.bin); !os.IsNotExist(err) {
				t.Errorf("the binary is still there: %v", err)
			}
		})
	}
}

func TestInstallArchiveAfterGoesIntoTheUnit(t *testing.T) {
	i := newInstaller(t, "0")
	unit := filepath.Join(i.units, "hobb-watch.service")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--watcher", "--archive-after", "0"}, "--history --archive-after 0\n"},
		{[]string{"--archive-after=90m", "--watcher"}, "--history --archive-after 90m\n"},
		{[]string{"--watcher"}, "--history\n"},
	} {
		i.must(c.args...)
		wants(t, read(t, unit), c.want)
		left, err := os.ReadDir(i.units)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 1 {
			t.Errorf("leftovers beside the unit: %v", left)
		}
	}
	before := read(t, unit)
	for _, args := range [][]string{
		{"--watcher", "--archive-after", "5m"},
		{"--watcher", "--archive-after", "1h; reboot"},
		{"--watcher", "--archive-after", "soon"},
		{"--watcher", "--archive-after"},
		{"--archive-after", "0"},
		{"--uninstall", "--archive-after", "0"},
	} {
		if out, code := i.run(args...); code == 0 {
			t.Errorf("%v: exit 0\n%s", args, out)
		}
		if read(t, unit) != before {
			t.Fatalf("%v changed the unit", args)
		}
	}
}

// A link planted where a staging file would go is never written through: exec
// keeps the shell's process id, the one name that could be guessed.
func TestInstallStagesUnderNamesNobodyCanPlant(t *testing.T) {
	i := newInstaller(t, "0")
	script, err := filepath.Abs("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(i.units, "hobb-watch.service")
	victim := filepath.Join(i.root, "victim")
	if err := os.MkdirAll(filepath.Dir(i.bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `ln -s "$1" "$2.new.$$"; ln -s "$1" "$3.new.$$"; exec bash "$4" --watcher`,
		"sh", victim, filepath.Join(filepath.Dir(i.bin), ".hobb"), unit, script)
	cmd.Env, cmd.Dir = i.env, i.root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := state(t, victim); got != "gone" {
		t.Errorf("wrote through a planted link: %.80q", got)
	}
	for path, mode := range map[string]os.FileMode{i.bin: 0o755, unit: 0o644} {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != mode {
			t.Errorf("%s: mode %v, want %v", path, fi.Mode(), mode)
		}
	}
}

func TestInstallFailedBuildLeavesNothingStaged(t *testing.T) {
	i := newInstaller(t, "0")
	i.env = append(i.env, "GOFLAGS=-no-such-flag")
	// A failed build makes Go write telemetry into this home in the background,
	// also while the test's folder is being removed.
	telemetry := filepath.Join(i.home, ".config", "go", "telemetry")
	if err := os.MkdirAll(telemetry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := i.run(); code == 0 {
		t.Fatalf("exit 0\n%s", out)
	}
	empty(t, filepath.Dir(i.bin))
}
