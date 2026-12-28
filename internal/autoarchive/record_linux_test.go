package autoarchive_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
)

// A prompt can arrive while the other records are still being read.
func TestReadRecordSeesAPromptThatLandedDuringASlowRead(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(sessions, "100.json")
	write := func(status string) error {
		return os.WriteFile(own, []byte(`{"pid":100,"procStart":"5","sessionId":"`+idA+`","status":"`+status+`"}`), 0o600)
	}
	if err := write("idle"); err != nil {
		t.Fatal(err)
	}
	// Sorted after the own record, and reading it waits for a writer.
	slow := filepath.Join(sessions, "slow.json")
	if err := syscall.Mkfifo(slow, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		// Opens only once the slow file is being read.
		f, err := os.OpenFile(slow, os.O_WRONLY, 0)
		if err != nil {
			done <- err
			return
		}
		err = write("busy")
		f.Close()
		done <- err
	}()
	r, err := autoarchive.ReadRecord(100, 5)
	if werr := <-done; werr != nil {
		t.Fatal(werr)
	}
	if err != nil || r.Status != "busy" {
		t.Fatalf("%+v %v, want the new status", r, err)
	}
}
