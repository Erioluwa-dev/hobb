//go:build linux

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestIgnoreInKeepsOnlyHookShellsAndHobb(t *testing.T) {
	agentPid := int32(900)
	agentCreated := int64(1000)
	entry := func(pid int32, name string) chainEntry {
		return chainEntry{pid: pid, name: name, created: agentCreated}
	}
	t.Run("shells and hobb", func(t *testing.T) {
		for _, name := range []string{"sh", "bash", "dash", "zsh", "hobb"} {
			chain := []chainEntry{
				entry(1, "hook"),
				entry(2, name),
				entry(agentPid, "agent"),
			}
			ignore, ok := ignoreIn(chain, agentPid, agentCreated)
			if !ok {
				t.Fatalf("%s: chain did not reach agent", name)
			}
			if !ignore[1] || !ignore[2] || ignore[agentPid] {
				t.Fatalf("%s: ignore = %v", name, ignore)
			}
		}
	})
	t.Run("unexpected ancestor", func(t *testing.T) {
		for _, name := range []string{"python", "node", "claude", "powershell", "cmd"} {
			chain := []chainEntry{
				entry(1, "hook"),
				entry(2, name),
				entry(agentPid, "agent"),
			}
			ignore, ok := ignoreIn(chain, agentPid, agentCreated)
			if !ok {
				t.Fatalf("%s: chain did not reach agent", name)
			}
			if !ignore[1] || ignore[2] {
				t.Fatalf("%s: ignore = %v", name, ignore)
			}
		}
	})
	t.Run("four levels", func(t *testing.T) {
		chain := []chainEntry{
			entry(1, "hobb"),
			entry(2, "bash"),
			entry(3, "bash"),
			entry(4, "bash"),
			entry(5, "bash"),
			entry(agentPid, "agent"),
		}
		ignore, ok := ignoreIn(chain, agentPid, agentCreated)
		if !ok {
			t.Fatal("chain did not reach agent")
		}
		for _, pid := range []int32{1, 2, 3, 4} {
			if !ignore[pid] {
				t.Errorf("pid %d at or above 4 levels was not ignored: %v", pid, ignore)
			}
		}
		if ignore[5] {
			t.Errorf("pid 5 below 4 levels was ignored: %v", ignore)
		}
	})
	t.Run("agent must match", func(t *testing.T) {
		chain := []chainEntry{
			entry(1, "hobb"),
			{pid: agentPid, name: "agent", created: agentCreated + agentTolerance + 1},
		}
		if _, ok := ignoreIn(chain, agentPid, agentCreated); ok {
			t.Fatal("recycled agent pid matched")
		}
		if _, ok := ignoreIn(chain, 12345, agentCreated); ok {
			t.Fatal("chain without agent matched")
		}
	})
}

func TestFreshSeesARealNewProcess(t *testing.T) {
	created := createdOf(t, int32(os.Getppid()))
	// Mark before the shell could have started the process; boot-time
	// rounding in gopsutil can put a just-started process slightly behind wall
	// time, as it does for real marks.
	since := time.Now().UnixMilli() - 1000
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	fresh, err := Fresh(since, int32(os.Getppid()), created)
	if err != nil {
		t.Fatal(err)
	}
	if !fresh {
		t.Fatalf("new process was not seen: pid=%d since=%d %s", cmd.Process.Pid, since, freshCandidates(since, int32(os.Getppid()), created))
	}
}

func TestFreshIgnoresHookAndItsShellParent(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFreshHelper$", "--")
	cmd.Env = append(os.Environ(), "HOBB_FRESH_ROLE=agent")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
}

func TestFreshTreatsUnexpectedAncestorAsFresh(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFreshHelper$", "--")
	cmd.Env = append(os.Environ(), "HOBB_FRESH_ROLE=other")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
}

