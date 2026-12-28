package home

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateIsPrivate(t *testing.T) {
	rights := func(path string, want os.FileMode) {
		t.Helper()
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", path, st.Mode().Perm(), err, want)
		}
	}
	base := filepath.Join(t.TempDir(), "state")
	t.Setenv(Env, base)
	file := filepath.Join(base, "x.jsonl")
	if err := Append(file, []byte("one")); err != nil {
		t.Fatal(err)
	}
	rights(base, 0o700)
	rights(file, 0o600)
	// As an earlier version left them.
	for path, mode := range map[string]os.FileMode{base: 0o755, file: 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := Append(file, []byte("two")); err != nil {
		t.Fatal(err)
	}
	rights(base, 0o700)
	rights(file, 0o600)
	if b, err := os.ReadFile(file); err != nil || string(b) != "one\ntwo\n" {
		t.Errorf("%q %v", b, err)
	}
	if err := Folder(filepath.Join(base, "sub", "y")); err != nil {
		t.Fatal(err)
	}
	rights(filepath.Join(base, "sub"), 0o700)
}

func TestChosenAndSharedFoldersKeepTheirRights(t *testing.T) {
	shared, chosen := t.TempDir(), t.TempDir()
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(chosen, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(Env, shared)
	for _, dir := range []string{shared, chosen} {
		before, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := Append(filepath.Join(dir, "kills.jsonl"), []byte("x")); err != nil {
			t.Fatal(err)
		}
		if after, err := os.Stat(dir); err != nil || after.Mode() != before.Mode() {
			t.Errorf("%s went from %v to %v", dir, before.Mode(), after.Mode())
		}
	}
}
