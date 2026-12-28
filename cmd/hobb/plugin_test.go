package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/mcp"
)

const (
	pluginDir = "../../plugin"
	// How the plugin's own files name the shim.
	pluginShim = "${CLAUDE_PLUGIN_ROOT}/bin/hobb"
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

// The plugin and `hobb hooks print` are two ways to install one thing.
func TestPluginHooksMatchHooksPrint(t *testing.T) {
	b, err := json.Marshal(hooksSnippet(pluginShim))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	got := readJSON(t, pluginDir+"/hooks/hooks.json")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plugin/hooks/hooks.json differs from `hobb hooks print`; want:\n%s", b)
	}
}

func TestPluginManifests(t *testing.T) {
	market := readJSON(t, "../../.claude-plugin/marketplace.json")
	plugins, _ := market["plugins"].([]any)
	if market["name"] != "hobb" || len(plugins) != 1 {
		t.Fatalf("marketplace = %v", market)
	}
	entry, _ := plugins[0].(map[string]any)
	if entry["name"] != "hobb" || entry["source"] != "./plugin" {
		t.Errorf("marketplace entry = %v", entry)
	}
	manifest := readJSON(t, pluginDir+"/.claude-plugin/plugin.json")
	if manifest["name"] != "hobb" || manifest["version"] != mcp.ServerVersion {
		t.Errorf("plugin name and version = %v %v, want hobb %s", manifest["name"], manifest["version"], mcp.ServerVersion)
	}
	want := map[string]any{"hobb": map[string]any{"command": pluginShim, "args": []any{"mcp"}}}
	if !reflect.DeepEqual(manifest["mcpServers"], want) {
		t.Errorf("mcpServers = %v, want %v", manifest["mcpServers"], want)
	}
}

func TestPluginSkillIsShortAndNamesWhatToUse(t *testing.T) {
	b, err := os.ReadFile(pluginDir + "/skills/hobb/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if n := strings.Count(s, "\n"); n >= 60 {
		t.Errorf("SKILL.md has %d lines, want under 60", n)
	}
	for _, want := range []string{"---\nname: hobb\ndescription:", "`advise`", "`port`", "`ask`", "`kill_plan`", "`claim`",
		"`hobb reclaim`", "`hobb actions`", "`hobb archive keep <folder>`", "75"} {
		if !strings.Contains(s, want) {
			t.Errorf("SKILL.md does not say %q", want)
		}
	}
}

// shimBox is a fake machine for the shim: its own HOME, PATH folder and
// system folder, so a hobb installed here is never found.
type shimBox struct {
	t                     *testing.T
	shim, home, dir, syst string
	env                   []string
}

func newShimBox(t *testing.T) *shimBox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a POSIX sh script")
	}
	root := t.TempDir()
	b := &shimBox{t: t, home: filepath.Join(root, "home"), dir: filepath.Join(root, "path"), syst: filepath.Join(root, "system")}
	b.shim = filepath.Join(root, "plugin", "bin", "hobb")
	src, err := os.ReadFile(pluginDir + "/bin/hobb")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(pluginDir + "/bin/hobb"); err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("the shim is not executable: %v", err)
	}
	const system = "/usr/local/bin/hobb"
	if !strings.Contains(string(src), system) {
		t.Fatalf("the shim does not look at %s", system)
	}
	b.write(b.shim, strings.ReplaceAll(string(src), system, b.syst+"/hobb"))
	return b
}

func (b *shimBox) write(path, script string) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		b.t.Fatal(err)
	}
}

// fake writes a binary that says which one it is.
func (b *shimBox) fake(path, name string) {
	b.write(path, "#!/bin/sh\necho "+name+" \"$@\"\n")
}

func (b *shimBox) run(stdin string, args ...string) (stdout, stderr string, code int) {
	b.t.Helper()
	cmd := exec.Command(b.shim, args...)
	cmd.Env = append([]string{"HOME=" + b.home, "PATH=" + b.dir + ":/usr/bin:/bin"}, b.env...)
	cmd.Dir = b.t.TempDir()
	cmd.Stdin = strings.NewReader(stdin)
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), errs.String(), exit.ExitCode()
	}
	if err != nil {
		b.t.Fatal(err)
	}
	return out.String(), errs.String(), 0
}

func TestShimFindsTheBinaryInOrder(t *testing.T) {
	b := newShimBox(t)
	named := filepath.Join(b.home, "named")
	places := []struct{ path, name string }{
		{named, "named"},
		{b.home + "/.local/bin/hobb", "local"},
		{b.syst + "/hobb", "system"},
	}
	for _, p := range places {
		b.fake(p.path, p.name)
	}
	b.env = []string{"HOBB_BIN=" + named}
	for _, p := range places {
		out, errs, code := b.run("", "port", "a b")
		if out != p.name+" port a b\n" || code != 0 {
			t.Errorf("want %s: stdout %q, stderr %q, exit %d", p.name, out, errs, code)
		}
		if err := os.Remove(p.path); err != nil {
			t.Fatal(err)
		}
	}
}

