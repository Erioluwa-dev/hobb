package activity

import (
	"bufio"
	"cmp"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

type sampleProc struct {
	pid, ppid int32
	comm      string
	cpu, born uint64
	exe       string
	args, env []string
}

func writeSampleStat(root string, p sampleProc) {
	dir := filepath.Join(root, strconv.Itoa(int(p.pid)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	f := make([]string, 21)
	f[0], f[1], f[2], f[3] = "S", strconv.Itoa(int(p.ppid)), "1", "1"
	for i := 4; i < len(f); i++ {
		f[i] = "0"
	}
	f[11] = strconv.FormatUint(p.cpu, 10)
	f[19] = strconv.FormatUint(p.born, 10)
	line := fmt.Sprintf("%d (%s) %s", p.pid, p.comm, strings.Join(f, " "))
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o644); err != nil {
		panic(err)
	}
}

func writeSampleProc(root string, p sampleProc) {
	writeSampleStat(root, p)
	dir := filepath.Join(root, strconv.Itoa(int(p.pid)))
	os.Remove(filepath.Join(dir, "exe"))
	if p.exe != "" {
		if err := os.Symlink(p.exe, filepath.Join(dir, "exe")); err != nil {
			panic(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(p.args, "\x00")+"\x00"), 0o644)
	os.WriteFile(filepath.Join(dir, "environ"), []byte(strings.Join(p.env, "\x00")+"\x00"), 0o644)
}

func newTestSampler(t *testing.T, clock *time.Time) (*Sampler, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  0 0 0 0 0 0 0 0 0 0\nbtime 1700000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	s := NewSampler()
	s.root = root
	s.now = func() time.Time { return *clock }
	s.sleep = func(time.Duration) {}
	return s, root
}

func TestSamplerCPUFromTwoCalls(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	p := sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 50000,
		exe: "/bin/sh", args: []string{"sh"}, env: []string{"CLAUDE_CODE_SESSION_ID=x"}}
	writeSampleProc(root, p)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got := procs[100].CPU; got != 0 {
		t.Fatalf("first call CPU = %v, want 0", got)
	}
	p.cpu = 650 // 1.5 s more CPU over the next 15 s
	writeSampleStat(root, p)
	clock = clock.Add(15 * time.Second)
	sleeps := 0
	s.sleep = func(time.Duration) { sleeps++ }
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if sleeps != 0 {
		t.Fatalf("warm call slept %d times", sleeps)
	}
	if got := procs[100].CPU; got < 9.9 || got > 10.1 {
		t.Fatalf("warm CPU = %v, want 10", got)
	}
}

func TestSamplerPIDReuse(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 50000,
		exe: "/bin/sh", args: []string{"sh", "old"}, env: []string{"CLAUDE_CODE_SESSION_ID=old"}})
	if _, _, _, err := s.procs(0); err != nil {
		t.Fatal(err)
	}
	// Same pid, new start ticks and a new comm: another process entirely.
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "cat", cpu: 10, born: 60000,
		exe: "/bin/cat", args: []string{"cat", "new"}, env: []string{"CLAUDE_CODE_SESSION_ID=new"}})
	clock = clock.Add(15 * time.Second)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	p := procs[100]
	if p == nil || p.Comm != "cat" || p.Exe != "/bin/cat" || !slices.Equal(p.Args, []string{"cat", "new"}) || p.Env.Claude != "new" {
		t.Fatalf("%+v", p)
	}
	if p.CPU != 0 {
		t.Fatalf("CPU from the old process: %v", p.CPU)
	}
}

