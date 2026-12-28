package hook

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Opening a pipe nobody writes to would hang the agent's tool call.
func TestUserSettingsNeverOpenAPipe(t *testing.T) {
	for _, linked := range []bool{false, true} {
		dir := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
		path := filepath.Join(dir, "settings.json")
		pipe := path
		if linked {
			pipe = filepath.Join(dir, "pipe")
			if err := os.Symlink(pipe, path); err != nil {
				t.Fatal(err)
			}
		}
		if err := syscall.Mkfifo(pipe, 0o600); err != nil {
			t.Fatal(err)
		}
		held := make(chan bool, 1)
		go func() { held <- UserSettings().Holds("", "make") }()
		select {
		case got := <-held:
			if !got {
				t.Errorf("linked %v: a pipe holds nothing back", linked)
			}
		case <-time.After(5 * time.Second):
			// Let the stuck reader go.
			if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				w.Close()
			}
			t.Fatalf("linked %v: reading the settings hung", linked)
		}
	}
}
