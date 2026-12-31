//go:build linux

package fleet

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNvidiaSMITimeoutBoundsOrphanedPipe(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "nvidia-smi")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 5 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := nvidiaSMICommand(ctx).Output(); err == nil {
		t.Fatal("got nil error, want timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Output took %v, want under 2s", elapsed)
	}
}
