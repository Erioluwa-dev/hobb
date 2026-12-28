package oom_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/oom"
)

const (
	group = "/hobbspike.slice/fpspike-b.scope"

	capLine    = `oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=` + group + `,task_memcg=` + group + `,task=python3,pid=741362,uid=0`
	capKilled  = `Memory cgroup out of memory: Killed process 741362 (python3) total-vm:604280kB, anon-rss:292212kB, file-rss:6560kB, shmem-rss:0kB, UID:0 pgtables:644kB oom_score_adj:0`
	hostLine   = `oom-kill:constraint=CONSTRAINT_NONE,nodemask=(null),cpuset=/,mems_allowed=0,global_oom,task_memcg=/user.slice/user-0.slice/session-85.scope,task=ffmpeg,pid=641719,uid=0`
	hostKilled = `Out of memory: Killed process 641719 (ffmpeg) total-vm:5178500kB, anon-rss:4491672kB, file-rss:4kB, shmem-rss:0kB, UID:0 pgtables:9048kB oom_score_adj:0`
)

// kmsg gives one record a read, as /dev/kmsg does, then says it has no more.
type kmsg []any // string records and errors

func (k *kmsg) Read(p []byte) (int, error) {
	if len(*k) == 0 {
		return 0, syscall.EAGAIN
	}
	next := (*k)[0]
	*k = (*k)[1:]
	if err, ok := next.(error); ok {
		return 0, err
	}
	return copy(p, next.(string)), nil
}

func (*kmsg) Close() error { return nil }

func record(prio, seq int, stamp time.Duration, msg string) string {
	return fmt.Sprintf("%d,%d,%d,-;%s\n SUBSYSTEM=x\n", prio, seq, stamp.Microseconds(), msg)
}

// now is 1000 s after boot.
var now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func log(records ...any) oom.Log {
	k := kmsg(records)
	return oom.Log{
		Open:  func() (io.ReadCloser, error) { return &k, nil },
		Boot:  func() (string, error) { return "boot-1", nil },
		Clock: func() (time.Time, time.Duration, error) { return now, 1000 * time.Second, nil },
	}
}

func TestKills(t *testing.T) {
	got, err := log(
		record(6, 1, 100*time.Second, hostLine),
		record(3, 2, 100*time.Second, hostKilled),
		syscall.EPIPE, // records were overwritten while reading
		record(6, 10, 900*time.Second, capLine),
		record(4, 11, 900*time.Second, "[UFW BLOCK] IN=eth0"),
		record(3, 12, 900*time.Second, capKilled),
	).Since(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := []oom.Kill{
		{At: now.Add(-900 * time.Second), Pid: 641719, Program: "ffmpeg", RSS: 4491672 << 10,
			Group: "/user.slice/user-0.slice/session-85.scope", Boot: "boot-1", Seq: 2},
		{At: now.Add(-100 * time.Second), Pid: 741362, Program: "python3", RSS: 292212 << 10,
			Group: group, Limit: group, Boot: "boot-1", Seq: 12},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestSinceLeavesOutEarlierKills(t *testing.T) {
	got, err := log(
		record(6, 1, 100*time.Second, hostLine),
		record(3, 2, 100*time.Second, hostKilled),
		record(6, 3, 900*time.Second, capLine),
		record(3, 4, 900*time.Second, capKilled),
	).Since(now.Add(-100 * time.Second))
	if err != nil || len(got) != 1 || got[0].Pid != 741362 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestProgramNamesWithSpacesCommasAndParentheses(t *testing.T) {
	name := `a (b), pid=1\x0a`
	got, err := log(
		record(6, 1, time.Second, strings.Replace(capLine, "task=python3", "task="+name, 1)),
		record(3, 2, time.Second, strings.Replace(capKilled, "(python3)", "("+name+")", 1)),
	).Since(time.Time{})
	if err != nil || len(got) != 1 || got[0].Program != "a (b), pid=1\n" || got[0].Group != group {
		t.Errorf("%+v %v", got, err)
	}
}

func TestKillWhoseFirstLineWasLost(t *testing.T) {
	// Only the whole machine running out can still be told apart.
	got, err := log(
		record(3, 2, time.Second, capKilled),
		record(3, 3, time.Second, hostKilled),
	).Since(time.Time{})
	if err != nil || len(got) != 1 || got[0].Pid != 641719 || got[0].Group != "" || got[0].Limit != "" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestLinesWrittenByProgramsAreNotKills(t *testing.T) {
	// Anything may write to /dev/kmsg, but never as the kernel (priority < 8).
	got, err := log(
		record(14, 1, time.Second, hostLine),
		record(11, 2, time.Second, hostKilled),
		"rubbish",
		"3,x,y;"+hostKilled,
	).Since(time.Time{})
	if err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestNoPermissionSaysWhatToDo(t *testing.T) {
	l := log()
	l.Open = func() (io.ReadCloser, error) {
		return nil, &fs.PathError{Op: "open", Path: "/dev/kmsg", Err: syscall.EPERM}
	}
	_, err := l.Since(time.Time{})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "run hobb as root") {
		t.Errorf("%v", err)
	}
}

func TestAFailedReadIsReported(t *testing.T) {
	if _, err := log(syscall.EINVAL).Since(time.Time{}); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("%v", err)
	}
}
