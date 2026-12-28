package platform

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

func TestTerminatorKillsOnlyTheSnapshotProcess(t *testing.T) {
	cmd := exec.Command("ping", "-n", "60", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	exited := false
	t.Cleanup(func() {
		if !exited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	pid := int32(cmd.Process.Pid)

	procs, err := List()
	if err != nil {
		t.Fatal(err)
	}
	var created int64
	for _, p := range procs {
		if p.Pid == pid {
			created = p.Created
		}
	}
	if created == 0 {
		t.Fatalf("sleeper %d not in the process list", pid)
	}

	var reused *kill.ReusedError
	if err := (Terminator{}).Kill(pid, created+1); !errors.As(err, &reused) || reused.Created != created {
		t.Fatalf("mismatched creation time: got %v, want ReusedError carrying %d", err, created)
	}
	if err := (Terminator{}).Kill(pid, created); err != nil {
		t.Fatalf("kill: %v", err)
	}
	// Wait reports the terminate; it also proves the mismatched call above
	// left the process running.
	if err := cmd.Wait(); err == nil {
		t.Fatal("sleeper exited cleanly, so it was not terminated by Kill")
	}
	exited = true
	if err := (Terminator{}).Kill(pid, created); !errors.Is(err, kill.ErrGone) {
		t.Fatalf("second kill: got %v, want ErrGone", err)
	}
}