// The hook takes its parent for the agent, so the shim must become the binary
// and not stay between them; stdin and the exit code go straight through.
func TestShimBecomesTheBinary(t *testing.T) {
	b := newShimBox(t)
	b.write(b.home+"/.local/bin/hobb", "#!/bin/sh\necho $PPID\ncat\nexit 75\n")
	out, _, code := b.run("event", "hook")
	if want := strconv.Itoa(os.Getpid()) + "\nevent"; out != want || code != 75 {
		t.Errorf("stdout %q exit %d, want %q exit 75", out, code, want)
	}
}

// A project can put folders of its own on PATH, node_modules/.bin among them:
// nothing found that way may run, the binary or a tool the shim uses.
func TestShimRunsNothingFromPATH(t *testing.T) {
	b := newShimBox(t)
	ran := filepath.Join(t.TempDir(), "ran")
	for _, name := range []string{"hobb", "head", "grep", "sh"} {
		b.write(filepath.Join(b.dir, name), "#!/bin/sh\necho "+name+" >>'"+ran+"'\n")
	}
	if out, _, code := b.run("", "hook"); out != "" || code != 0 {
		t.Errorf("without a binary: stdout %q, exit %d", out, code)
	}
	b.fake(b.home+"/.local/bin/hobb", "local")
	// A name that is not a full path would be looked for in the agent's folder.
	b.env = []string{"HOBB_BIN=hobb"}
	if out, errs, code := b.run("", "port"); out != "local port\n" || code != 0 {
		t.Errorf("stdout %q, stderr %q, exit %d", out, errs, code)
	}
	if what, err := os.ReadFile(ran); err == nil {
		t.Errorf("ran from PATH: %q", what)
	}
}

func TestShimIgnoresARelativeHobbBin(t *testing.T) {
	b := newShimBox(t)
	b.fake(b.home+"/.local/bin/hobb", "local")
	work := t.TempDir()
	b.fake(filepath.Join(work, "planted"), "planted")
	cmd := exec.Command(b.shim, "port")
	cmd.Env, cmd.Dir = []string{"HOME=" + b.home, "HOBB_BIN=./planted"}, work
	if out, err := cmd.Output(); err != nil || string(out) != "local port\n" {
		t.Errorf("%q, %v", out, err)
	}
}

// A copy of the shim in the binary's place must not run itself for ever.
func TestShimSkipsACopyOfItself(t *testing.T) {
	b := newShimBox(t)
	src, err := os.ReadFile(b.shim)
	if err != nil {
		t.Fatal(err)
	}
	b.write(b.home+"/.local/bin/hobb", string(src))
	b.fake(b.syst+"/hobb", "system")
	if out, errs, code := b.run("", "port"); out != "system port\n" || code != 0 {
		t.Errorf("stdout %q, stderr %q, exit %d", out, errs, code)
	}
}

func TestShimWithoutABinary(t *testing.T) {
	b := newShimBox(t)
	out, errs, code := b.run(`{"hook_event_name":"PreToolUse"}`, "hook")
	if out != "" || errs != "" || code != 0 {
		t.Errorf("hook: stdout %q, stderr %q, exit %d, want silence and 0", out, errs, code)
	}
	out, errs, code = b.run("", "mcp")
	if out != "" || code != 127 || strings.Count(errs, "\n") != 1 || !strings.Contains(errs, "install.sh") {
		t.Errorf("mcp: stdout %q, stderr %q, exit %d, want one line about install.sh and 127", out, errs, code)
	}
}

// Claude Code puts a plugin's bin folder on PATH, so the shim meets itself.
func TestShimNeverFindsItself(t *testing.T) {
	b := newShimBox(t)
	src, err := os.ReadFile(b.shim)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(b.home, "other-version")
	b.write(other+"/hobb", string(src))
	if err := os.MkdirAll(b.home+"/.local/bin", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.shim, b.home+"/.local/bin/hobb"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Dir(b.shim) + ":" + other + ":/usr/bin:/bin"
	b.env = []string{"HOBB_BIN=" + b.shim, "PATH=" + path}
	if _, errs, code := b.run("", "mcp"); code != 127 {
		t.Errorf("shims only: exit %d, stderr %q, want 127", code, errs)
	}
	b.fake(b.syst+"/hobb", "real")
	if out, errs, code := b.run("", "ps"); out != "real ps\n" || code != 0 {
		t.Errorf("binary behind the shims: stdout %q, stderr %q, exit %d", out, errs, code)
	}
}

// A relative PATH entry would run whatever an untrusted folder holds.
func TestShimIgnoresRelativePathEntries(t *testing.T) {
	b := newShimBox(t)
	cwd := t.TempDir()
	b.fake(cwd+"/hobb", "planted")
	cmd := exec.Command(b.shim, "mcp")
	cmd.Dir = cwd
	cmd.Env = []string{"PATH=:.:/usr/bin:/bin"}
	out, err := cmd.Output()
	var exit *exec.ExitError
	if len(out) != 0 || !errors.As(err, &exit) || exit.ExitCode() != 127 {
		t.Errorf("stdout %q, err %v, want nothing run and 127", out, err)
	}
}