func TestSamplerExecKeepsPIDAndComm(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	p := sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 50000,
		exe: "/bin/sh", args: []string{"sh", "old"}, env: []string{"CLAUDE_CODE_SESSION_ID=old"}}
	writeSampleProc(root, p)
	procs, _, _, err := s.procs(0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(procs[100].Args, []string{"sh", "old"}) {
		t.Fatalf("%+v", procs[100])
	}
	// exec keeps pid, start ticks and comm; a wanted process notices next look.
	p.exe, p.args, p.env = "/bin/cat", []string{"cat", "new"}, []string{"CLAUDE_CODE_SESSION_ID=new"}
	writeSampleProc(root, p)
	clock = clock.Add(10 * time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	got := procs[100]
	if got.Exe != "/bin/cat" || !slices.Equal(got.Args, []string{"cat", "new"}) || got.Env.Claude != "new" {
		t.Fatalf("wanted process not refreshed in same look: %+v", got)
	}
}

func TestSamplerUnwantedExecWaitsForRefresh(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	p := sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 50000,
		exe: "/bin/sh", args: []string{"sh", "old"}}
	writeSampleProc(root, p)
	if _, _, _, err := s.procs(0); err != nil {
		t.Fatal(err)
	}
	p.exe, p.args = "/bin/cat", []string{"cat", "new"}
	writeSampleProc(root, p)
	clock = clock.Add(10 * time.Second)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(procs[100].Args, []string{"sh", "old"}) {
		t.Fatalf("unwanted process refreshed before 60 s: %+v", procs[100])
	}
	clock = clock.Add(55 * time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got := procs[100]; got.Exe != "/bin/cat" || !slices.Equal(got.Args, []string{"cat", "new"}) {
		t.Fatalf("not refreshed after 60 s: %+v", got)
	}
}

func TestSamplerYoungProcessNotCached(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(999 * time.Second)
	s, root := newTestSampler(t, &clock)
	p := sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 99900, // 1 s old
		exe: "/bin/sh", args: []string{"sh", "old"}, env: []string{"CLAUDE_CODE_SESSION_ID=old"}}
	writeSampleProc(root, p)
	if _, _, _, err := s.procs(0); err != nil {
		t.Fatal(err)
	}
	p.args = []string{"sh", "new"}
	writeSampleProc(root, p)
	clock = clock.Add(100 * time.Millisecond)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(procs[100].Args, []string{"sh", "new"}) {
		t.Fatalf("young process was cached: %+v", procs[100])
	}
}

func TestSamplerDropsGoneProcess(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 50000,
		exe: "/bin/sh", args: []string{"sh"}, env: []string{"CLAUDE_CODE_SESSION_ID=x"}})
	if _, _, _, err := s.procs(0); err != nil {
		t.Fatal(err)
	}
	if len(s.det) != 1 {
		t.Fatalf("cached details = %v", s.det)
	}
	if err := os.RemoveAll(filepath.Join(root, "100")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(15 * time.Second)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if procs[100] != nil || len(s.det) != 0 {
		t.Fatalf("gone process kept: %+v, cache %v", procs[100], s.det)
	}
}

