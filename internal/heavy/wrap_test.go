package heavy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const id = "abcd1234-ef56"

func TestPrelude(t *testing.T) {
	got := Prelude("/opt/my tools/it's/hobb", id, true, 10*time.Second)
	want := `! '/opt/my tools/it'\''s/hobb' enter --session 'abcd1234-ef56' --gate --background --wait 10s </dev/null || exit 75`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = Prelude("/bin/hobb", id, false, 0)
	want = `! '/bin/hobb' enter --session 'abcd1234-ef56' --gate </dev/null || exit 75`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestWrapRefuses(t *testing.T) {
	wrapped, ok := Wrap("make", "/opt/a b/fp", id, false, 0)
	if !ok || !strings.HasSuffix(wrapped, "\nmake") {
		t.Fatalf("Wrap(make) = %q, %v", wrapped, ok)
	}
	for _, c := range []struct{ cmd, exe, id string }{
		{wrapped, "/opt/a b/fp", id},
		{"hobb enter --session " + id + " && make", "/bin/hobb", id},
		{"make", "hobb", id},
		{"make", "/bin/hobb", "short"},
		{"make", "/bin/hobb", "has space in it"},
		{"make", "/bin/hobb", "abcdefgh';rm"},
		{"make", "/bin/hobb", strings.Repeat("a", 65)},
		{"echo $?; make", "/bin/hobb", id},
		{"echo \"rc=${PIPESTATUS[0]}\" && make", "/bin/hobb", id},
		{"cd $_ && make", "/bin/hobb", id},
		{"!!", "/bin/hobb", id},
		{"{\necho $?\n}; make", "/bin/hobb", id},
		{"# again\nrc=$?; make", "/bin/hobb", id},
		{"go test | echo \"$?\"", "/bin/hobb", id},
		{"make |\necho $?", "/bin/hobb", id},
		{"make 2>&1 | tee log | echo ${PIPESTATUS[0]}", "/bin/hobb", id},
		{"make |& echo $_", "/bin/hobb", id},
		{"cat <<EOF\nrc=$?\nEOF\nmake", "/bin/hobb", id},
		{"make; echo $LINENO", "/bin/hobb", id},
		{"make && echo \"at ${BASH_LINENO[0]}\"", "/bin/hobb", id},
		{"make\n(( LINENO > 3 ))", "/bin/hobb", id},
	} {
		if got, ok := Wrap(c.cmd, c.exe, c.id, false, 0); ok {
			t.Errorf("Wrap(%q, %q, %q) = %q, want refusal", c.cmd, c.exe, c.id, got)
		}
	}
	for _, cmd := range []string{"make; echo $?", "make $_FLAGS", "go test ./... && echo ${PIPESTATUS[0]}",
		"make 2>&1 | tee log; echo $?", "make &>log || echo $?", "make | tee log\necho ${PIPESTATUS[0]}", "make & echo $_"} {
		if _, ok := Wrap(cmd, "/bin/hobb", id, false, 0); !ok {
			t.Errorf("Wrap(%q) refused", cmd)
		}
	}
}

func needBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a Unix bash")
	}
	return bash
}

// Every wrapped heavy command must still be valid shell.
func TestWrappedSyntax(t *testing.T) {
	bash := needBash(t)
	valid := func(s string) ([]byte, error) {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(s)
		return cmd.CombinedOutput()
	}
	for _, c := range table {
		// Some heavy rows end in an unfinished quote on purpose.
		if _, err := valid(c.cmd); c.kind == "" || err != nil {
			continue
		}
		wrapped, ok := Wrap(c.cmd, "/opt/it's here/hobb", id, true, time.Minute)
		if !ok {
			t.Errorf("Wrap(%q) refused", c.cmd)
			continue
		}
		if out, err := valid(wrapped); err != nil {
			t.Errorf("bash -n %q: %v %s", wrapped, err, out)
		}
	}
}

