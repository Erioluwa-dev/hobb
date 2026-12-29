package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

func TestAppendFailsWhenLockHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	lock, err := home.TryLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := Append(path, Event{Kind: Start, Session: "example"}); err == nil {
		t.Fatal("append succeeded under held lock")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file exists or stat failed: %v", err)
	}
}
