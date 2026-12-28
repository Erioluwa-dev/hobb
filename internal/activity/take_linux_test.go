package activity

import (
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestParseStatWithHostileName(t *testing.T) {
	s, ok := parseStat([]byte("12 (a) R (b) S 7 1 1 0 -1 0 0 0 0 0 30 12 0 0 20 0 1 0 4242 0 0"))
	if !ok || s.comm != "a) R (b" || s.ppid != 7 || s.cpu != 42 || s.born != 4242 {
		t.Fatalf("%+v %v", s, ok)
	}
	if _, ok := parseStat([]byte("12 (x) Z 7 1 1 0 -1 0 0 0 0 0 30 12 0 0 20 0 1 0 4242 0 0")); ok {
		t.Fatal("a zombie is not running")
	}
}

// The reader must find a real detached process, its marker, CPU use and port.
func TestReadRealProcesses(t *testing.T) {
	const id = "cccccccc-0000-4000-8000-000000000003"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	f, err := l.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command("sh", "-c", "while :; do :; done")
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_SESSION_ID="+id, "CLAUDE_PID=1")
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	procs, _, _, err := readProcs("/proc", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	p := procs[int32(cmd.Process.Pid)]
	if p == nil || p.Env.Claude != id || p.Env.ClaudePid != 1 || p.CPU < 5 || p.Private == 0 {
		t.Fatalf("%+v", p)
	}
	if port := uint32(l.Addr().(*net.TCPAddr).Port); !slices.Contains(p.Ports, port) {
		t.Fatalf("ports %v, want %d", p.Ports, port)
	}
	if d := time.Since(p.Started); d < -2*time.Second || d > 10*time.Second {
		t.Fatalf("started %v ago", d)
	}
}

// Only the session ids come back from a real process's environment.
func TestSessionIDsOfOneProcess(t *testing.T) {
	const claude, codex = "cccccccc-0000-4000-8000-000000000004", "dddddddd-0000-4000-8000-000000000005"
	cmd := exec.Command("cat")
	cmd.Env = []string{"SECRET=not this", "CODEX_THREAD_ID=" + codex, "CLAUDE_CODE_SESSION_ID=" + claude}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Start returns before the kernel has finished laying out the child's
	// environment; an echo shows the child is running.
	if _, err := in.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	pid := int32(cmd.Process.Pid)
	got := SessionIDs(pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !slices.Equal(got, []string{claude, codex}) {
		t.Fatalf("%v", got)
	}
	if got := SessionIDs(pid); got != nil {
		t.Fatalf("a gone process: %v", got)
	}
}
