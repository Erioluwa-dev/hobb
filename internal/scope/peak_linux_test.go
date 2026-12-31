package scope_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

func TestJobPeakReadsMemoryPeakFile(t *testing.T) {
	b, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", gib, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.CgroupRoot, j.Scope)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.peak"), []byte("123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := j.Peak()
	if err != nil || got != 123456789 {
		t.Errorf("peak %d, %v", got, err)
	}
	if err := os.Remove(filepath.Join(dir, "memory.peak")); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Peak(); err == nil {
		t.Error("read a missing memory.peak")
	}
	_ = b
}

func TestJobPeakWithoutAScopeFails(t *testing.T) {
	var j scope.Job
	if _, err := j.Peak(); err == nil {
		t.Error("peak of a job with no scope succeeded")
	}
}
