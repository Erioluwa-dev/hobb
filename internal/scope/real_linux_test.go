package scope_test

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// TestRealScope uses the real service manager, in a slice of its own. It runs
// only when asked for: HOBB_REAL=1.
func TestRealScope(t *testing.T) {
	if os.Getenv("HOBB_REAL") == "" {
		t.Skip("set HOBB_REAL=1 to run this against systemd")
	}
	t.Setenv(home.Env, t.TempDir())
	e := scope.New()
	e.Slice = fmt.Sprintf("hobbtrial%d.slice", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("systemctl", "stop", e.Slice).Run() })
	// Holds 120 MiB for a while after its parent shell has ended.
	c := exec.Command("sh", "-c", `read go; python3 -c 'import time; x=b"a"*(120<<20); time.sleep(4)' & exit 0`)
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := int32(c.Process.Pid)
	j, err := e.Start(pid, scope.Request{Session: "trial-session", Memory: 300 << 20, CPUs: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	show, err := exec.Command("systemctl", "show", j.ID, "-p", "MemoryMax,CPUWeight,Slice").Output()
	if err != nil || !strings.Contains(string(show), "MemoryMax=314572800") || !strings.Contains(string(show), "CPUWeight=100") || !strings.Contains(string(show), e.Slice) {
		t.Errorf("%s %v", show, err)
	}
	if n := e.Outstanding(); n < 280<<20 {
		t.Errorf("before it grows %d MiB are outstanding, want nearly 300", n>>20)
	}
	fmt.Fprintln(in, "go")
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	used, err := j.Used()
	if n := e.Outstanding(); err != nil || used < 110<<20 || n > 190<<20 || n < 100<<20 {
		t.Errorf("the shell has ended, its child holds %d MiB: %d MiB outstanding, %v", used>>20, n>>20, err)
	}
	time.Sleep(4 * time.Second)
	if n := e.Outstanding(); n != 0 {
		t.Errorf("empty, and still holds %d MiB", n>>20)
	}
}
