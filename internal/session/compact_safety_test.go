package session

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

func TestCompactLeavesTornTailUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	original := []byte("partial")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	wrote, err := Compact(path, time.Now())
	if err != nil || wrote {
		t.Fatalf("compact = %v, %v", wrote, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(original) {
		t.Fatalf("file = %q, %v", got, err)
	}
}

func TestAppendFailsWhenLockHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	lock, err := home.TryLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := Append(path, Event{Kind: Start, Session: "example"}); err == nil {
		t.Fatal("append succeeded under held lock")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file exists or stat failed: %v", err)
	}
}

func TestCompactCarriesWritesBeforeLockAndHoldsLockDuringRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	if err := Append(path, Event{Kind: Start, Session: "example"}); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	var writeErr error
	write := func(id string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			writeErr = err
			return
		}
		_, err = f.WriteString(id + "\n")
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			writeErr = err
		}
	}
	compactReadHook = func() { write("before-lock") }
	compactRenameHook = func() {
		lock, err := home.TryLock(path, 0)
		if err == nil {
			lock.Close()
			writeErr = errors.New("compaction did not hold the lock during rename")
		} else if !errors.Is(err, home.ErrLocked) {
			writeErr = err
		}
	}
	defer func() { compactReadHook = nil; compactRenameHook = nil }()
	wrote, err := Compact(path, time.Now())
	if err != nil || !wrote || writeErr != nil {
		t.Fatalf("compact = %v, %v; write = %v", wrote, err, writeErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "before-lock\n") != 1 {
		t.Fatalf("unexpected data %q", data)
	}
}

func TestCompactLockTimeOnLargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	if err := os.WriteFile(path, bytes.Repeat([]byte("unparsed line\n"), 405000), 0600); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	var start time.Time
	compactReadHook = func() { start = time.Now() }
	defer func() { compactReadHook = nil }()
	wrote, err := Compact(path, time.Now())
	elapsed := time.Since(start)
	if err != nil || !wrote {
		t.Fatalf("compact = %v, %v", wrote, err)
	}
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("lock and rename took %v", elapsed)
	}
}

func TestCompactWithSeparateWriters(t *testing.T) {
	if path := os.Getenv("HOBB_TEST_WRITER_PATH"); path != "" {
		writer, err := strconv.Atoi(os.Getenv("HOBB_TEST_WRITER_ID"))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 80; i++ {
			if err := Append(path, Event{Kind: Launch, Session: "example", Root: int32(writer*1000 + i + 1)}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	if err := Append(path, Event{Kind: Start, Session: "example"}); err != nil {
		t.Fatal(err)
	}
	ageLock(t, path)
	var children []*exec.Cmd
	for i := 0; i < 4; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCompactWithSeparateWriters$")
		cmd.Env = append(os.Environ(), "HOBB_TEST_WRITER_PATH="+path, "HOBB_TEST_WRITER_ID="+strconv.Itoa(i))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, cmd)
	}
	done := make(chan error, 1)
	go func() {
		for _, cmd := range children {
			if err := cmd.Wait(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	count := 0
loop:
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			break loop
		default:
			wrote, err := Compact(path, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if wrote {
				count++
			}
		}
	}
	for count < 20 {
		wrote, err := Compact(path, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if wrote {
			count++
		}
	}
	events, bad, err := Read(path)
	if err != nil || len(bad) != 0 {
		t.Fatalf("read: %v %v", err, bad)
	}
	next := [4]int{}
	for _, e := range events[1:] {
		writer := (int(e.Root) - 1) / 1000
		if writer < 0 || writer >= len(next) || int(e.Root) != writer*1000+next[writer]+1 {
			t.Fatalf("unexpected or out of order event %+v", e)
		}
		next[writer]++
	}
	for i, n := range next {
		if n != 80 {
			t.Errorf("writer %d wrote %d lines", i, n)
		}
	}
}

func TestCompactLeavesSymlinkedLogAlone(t *testing.T) {
	dir := t.TempDir()
	target, path := filepath.Join(dir, "real.jsonl"), filepath.Join(dir, "sessions.jsonl")
	if err := Append(target, Event{Kind: Start, Session: "example"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	ageLock(t, path)
	wrote, err := Compact(path, time.Now())
	if err != nil || wrote {
		t.Fatalf("compact = %v, %v", wrote, err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced: %v, %v", info, err)
	}
}
