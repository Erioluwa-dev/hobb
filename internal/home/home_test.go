package home

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestDir(t *testing.T) {
	t.Setenv(Env, `C:\fp`)
	if d, err := Dir(); err != nil || d != `C:\fp` {
		t.Fatalf("%q %v", d, err)
	}
	t.Setenv(Env, "")
	t.Setenv("LOCALAPPDATA", `C:\Users\me\AppData\Local`)
	if f, err := File("x.jsonl"); err != nil || f != filepath.Join(`C:\Users\me\AppData\Local`, "hobb", "x.jsonl") {
		t.Fatalf("%q %v", f, err)
	}
	t.Setenv("LOCALAPPDATA", "")
	if runtime.GOOS == "windows" {
		if _, err := Dir(); err == nil {
			t.Fatal("no error with neither variable set")
		}
		return
	}
	t.Setenv("HOME", "/home/me")
	for xdg, want := range map[string]string{"": "/home/me/.local/state/hobb", "/state": "/state/hobb"} {
		t.Setenv("XDG_STATE_HOME", xdg)
		if d, err := Dir(); err != nil || d != want {
			t.Fatalf("XDG_STATE_HOME=%q: %q %v, want %q", xdg, d, err, want)
		}
	}
}
