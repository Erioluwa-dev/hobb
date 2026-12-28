package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/hook"
)

func TestHooksPrintNamesTheRulesBesideTheJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := hooksCmd([]string{"print"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, &errOut)
	}
	if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "permissions") {
		t.Fatalf("stdout %q", &out)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"Bash(" + exe + " enter:*)", "Bash(exit 75)"} {
		// Quoted as in the settings file, where a Windows path doubles its backslashes.
		if !strings.Contains(errOut.String(), strconv.Quote(w)) {
			t.Errorf("%q lacks %q", &errOut, w)
		}
	}
}

func TestUserSettingsFollowTheConfigFolder(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if got := hook.UserSettings().UserDir; got != dir {
		t.Fatalf("%q", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if got := hook.UserSettings().UserDir; got != filepath.Join(home, ".claude") {
		t.Fatalf("%q", got)
	}
}
