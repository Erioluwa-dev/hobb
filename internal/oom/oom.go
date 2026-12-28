// Package oom reads which processes the kernel killed for memory.
package oom

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Kill is one process the kernel killed for memory.
type Kill struct {
	At      time.Time
	Pid     int
	Program string // the kernel's short name, at most 15 bytes; may hold any of them
	RSS     uint64 // bytes of anonymous memory it held
	Group   string // its cgroup; "" when the line naming it was lost
	Limit   string // the cgroup whose cap was hit; "" or "/" when the whole machine ran out

	// Boot and Seq name the kernel's record: use them to tell a kill that was
	// seen before. At cannot, as it is worked out anew at every read.
	Boot string
	Seq  uint64
}

// Key names the matter of this kill, so that a session is told of it once.
func (k Kill) Key() string { return fmt.Sprintf("oom:%s:%d", k.Boot, k.Seq) }

// Log is the kernel's message log. System gives the real one.
type Log struct {
	// Open returns a reader that gives one /dev/kmsg record a Read, from the
	// oldest, and EAGAIN or EOF after the newest.
	Open func() (io.ReadCloser, error)
	Boot func() (string, error)
	// Clock gives the wall time and the clock of the records' stamps at one
	// instant.
	Clock func() (time.Time, time.Duration, error)
}

var (
	// The program's name may hold commas, so the fields after it anchor it.
	context = regexp.MustCompile(`^oom-kill:constraint=(.*?),.*?(?:oom_memcg=(.*?),)?task_memcg=(.*?),task=(.*),pid=(\d+),uid=\d+$`)
	killed  = regexp.MustCompile(`^(Memory cgroup out of memory|Out of memory)[^:]*: Killed process (\d+) \((.*)\) total-vm:\d+kB, anon-rss:(\d+)kB`)
	escaped = regexp.MustCompile(`\\x[0-9a-f]{2}`)
)

// mostRecords stops a log that fills as fast as it is read.
const mostRecords = 1 << 20

// Since returns the kills from since on that the log still holds, oldest
// first.
//
// The records are stamped with a clock that stands still while the machine
// sleeps, so after a suspend At is later than the kill really was, by no more
// than the time slept.
func (l Log) Since(since time.Time) ([]Kill, error) {
	boot, err := l.Boot()
	if err != nil {
		return nil, fmt.Errorf("cannot tell this boot from others: %w", err)
	}
	now, mono, err := l.Clock()
	if err != nil {
		return nil, fmt.Errorf("cannot read the clock: %w", err)
	}
	r, err := l.Open()
	if errors.Is(err, fs.ErrPermission) {
		return nil, fmt.Errorf("cannot read the kernel log, which needs root: run hobb as root: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the kernel log: %w", err)
	}
	defer r.Close()

	var kills []Kill
	named := map[int]Kill{} // by pid: Group and Limit, awaiting the kill
	buf := make([]byte, 16<<10)
	for range mostRecords {
		n, err := r.Read(buf)
		switch {
		case errors.Is(err, syscall.EPIPE): // overwritten before we got to it
			continue
		case errors.Is(err, syscall.EAGAIN), errors.Is(err, io.EOF):
			return kills, nil
		case err != nil:
			return kills, fmt.Errorf("cannot read the kernel log: %w", err)
		}
		seq, stamp, msg, ok := record(string(buf[:n]))
		if !ok {
			continue
		}
		if m := context.FindStringSubmatch(msg); m != nil {
			if pid, err := strconv.Atoi(m[5]); err == nil {
				named[pid] = Kill{Group: unescape(m[3]), Limit: unescape(m[2])}
			}
			continue
		}
		m := killed.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		pid, err1 := strconv.Atoi(m[2])
		kb, err2 := strconv.ParseUint(m[4], 10, 54)
		if err1 != nil || err2 != nil {
			continue
		}
		k, ok := named[pid]
		delete(named, pid)
		// Without its first line a cap's kill would pass for the machine's.
		if !ok && m[1] != "Out of memory" {
			continue
		}
		k.At, k.Pid, k.Program, k.RSS = now.Add(stamp-mono), pid, unescape(m[3]), kb<<10
		k.Boot, k.Seq = boot, seq
		if !k.At.Before(since) {
			kills = append(kills, k)
		}
	}
	return kills, nil
}

// record splits "priority,sequence,microseconds,flags;message\n key=value..."
// and keeps only what the kernel itself wrote: programs may write to the log
// too, but always with a priority of 8 or more.
func record(s string) (seq uint64, stamp time.Duration, msg string, ok bool) {
	head, msg, ok := strings.Cut(s, ";")
	f := strings.Split(head, ",")
	if !ok || len(f) < 3 {
		return 0, 0, "", false
	}
	prio, err1 := strconv.Atoi(f[0])
	seq, err2 := strconv.ParseUint(f[1], 10, 64)
	us, err3 := strconv.ParseInt(f[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || prio >= 8 {
		return 0, 0, "", false
	}
	msg, _, _ = strings.Cut(msg, "\n")
	return seq, time.Duration(us) * time.Microsecond, msg, true
}

// unescape undoes the log's \xNN for bytes that are not printable.
func unescape(s string) string {
	return escaped.ReplaceAllStringFunc(s, func(e string) string {
		b, _ := strconv.ParseUint(e[2:], 16, 8) // the pattern admits only hex
		return string([]byte{byte(b)})
	})
}
