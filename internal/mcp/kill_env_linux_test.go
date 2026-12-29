//go:build linux

package mcp

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

const envOnlySID = "abcdef12-0000-4000-8000-000000000009"

// A group whose only link to a session is the id in its environment must not
// enter that session's plan or be killed when the plan is confirmed.
func TestKillSessionIgnoresEnvironmentOnlyGroup(t *testing.T) {
	h := newHarness(t)
	now := h.clock.Now()
	started := now.Add(-time.Hour).UnixMilli()

	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_SESSION_ID="+envOnlySID)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	envPid := int32(cmd.Process.Pid)
	// Just after Start, /proc can still show the parent's environment.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", envPid))
		if bytes.Contains(env, []byte(envOnlySID)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child's environment never appeared")
		}
	}

	goSlashPath := filepath.ToSlash(wtA)
	h.snap.mu.Lock()
	h.snap.procs = append(h.snap.procs, fakeProc{
		info:   model.ProcInfo{Pid: envPid, PPid: 150, Name: "node.exe", Created: started},
		detail: model.Detail{Cwd: goSlashPath, Cmdline: "node env-server.js", PrivateBytes: 20 << 20},
	})
	h.snap.mu.Unlock()

	sessPath := filepath.Join(h.home, "sessions.jsonl")
	for _, ev := range []session.Event{
		{Kind: session.Start, Time: now.Add(-2 * time.Hour), Session: envOnlySID, Agent: "claude", AgentPid: 900, AgentCreated: started, Worktree: wtA},
		{Kind: session.Launch, Time: now, Session: envOnlySID, Root: devPid, RootCreated: started, Proven: true},
	} {
		if err := session.Append(sessPath, ev); err != nil {
			t.Fatal(err)
		}
	}

	var groups []model.Group
	h.mustOK("ps", map[string]any{"all": true}).data(t, &groups)
	var envGroup *model.Group
	for i := range groups {
		if groups[i].Root == envPid {
			envGroup = &groups[i]
		}
	}
	if envGroup == nil {
		t.Fatalf("ps did not show environment group %d: %+v", envPid, groups)
	}
	if envGroup.Session != envOnlySID || !envGroup.SessionEnv || envGroup.SessionProven {
		t.Fatalf("environment group attribution = %+v, want Session %s, SessionEnv true, SessionProven false", envGroup, envOnlySID)
	}

	var p planOut
	h.mustOK("kill_plan", map[string]any{"session": envOnlySID}).data(t, &p)
	if p.Killable != 1 || p.Processes != 2 || len(p.Items) != 1 || p.Items[0].Root != devPid {
		t.Fatalf("session plan = %+v, want only proven group %d", p, devPid)
	}
	var c confirmView
	h.mustOK("kill_confirm", map[string]any{"token": p.Token}).data(t, &c)
	if c.KilledProcs != 2 || !slices.Equal(h.killer.killed, []int32{childPid, devPid}) {
		t.Fatalf("confirm killed %v (%+v), want %v", h.killer.killed, c, []int32{childPid, devPid})
	}
	if slices.Contains(h.killer.killed, envPid) {
		t.Fatalf("environment-only group %d was killed", envPid)
	}
}