func TestFreshHelper(t *testing.T) {
	role := os.Getenv("HOBB_FRESH_ROLE")
	if role == "" {
		return
	}
	if err := runFreshRole(role); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runFreshRole(role string) error {
	switch role {
	case "agent":
		created, err := pidCreated(int32(os.Getpid()))
		if err != nil {
			return err
		}
		since := time.Now().UnixMilli() - 1000
		cmd := exec.Command("sh", "-c", `"$1" -test.run=^TestFreshHelper$ --; exit $?`, "sh", os.Args[0])
		cmd.Env = append(os.Environ(),
			"HOBB_FRESH_ROLE=hook",
			"HOBB_SINCE="+strconv.FormatInt(since, 10),
			"HOBB_AGENT_PID="+strconv.FormatInt(int64(os.Getpid()), 10),
			"HOBB_AGENT_CREATED="+strconv.FormatInt(created, 10),
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("shell hook: %w\n%s", err, out)
		}
		return nil
	case "other":
		created, err := pidCreated(int32(os.Getpid()))
		if err != nil {
			return err
		}
		since := time.Now().UnixMilli() - 1000
		return spawnRole("quiet", since, int32(os.Getpid()), created)
	case "quiet":
		since, _ := strconv.ParseInt(os.Getenv("HOBB_SINCE"), 10, 64)
		agentPid, _ := strconv.ParseInt(os.Getenv("HOBB_AGENT_PID"), 10, 32)
		agentCreated, _ := strconv.ParseInt(os.Getenv("HOBB_AGENT_CREATED"), 10, 64)
		bt, err := bootTime()
		if err != nil {
			return err
		}
		ignore, ok, err := ignoreChain(bt, int32(agentPid), agentCreated)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("chain did not reach agent: %s", freshCandidates(since, int32(agentPid), agentCreated))
		}
		if !ignore[int32(os.Getpid())] || ignore[int32(os.Getppid())] || ignore[int32(agentPid)] {
			return fmt.Errorf("ignore set %v wrong for hook %d other parent %d agent %d", ignore, os.Getpid(), os.Getppid(), agentPid)
		}
		fresh, err := Fresh(since, int32(agentPid), agentCreated)
		if err != nil {
			return err
		}
		if !fresh {
			return fmt.Errorf("new non-shell ancestor was not seen")
		}
		return nil
	case "hook":
		since, _ := strconv.ParseInt(os.Getenv("HOBB_SINCE"), 10, 64)
		agentPid, _ := strconv.ParseInt(os.Getenv("HOBB_AGENT_PID"), 10, 32)
		agentCreated, _ := strconv.ParseInt(os.Getenv("HOBB_AGENT_CREATED"), 10, 64)
		bt, err := bootTime()
		if err != nil {
			return err
		}
		ignore, ok, err := ignoreChain(bt, int32(agentPid), agentCreated)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("chain did not reach agent: %s", freshCandidates(since, int32(agentPid), agentCreated))
		}
		if !ignore[int32(os.Getpid())] || !ignore[int32(os.Getppid())] || ignore[int32(agentPid)] {
			return fmt.Errorf("ignore set %v wrong for hook %d shell %d agent %d", ignore, os.Getpid(), os.Getppid(), agentPid)
		}
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			return err
		}
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()
		fresh, err := Fresh(since, int32(agentPid), agentCreated)
		if err != nil {
			return err
		}
		if !fresh {
			return fmt.Errorf("real new process was missed")
		}
		return nil
	}
	return fmt.Errorf("unknown role %q", role)
}

func freshCandidates(since int64, agentPid int32, agentCreated int64) string {
	btime, _ := bootTime()
	ignore, ok, err := ignoreChain(btime, agentPid, agentCreated)
	out := fmt.Sprintf("btime=%d ignore=%v ok=%v err=%v self=%d parent=%d since=%d", btime, ignore, ok, err, os.Getpid(), os.Getppid(), since)
	ents, _ := os.ReadDir("/proc")
	for _, ent := range ents {
		n, err := strconv.ParseInt(ent.Name(), 10, 32)
		if err != nil || n <= 0 {
			continue
		}
		if ignore[int32(n)] {
			continue
		}
		_, created, err := readProcStat(int32(n), btime)
		if err != nil {
			continue
		}
		if created+bootSlack >= since {
			out += fmt.Sprintf(" cand[%d created=%d]", n, created)
		}
	}
	return out
}

func pidCreated(pid int32) (int64, error) {
	procs, err := List()
	if err != nil {
		return 0, err
	}
	for _, p := range procs {
		if p.Pid == pid {
			return p.Created, nil
		}
	}
	return 0, fmt.Errorf("pid %d not found", pid)
}

func spawnRole(role string, since int64, agentPid int32, agentCreated int64) error {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFreshHelper$", "--")
	cmd.Env = append(os.Environ(),
		"HOBB_FRESH_ROLE="+role,
		"HOBB_SINCE="+strconv.FormatInt(since, 10),
		"HOBB_AGENT_PID="+strconv.FormatInt(int64(agentPid), 10),
		"HOBB_AGENT_CREATED="+strconv.FormatInt(agentCreated, 10),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", role, err, out)
	}
	return nil
}
