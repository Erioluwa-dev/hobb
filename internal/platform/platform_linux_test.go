package platform

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

func createdOf(t *testing.T, pid int32) int64 {
	t.Helper()
	procs, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if p.Pid == pid {
			return p.Created
		}
	}
	t.Fatalf("pid %d not in the process list", pid)
	return 0
}

func TestTerminatorKillsOnlyTheSnapshotProcess(t *testing.T) {
	cases := map[string][]string{
		"sigterm":         {"sleep", "60"},
		"ignores sigterm": {"sh", "-c", "trap '' TERM; echo ready; while :; do sleep 1; done"},
	}
	for name, argv := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(argv[0], argv[1:]...)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			if argv[0] == "sh" {
				if _, err := out.Read(make([]byte, 6)); err != nil {
					t.Fatal(err)
				}
			}
			pid := int32(cmd.Process.Pid)
			created := createdOf(t, pid)

			var reused *kill.ReusedError
			if err := (Terminator{}).Kill(pid, created+1); !errors.As(err, &reused) || reused.Created != created {
				t.Fatalf("mismatched creation time: got %v", err)
			}
			if err := (Terminator{}).Kill(pid, created); err != nil {
				t.Fatalf("kill: %v", err)
			}
			// Still a zombie here, then reaped: gone both times.
			if err := (Terminator{}).Kill(pid, created); !errors.Is(err, kill.ErrGone) {
				t.Fatalf("zombie: got %v, want ErrGone", err)
			}
			if err := cmd.Wait(); err == nil {
				t.Fatal("exited cleanly, so it was not terminated by Kill")
			}
			if err := (Terminator{}).Kill(pid, created); !errors.Is(err, kill.ErrGone) {
				t.Fatalf("reaped: got %v, want ErrGone", err)
			}
		})
	}
}

func TestRealName(t *testing.T) {
	for _, c := range [][3]string{
		{"2.1.355", "/root/.local/share/claude/versions/2.1.355", "claude"},
		{"node-MainThread", "/usr/bin/node", "node"},
		{"bash", "/usr/bin/bash", "bash"},
	} {
		if got := realName(c[0], c[1]); got != c[2] {
			t.Errorf("realName(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestExecPid(t *testing.T) {
	if got := execPid([]byte("A=1\x00SYSTEMD_EXEC_PID=42\x00")); got != 42 {
		t.Fatalf("got %d", got)
	}
	if got := execPid([]byte("A=1\x00")); got != 0 {
		t.Fatalf("got %d", got)
	}
}

func TestParsePrivate(t *testing.T) {
	if got := parsePrivate("VmSize:\t 9999 kB\nRssAnon:\t  10 kB\nRssFile:\t 7 kB\nVmSwap:\t 2 kB\n"); got != 12*1024 {
		t.Fatalf("got %d", got)
	}
}
