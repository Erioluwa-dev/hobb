package govern

import (
	"os"
	"testing"
)

// `watch --act --dry-run` lists the limits and promises to write nothing.
func TestListWritesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOBB_HOME", dir)
	if all, err := List(); err != nil || len(all) != 0 {
		t.Fatalf("%v %v", all, err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("reading left %v %v", left, err)
	}
}
