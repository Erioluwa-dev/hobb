//go:build !linux && !windows

package platform

import (
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

func TestTerminatorFailsClosedWithoutIdentityVerification(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	pid := int32(cmd.Process.Pid)
	procs, err := List()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	var created int64
	for _, p := range procs {
		if p.Pid == pid {
			created = p.Created
		}
	}
	if created == 0 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("sleeper %d not in the process list", pid)
	}

	err = (Terminator{}).Kill(pid, created)
	if err == nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("Kill succeeded without a way to verify the process identity")
	}
	var reused *kill.ReusedError
	if errors.Is(err, kill.ErrGone) || errors.As(err, &reused) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("Kill returned %v, which callers treat as gone or reused rather than a failure", err)
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		t.Fatalf("Kill returned %v but ended the process", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sleeper did not exit after cleanup")
	}
}