func setBack(t *testing.T, path string, mtime time.Time, oldSec, oldNsec int64) {
	t.Helper()
	for range 200 {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		sys := st.Sys().(*syscall.Stat_t)
		if sys.Ctim.Sec != oldSec || sys.Ctim.Nsec != oldNsec {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("ctime did not advance")
}

func TestSamplerCachesStateFilesByStamp(t *testing.T) {
	hub := t.TempDir()
	stateDir := filepath.Join(hub, "h1")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(stateDir, "state.json")
	first := []byte(`{"runs":{"a":{"hub":"h1","id":"a","status":"idle","pid":1}}}`)
	second := []byte(`{"runs":{"a":{"hub":"h1","id":"a","status":"done","pid":1}}}`)
	third := []byte(`{"runs":{"a":{"hub":"h1","id":"a","status":"busy","pid":1}}}`)
	if len(first) != len(second) || len(first) != len(third) {
		t.Fatal("test states must be the same size")
	}
	if err := os.WriteFile(state, first, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	orig := st.Sys().(*syscall.Stat_t)
	ino := orig.Ino
	boot := time.Unix(1_700_000_000, 0)
	clock := boot
	s, _ := newTestSampler(t, &clock)
	runs := s.hubRuns(hub, func(string) {})
	if len(runs) != 1 || runs[0].Status != "idle" {
		t.Fatalf("%+v", runs)
	}
	runs[0].Status = "changed"
	if got := s.hubRuns(hub, func(string) {}); len(got) != 1 || got[0].Status != "idle" {
		t.Fatalf("unchanged state reloaded or shared memory: %+v", got)
	}
	// Rewriting the same file keeps the inode but changes ctime.
	if err := os.WriteFile(state, second, 0o644); err != nil {
		t.Fatal(err)
	}
	setBack(t, state, st.ModTime(), orig.Ctim.Sec, orig.Ctim.Nsec)
	if got := s.hubRuns(hub, func(string) {}); len(got) != 1 || got[0].Status != "done" {
		t.Fatalf("same mtime and size but new ctime not reloaded: %+v", got)
	}
	// A same-size replacement with its mtime set back has a new inode.
	tmp := filepath.Join(stateDir, "tmp.json")
	if err := os.WriteFile(tmp, third, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, state); err != nil {
		t.Fatal(err)
	}
	st2, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Sys().(*syscall.Stat_t).Ino == ino {
		t.Fatal("replacement kept the inode")
	}
	if got := s.hubRuns(hub, func(string) {}); len(got) != 1 || got[0].Status != "busy" {
		t.Fatalf("same-size replacement with old mtime not reloaded: %+v", got)
	}
	later := st.ModTime().Add(time.Second)
	if err := os.WriteFile(state, second, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(state, later, later); err != nil {
		t.Fatal(err)
	}
	if got := s.hubRuns(hub, func(string) {}); len(got) != 1 || got[0].Status != "done" {
		t.Fatalf("new mtime not reloaded: %+v", got)
	}

	claude := t.TempDir()
	if err := os.MkdirAll(filepath.Join(claude, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(claude, "sessions", "one.json")
	firstRec := []byte(`{"pid":1,"procStart":"1","sessionId":"s","status":"idle"}`)
	secondRec := []byte(`{"pid":1,"procStart":"1","sessionId":"s","status":"done"}`)
	thirdRec := []byte(`{"pid":1,"procStart":"1","sessionId":"s","status":"busy"}`)
	if len(firstRec) != len(secondRec) || len(firstRec) != len(thirdRec) {
		t.Fatal("test records must be the same size")
	}
	if err := os.WriteFile(rec, firstRec, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = os.Stat(rec)
	if err != nil {
		t.Fatal(err)
	}
	orig = st.Sys().(*syscall.Stat_t)
	ino = orig.Ino
	recs := s.claudeRecords(claude, func(string) {})
	if len(recs) != 1 || recs[0].Status != "idle" {
		t.Fatalf("%+v", recs)
	}
	if got := s.claudeRecords(claude, func(string) {}); len(got) != 1 || got[0].Status != "idle" {
		t.Fatalf("unchanged record reloaded: %+v", got)
	}
	if err := os.WriteFile(rec, secondRec, 0o644); err != nil {
		t.Fatal(err)
	}
	setBack(t, rec, st.ModTime(), orig.Ctim.Sec, orig.Ctim.Nsec)
	if got := s.claudeRecords(claude, func(string) {}); len(got) != 1 || got[0].Status != "done" {
		t.Fatalf("same mtime and size but new ctime not reloaded: %+v", got)
	}
	tmpRec := filepath.Join(claude, "sessions", "tmp.json")
	if err := os.WriteFile(tmpRec, thirdRec, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmpRec, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpRec, rec); err != nil {
		t.Fatal(err)
	}
	st2, err = os.Stat(rec)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Sys().(*syscall.Stat_t).Ino == ino {
		t.Fatal("record replacement kept the inode")
	}
	if got := s.claudeRecords(claude, func(string) {}); len(got) != 1 || got[0].Status != "busy" {
		t.Fatalf("same-size record replacement with old mtime not reloaded: %+v", got)
	}
	later = st.ModTime().Add(time.Second)
	if err := os.WriteFile(rec, secondRec, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(rec, later, later); err != nil {
		t.Fatal(err)
	}
	if got := s.claudeRecords(claude, func(string) {}); len(got) != 1 || got[0].Status != "done" {
		t.Fatalf("new mtime not reloaded: %+v", got)
	}
}

func writeFd(root string, pid int32, name, target string) {
	dir := filepath.Join(root, strconv.Itoa(int(pid)), "fd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		panic(err)
	}
}

func writeTCP(root string, listen map[string]uint32) {
	var b strings.Builder
	for ino, port := range listen {
		fmt.Fprintf(&b, "0: 0100007F:%04X 00000000:0000 0A 0 0 0 0 0 %s 1 0 0 0 0\n", port, ino)
	}
	dir := filepath.Join(root, "net")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tcp"), []byte(b.String()), 0o644); err != nil {
		panic(err)
	}
}

func testSamplerAt(root string, clock *time.Time) *Sampler {
	s := NewSampler()
	s.root = root
	s.now = func() time.Time { return *clock }
	s.sleep = func(time.Duration) {}
	return s
}

func sessionPorts(t *testing.T, r Report) []uint32 {
	t.Helper()
	if len(r.Sessions) == 0 {
		t.Fatalf("no session in %+v", r)
	}
	return r.Sessions[0].Ports
}

func sameReport(t *testing.T, got, want Report) {
	t.Helper()
	got.Other = nil
	want.Other = nil
	for i := range got.Sessions {
		got.Sessions[i].CPU = 0
		for j := range got.Sessions[i].Jobs {
			got.Sessions[i].Jobs[j].CPU = 0
		}
	}
	for i := range want.Sessions {
		want.Sessions[i].CPU = 0
		for j := range want.Sessions[i].Jobs {
			want.Sessions[i].Jobs[j].CPU = 0
		}
	}
	slices.SortFunc(got.Sessions, func(a, b Session) int { return cmp.Compare(a.Pid, b.Pid) })
	slices.SortFunc(want.Sessions, func(a, b Session) int { return cmp.Compare(a.Pid, b.Pid) })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cached report differs from fresh:\ncached: %+v\nfresh:  %+v", got, want)
	}
}

func TestSamplerArgsNotShared(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "sh", cpu: 500, born: 90000,
		exe: "/bin/sh", args: []string{"sh", "old"}, env: []string{"CLAUDE_CODE_SESSION_ID=old"}})
	procs, _, _, err := s.procs(0)
	if err != nil {
		t.Fatal(err)
	}
	if got := procs[100].Args; !slices.Equal(got, []string{"sh", "old"}) {
		t.Fatalf("args = %v", got)
	}
	procs[100].Args[0] = "changed"
	clock = clock.Add(15 * time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got := procs[100].Args; !slices.Equal(got, []string{"sh", "old"}) {
		t.Fatalf("caller changed the cache: %v", got)
	}
}

func TestSamplerPortCacheRefreshesWithinTenSeconds(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "claude", cpu: 500, born: 90000,
		exe: "/opt/claude/versions/1", args: []string{"claude"}, env: []string{"CLAUDE_CODE_SESSION_ID=one"}})
	writeFd(root, 100, "3", "socket:[1234]")
	writeTCP(root, map[string]uint32{"1234": 8080})
	take := func() Report {
		t.Helper()
		r, err := s.Take(0, 3*time.Hour, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got := sessionPorts(t, take()); !slices.Equal(got, []uint32{8080}) {
		t.Fatalf("first ports = %v", got)
	}
	writeFd(root, 100, "4", "socket:[5678]")
	writeTCP(root, map[string]uint32{"1234": 8080, "5678": 8081})
	clock = clock.Add(2 * time.Second)
	if got := sessionPorts(t, take()); slices.Contains(got, 8081) {
		t.Fatalf("new port before 10 s: %v", got)
	}
	clock = clock.Add(9 * time.Second)
	if got := sessionPorts(t, take()); !slices.Contains(got, 8081) {
		t.Fatalf("new port not seen after 10 s: %v", got)
	}
	if err := os.Remove(filepath.Join(root, "100", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	writeTCP(root, map[string]uint32{"5678": 8081})
	clock = clock.Add(11 * time.Second)
	if got := sessionPorts(t, take()); !slices.Equal(got, []uint32{8081}) {
		t.Fatalf("closed port kept: %v", got)
	}
}

func TestSamplerPortMovedToAnotherProcessWithinTenSeconds(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "claude", cpu: 500, born: 90000,
		exe: "/opt/claude/versions/1", args: []string{"claude"}, env: []string{"CLAUDE_CODE_SESSION_ID=one"}})
	writeSampleProc(root, sampleProc{pid: 200, ppid: 1, comm: "claude", cpu: 500, born: 90000,
		exe: "/opt/claude/versions/1", args: []string{"claude"}, env: []string{"CLAUDE_CODE_SESSION_ID=two"}})
	writeFd(root, 100, "3", "socket:[1234]")
	writeTCP(root, map[string]uint32{"1234": 8080})
	procs, _, _, err := s.procs(0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(procs[100].Ports, []uint32{8080}) || len(procs[200].Ports) != 0 {
		t.Fatalf("first look ports: 100 %v, 200 %v", procs[100].Ports, procs[200].Ports)
	}
	if err := os.Remove(filepath.Join(root, "100", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	writeFd(root, 200, "4", "socket:[1234]")
	clock = clock.Add(10 * time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs[100].Ports) != 0 || !slices.Equal(procs[200].Ports, []uint32{8080}) {
		t.Fatalf("moved port not seen within 10 s: 100 %v, 200 %v", procs[100].Ports, procs[200].Ports)
	}
}

func TestSamplerCodexRolloutWithinTenSeconds(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "codex", cpu: 500, born: 90000,
		exe: "/usr/bin/codex", args: []string{"codex"}, env: []string{"CODEX_THREAD_ID=thread"}})
	procs, _, _, err := s.procs(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs[100].Threads) != 0 {
		t.Fatalf("threads before rollout: %+v", procs[100].Threads)
	}
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	path := filepath.Join(t.TempDir(), "rollout-"+id+".jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFd(root, 100, "9", path)
	clock = clock.Add(10 * time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(procs[100].Threads, func(th Thread) bool { return th.ID == id }) {
		t.Fatalf("rollout not seen within 10 s: %+v", procs[100].Threads)
	}
}

func TestSamplerFDReadsSpreadAcrossLooks(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	for _, pid := range []int32{100, 200} {
		writeSampleProc(root, sampleProc{pid: pid, ppid: 1, comm: "codex", cpu: 500, born: 90000,
			exe: "/usr/bin/codex", args: []string{"codex"}, env: []string{"CODEX_THREAD_ID=thread"}})
	}
	if _, _, _, err := s.procs(0); err != nil {
		t.Fatal(err)
	}
	const idA = "aaaaaaaa-0000-4000-8000-000000000011"
	const idB = "aaaaaaaa-0000-4000-8000-000000000012"
	for pid, id := range map[int32]string{100: idA, 200: idB} {
		path := filepath.Join(t.TempDir(), "rollout-"+id+".jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeFd(root, pid, "9", path)
	}
	clock = clock.Add(9 * time.Second)
	procs, _, _, err := s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(procs[100].Threads, func(th Thread) bool { return th.ID == idA }) {
		t.Fatalf("pid 100 re-read in the same look: %+v", procs[100].Threads)
	}
	if !slices.ContainsFunc(procs[200].Threads, func(th Thread) bool { return th.ID == idB }) {
		t.Fatalf("pid 200 not re-read at its slot: %+v", procs[200].Threads)
	}
	clock = clock.Add(time.Second)
	procs, _, _, err = s.procs(300 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(procs[100].Threads, func(th Thread) bool { return th.ID == idA }) {
		t.Fatalf("pid 100 not re-read by 10 s: %+v", procs[100].Threads)
	}
}

func TestSamplerReportMatchesFreshAfterChanges(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0)
	clock := boot.Add(1000 * time.Second)
	s, root := newTestSampler(t, &clock)
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "claude", cpu: 500, born: 90000,
		exe: "/opt/claude/versions/1", args: []string{"claude"}, env: []string{"CLAUDE_CODE_SESSION_ID=one"}})
	writeFd(root, 100, "3", "socket:[1234]")
	writeTCP(root, map[string]uint32{"1234": 8080})
	compare := func() {
		t.Helper()
		got, err := s.Take(0, 3*time.Hour, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		want, err := testSamplerAt(root, &clock).Take(0, 3*time.Hour, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		sameReport(t, got, want)
	}
	compare()

	// A new process joins.
	writeSampleProc(root, sampleProc{pid: 200, ppid: 1, comm: "claude", cpu: 300, born: 90000,
		exe: "/opt/claude/versions/1", args: []string{"claude"}, env: []string{"CLAUDE_CODE_SESSION_ID=two"}})
	clock = clock.Add(2 * time.Second)
	compare()

	// It exits again.
	if err := os.RemoveAll(filepath.Join(root, "200")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Second)
	compare()

	// The remaining process execs another agent; details refresh within a minute.
	writeSampleProc(root, sampleProc{pid: 100, ppid: 1, comm: "codex", cpu: 500, born: 90000,
		exe: "/usr/bin/codex", args: []string{"codex", "exec"}, env: []string{"CODEX_THREAD_ID=three"}})
	clock = clock.Add(61 * time.Second)
	compare()

	// A new port opens, then the old one closes.
	writeFd(root, 100, "4", "socket:[5678]")
	writeTCP(root, map[string]uint32{"1234": 8080, "5678": 8081})
	clock = clock.Add(11 * time.Second)
	compare()
	got, err := s.Take(0, 3*time.Hour, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionPorts(t, got); !slices.Equal(got, []uint32{8080, 8081}) {
		t.Fatalf("ports = %v", got)
	}
	if err := os.Remove(filepath.Join(root, "100", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	writeTCP(root, map[string]uint32{"5678": 8081})
	clock = clock.Add(11 * time.Second)
	compare()
}

func BenchmarkTake(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, err := Take(0, 3*time.Hour, func(string) {}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSamplerWarm(b *testing.B) {
	clock := time.Now()
	s := NewSampler()
	s.now = func() time.Time { return clock }
	if _, err := s.Take(0, 3*time.Hour, func(string) {}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		clock = clock.Add(15 * time.Second)
		if _, err := s.Take(300*time.Millisecond, 3*time.Hour, func(string) {}); err != nil {
			b.Fatal(err)
		}
	}
}

// A real program that replaces itself with the same name and arguments but
// another environment is read again on the next look.
func TestSamplerSeesRealExecWithSameArgs(t *testing.T) {
	const before, after = "eeeeeeee-0000-4000-8000-000000000006", "ffffffff-0000-4000-8000-000000000007"
	script := filepath.Join(t.TempDir(), "again.sh")
	body := `echo ready
read x
CLAUDE_CODE_SESSION_ID=` + after + ` exec sh "$0"
`
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_CODE_SESSION_ID=" + before}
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
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := int32(cmd.Process.Pid)
	ready := bufio.NewReader(out)
	s := NewSampler()
	ahead := 10 * time.Second // old enough to be kept between looks
	s.now = func() time.Time { return time.Now().Add(ahead) }
	look := func(want string) {
		t.Helper()
		if _, err := ready.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		procs, _, _, err := s.procs(0)
		if err != nil {
			t.Fatal(err)
		}
		if p := procs[pid]; p == nil || p.Env.Claude != want {
			t.Fatalf("got %+v, want session %s", p, want)
		}
	}
	look(before)
	if _, ok := s.det[pid]; !ok {
		t.Fatal("the process was not kept, so this proves nothing")
	}
	if _, err := in.Write([]byte("go\n")); err != nil {
		t.Fatal(err)
	}
	ahead += time.Second
	look(after)
}
