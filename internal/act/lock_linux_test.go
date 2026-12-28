package act_test

import (
	"path/filepath"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/act"
)

func TestOnlyOneHoldsTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "act.lock")
	release, ok, err := act.Lock(path)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, ok, err := act.Lock(path); ok || err != nil {
		t.Fatalf("second: %v %v", ok, err)
	}
	release()
	if release, ok, err = act.Lock(path); !ok || err != nil {
		t.Fatalf("after release: %v %v", ok, err)
	}
	release()
}