// A real shell with a stand-in for enter: only its success, which --gate keeps
// for a refusal, stops the command. Every way of failing lets it run.
func TestPreludeInBash(t *testing.T) {
	bash := needBash(t)
	dir := filepath.Join(t.TempDir(), "a b's")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "enter")
	script := "#!/bin/sh\ncat >/dev/null\nexit ${FAKE_EXIT}\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cmd, want string
		code      int
	}{
		{"cd sub && basename \"$PWD\"", "sub\n", 0},
		{"set -e\nfalse\necho no", "", 1},
		{"cat <<'EOF'\n$HOME 'q'\nEOF", "$HOME 'q'\n", 0},
		{"echo one\necho two", "one\ntwo\n", 0},
		{"echo bg &\nwait", "bg\n", 0},
		{"echo bg & wait", "bg\n", 0},
		{"true &", "", 0},
		{"read x; echo \"[$x]\"", "[from stdin]\n", 0},
		{"exit 3", "", 3},
	} {
		for _, enter := range []string{"0", "75", "1", "2", "127", "137", "missing"} {
			exe := fake
			if enter == "missing" {
				exe += "-gone"
			}
			wrapped, ok := Wrap(c.cmd, exe, id, false, 0)
			if !ok {
				t.Fatalf("Wrap(%q) refused", c.cmd)
			}
			for _, pre := range []string{"", "set -e\n"} {
				cmd := exec.Command(bash, "-c", pre+wrapped)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "FAKE_EXIT="+enter)
				cmd.Stdin = strings.NewReader("from stdin\n")
				out, err := cmd.Output()
				code := 0
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				want, wantCode := c.want, c.code
				if enter == "0" {
					want, wantCode = "", 75
				}
				if string(out) != want || code != wantCode {
					t.Errorf("%senter=%s %q: got %q exit %d, want %q exit %d", pre, enter, c.cmd, out, code, want, wantCode)
				}
			}
		}
	}
}

func FuzzHeavyAndWrap(f *testing.F) {
	for _, c := range table {
		f.Add(c.cmd)
	}
	for _, s := range []string{"$(", "`", "\"$(\"", "<<", "<<-", "<<''\n", "\\", "$'", "$((", "((", ">&", "bash -c", "timeout", "env -u", "a()", "${"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		kind, ok := Heavy(cmd)
		if ok != (kind != "") {
			t.Fatalf("Heavy(%q) = %q, %v", cmd, kind, ok)
		}
		if out, ok := Wrap(cmd, "/bin/hobb", id, false, time.Second); ok && !strings.HasSuffix(out, "\n"+cmd) {
			t.Fatalf("Wrap(%q) = %q", cmd, out)
		}
	})
}

// Whenever Wrap agrees, a real shell must print and exit the same with the
// added line as without it. The failing command before both stands for what an
// earlier call left behind.
func TestWrapChangesNothingACommandReads(t *testing.T) {
	bash := needBash(t)
	fake := filepath.Join(t.TempDir(), "enter")
	// With --gate, any failure of enter admits the command.
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(script string) (string, int) {
		out, err := exec.Command(bash, "-c", script).Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	const before = "false earlier\n"
	for _, c := range []struct {
		cmd     string
		refused bool
	}{
		{`{ true; :; } | echo "$?"`, true},
		{`( true; : ) | echo $?`, true},
		{"{ true\n:\n} | echo $_", true},
		{`time { true; :; } | echo $?`, true},
		{`! { true; :; } | echo $?`, true},
		{`if true; then :; fi | echo $?`, true},
		{`for i in 1; do :; done | echo $?`, true},
		{`while false; do :; done | echo $?`, true},
		{`until true; do :; done | echo $?`, true},
		{`case x in x) :;; esac | echo $?`, true},
		{`f() { :; }; echo $?`, true},
		{`function f { :; }; echo $?`, true},
		{`[[ -n x && $? == 1 ]] && echo kept`, true},
		{`echo ${unset:-a;b} $?`, true},
		{`true | { :; echo $?; }`, true},
		{`true; echo $?`, false},
		{`false; echo $?`, false},
		{`true && echo ${PIPESTATUS[0]}`, false},
		{`true; { echo $?; }`, false},
		{`true; (echo $?)`, false},
		{`{ true; :; } | cat; echo done`, false},
		{`echo ${HOME:+set}; echo $?`, false},
	} {
		wrapped, ok := Wrap(c.cmd, fake, id, false, 0)
		if ok == c.refused {
			t.Errorf("Wrap(%q) agreed: %v", c.cmd, ok)
		}
		if !ok {
			continue
		}
		out, code := run(before + c.cmd)
		if got, gotCode := run(before + wrapped); got != out || gotCode != code {
			t.Errorf("%q: %q exit %d with the line, %q exit %d without", c.cmd, got, gotCode, out, code)
		}
	}
}
