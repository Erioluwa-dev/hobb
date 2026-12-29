//go:build !windows

package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

var compactReadHook func()
var compactRenameHook func()

const (
	compactBytes    = 512 << 10
	compactEvery    = time.Hour
	compactPatience = 100 * time.Millisecond
	markKeep        = time.Hour
)

func CompactIfDue(path string, now time.Time) (bool, error) {
	stampInfo, _ := os.Stat(stampPath(path))
	if !overCompactSize(path) || !compactDue(path, now) {
		return false, nil
	}
	return compact(path, now, true, stampInfo)
}

func Compact(path string, now time.Time) (bool, error) { return compact(path, now, false, nil) }

func overCompactSize(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() > compactBytes
}

func compactDue(path string, now time.Time) bool {
	b, err := os.ReadFile(stampPath(path))
	if err != nil {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
	return err != nil || now.Sub(t) >= compactEvery
}
func stampPath(path string) string { return path + ".compacted" }

func compact(path string, now time.Time, due bool, stampInfo fs.FileInfo) (bool, error) {
	// Old hooks did not lock. After an hour they have all exited.
	lockInfo, err := os.Stat(path + ".lock")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !lockInfo.Mode().IsRegular() || time.Since(lockInfo.ModTime()) <= time.Hour {
		return false, nil
	}
	// The rename would replace a link and leave the file it points to behind.
	if named, err := os.Lstat(path); err == nil && !named.Mode().IsRegular() {
		return false, nil
	}
	old, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer old.Close()
	info, err := old.Stat()
	if err != nil {
		return false, err
	}
	data, err := io.ReadAll(old)
	if err != nil {
		return false, err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return false, nil
	}
	cleanupTemps(path, now)
	lines := bytes.Split(data, []byte("\n"))
	var events []Event
	var lineOf []int
	for i, raw := range lines {
		var e Event
		if json.Unmarshal(bytes.TrimSpace(raw), &e) != nil || e.Session == "" || e.Kind == "" {
			continue
		}
		events = append(events, e)
		lineOf = append(lineOf, i)
	}
	drop := oldMarkLines(events, lineOf, now)
	var out [][]byte
	for i, raw := range lines {
		if !drop[i] {
			out = append(out, raw)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".compact-*.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err = tmp.Write(bytes.Join(out, []byte("\n"))); err != nil {
		return false, err
	}
	if err = tmp.Sync(); err != nil {
		return false, err
	}
	var stamp *os.File
	if due {
		stamp, err = os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".compact-*.tmp")
		if err != nil {
			return false, err
		}
		defer os.Remove(stamp.Name())
		if _, err = stamp.WriteString(now.UTC().Format(time.RFC3339Nano)); err != nil {
			stamp.Close()
			return false, err
		}
		if err = stamp.Close(); err != nil {
			return false, err
		}
	}
	if compactReadHook != nil {
		compactReadHook()
	}
	lock, err := home.TryLock(path, compactPatience)
	if errors.Is(err, home.ErrLocked) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	cur, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, cur) || cur.Size() < int64(len(data)) {
		return false, nil
	}
	if due {
		next, e := os.Stat(stampPath(path))
		if e != nil && !errors.Is(e, fs.ErrNotExist) {
			return false, e
		}
		if (stampInfo == nil) != (next == nil) || (stampInfo != nil && !os.SameFile(stampInfo, next)) {
			return false, nil
		}
	}
	end := cur.Size()
	if end > int64(len(data)) {
		var last [1]byte
		if _, err = old.ReadAt(last[:], end-1); err != nil {
			return false, err
		}
		if last[0] != '\n' {
			return false, nil
		}
		if _, err = old.Seek(int64(len(data)), io.SeekStart); err != nil {
			return false, err
		}
		if _, err = io.CopyN(tmp, old, end-int64(len(data))); err != nil {
			return false, err
		}
		// These lines may already be on disk in the old file.
		if err = tmp.Sync(); err != nil {
			return false, err
		}
	}
	if compactRenameHook != nil {
		compactRenameHook()
	}
	if err = tmp.Close(); err != nil {
		return false, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	if due {
		if err = os.Rename(stamp.Name(), stampPath(path)); err != nil {
			return true, err
		}
	}
	return true, nil
}

func cleanupTemps(path string, now time.Time) {
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), filepath.Base(path)+".compact-*.tmp"))
	for _, name := range matches {
		st, err := os.Lstat(name)
		if err == nil && st.Mode().IsRegular() && now.Sub(st.ModTime()) > time.Hour {
			_ = os.Remove(name)
		}
	}
}

type trackedMark struct {
	toolUse   string
	at        time.Time
	done      time.Time
	markLine  int
	doneLines []int
}

type trackedSession struct {
	agentPid     int32
	agentCreated int64
	ended        bool
	marks        []*trackedMark
}

// oldMarkLines finds mark and done line pairs that closed over an hour ago.
func oldMarkLines(events []Event, lineOf []int, now time.Time) map[int]bool {
	tracked := map[string]*trackedSession{}
	get := func(id string) *trackedSession {
		ts := tracked[id]
		if ts == nil {
			ts = &trackedSession{}
			tracked[id] = ts
		}
		return ts
	}
	closeAll := func(ts *trackedSession, at time.Time) {
		for _, m := range ts.marks {
			if m.done.IsZero() {
				m.done = at
			}
		}
	}
	for i, e := range events {
		ts := get(e.Session)
		line := lineOf[i]
		switch e.Kind {
		case Start:
			if (ts.agentPid != 0 || ts.agentCreated != 0) && (ts.agentPid != e.AgentPid || ts.agentCreated != e.AgentCreated) {
				closeAll(ts, e.Time)
			}
			ts.agentPid, ts.agentCreated = e.AgentPid, e.AgentCreated
			ts.ended = false
		case Mark:
			ts.marks = append(ts.marks, &trackedMark{toolUse: e.ToolUse, at: e.Time, markLine: line})
		case Done:
			closeDone(ts, e.ToolUse, e.Time, line)
		case End:
			ts.ended = true
			closeAll(ts, e.Time)
		case Adopt:
			from := get(e.From)
			if from == ts {
				continue
			}
			if !from.ended {
				from.ended = true
				closeAll(from, e.Time)
			}
		}
	}
	var open []time.Time
	for _, ts := range tracked {
		for _, m := range ts.marks {
			if m.done.IsZero() {
				open = append(open, m.at)
			}
		}
	}
	drop := map[int]bool{}
	for _, ts := range tracked {
		for _, m := range ts.marks {
			if m.done.IsZero() || len(m.doneLines) == 0 || now.Sub(m.done) <= markKeep {
				continue
			}
			overlaps := false
			for _, at := range open {
				if !at.After(m.done) {
					overlaps = true
					break
				}
			}
			if overlaps {
				continue
			}
			drop[m.markLine] = true
			for _, l := range m.doneLines {
				drop[l] = true
			}
		}
	}
	return drop
}

func closeDone(ts *trackedSession, toolUse string, at time.Time, line int) {
	if toolUse != "" {
		for i := len(ts.marks) - 1; i >= 0; i-- {
			m := ts.marks[i]
			if m.toolUse != toolUse {
				continue
			}
			if m.done.IsZero() {
				m.done = at
			}
			m.doneLines = append(m.doneLines, line)
			return
		}
		return
	}
	for i := len(ts.marks) - 1; i >= 0; i-- {
		m := ts.marks[i]
		if m.toolUse == "" && m.done.IsZero() {
			m.done = at
			m.doneLines = append(m.doneLines, line)
			return
		}
	}
}
