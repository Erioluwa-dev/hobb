//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/session"
)

// SessionEnd stops a proven recorded launch but never a group that its
// environment merely names.
func TestEndKillIgnoresEnvironmentOnlyGroup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	now := time.UnixMilli(10000)
	if err := session.Append(sessPath, session.Event{
		Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
		Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.Append(sessPath, session.Event{
		Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID,
		Root: 40, RootCreated: 4000, Proven: true,
	}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_SESSION_ID="+testSID)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	envPid := int32(cmd.Process.Pid)
	waitForEnv(t, envPid, testSID)

	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node proven-server.js")
	snap.listen(40)
	snap.add(envPid, 45, 4100, "node.exe", testWtA, "node env-server.js")
	snap.listen(envPid)

	k := newFakeKiller(snap)
	d := fakeEndDeps(snap, k, now)
	var out, errOut bytes.Buffer
	code := hookCmdWith(nil, strings.NewReader(`{"session_id":"`+testSID+`","hook_event_name":"SessionEnd","reason":"logout"}`), &out, &errOut, d)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if !slices.Equal(k.killed, []int32{40}) {
		t.Fatalf("killed = %v, want only proven root 40", k.killed)
	}
	if _, ok := k.live[envPid]; !ok {
		t.Fatalf("environment-only group %d was killed", envPid)
	}
}

// A session with no proven launch kills nothing at SessionEnd, even when a
// live group carries its id in the environment.
func TestEndKillEnvironmentOnlySessionStopsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	sessPath := filepath.Join(home, "sessions.jsonl")
	now := time.UnixMilli(10000)
	if err := session.Append(sessPath, session.Event{
		Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID,
		Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA,
	}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_SESSION_ID="+testSID)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	envPid := int32(cmd.Process.Pid)
	waitForEnv(t, envPid, testSID)

	snap := newFakeSnap()
	snap.add(envPid, 45, 4100, "node.exe", testWtA, "node env-server.js")
	snap.listen(envPid)
	k := newFakeKiller(snap)
	d := fakeEndDeps(snap, k, now)
	var out, errOut bytes.Buffer
	code := hookCmdWith(nil, strings.NewReader(`{"session_id":"`+testSID+`","hook_event_name":"SessionEnd","reason":"logout"}`), &out, &errOut, d)
	if code != 0 || errOut.Len() != 0 || len(k.killed) != 0 {
		t.Fatalf("code=%d stderr=%q killed=%v", code, errOut.String(), k.killed)
	}
}

// waitForEnv waits until pid's own environment is visible: just after Start,
// /proc can still show the parent's.
func waitForEnv(t *testing.T, pid int32, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid)); bytes.Contains(env, []byte(want)) {
			return
		}
	}
	t.Fatal("the child's environment never appeared")
}
