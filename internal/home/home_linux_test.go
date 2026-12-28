package home

import "testing"

func TestDirOnLinux(t *testing.T) {
	t.Setenv(Env, "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("HOME", "/home/me")
	for xdg, want := range map[string]string{
		"": "/home/me/.local/state/hobb", "/state": "/state/hobb", "relative": "/home/me/.local/state/hobb",
	} {
		t.Setenv("XDG_STATE_HOME", xdg)
		if d, err := Dir(); err != nil || d != want {
			t.Errorf("XDG_STATE_HOME=%q: got %q %v, want %q", xdg, d, err, want)
		}
	}
}
