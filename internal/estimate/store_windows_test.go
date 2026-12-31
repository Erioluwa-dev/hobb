//go:build windows

package estimate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRetryHistoryRenameTransientSuccess(t *testing.T) {
	const from, to = "hist.tmp", "hist.jsonl"
	var attempts int
	var waits []time.Duration
	rename := func(a, b string) error {
		attempts++
		if a != from || b != to {
			t.Fatalf("attempt %d renamed %q to %q, want %q to %q", attempts, a, b, from, to)
		}
		switch attempts {
		case 1:
			return fmt.Errorf("save: %w", &os.LinkError{Op: "rename", Old: a, New: b, Err: windows.ERROR_ACCESS_DENIED})
		case 2:
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: windows.ERROR_SHARING_VIOLATION}
		}
		return nil
	}
	err := retryHistoryRename(rename, from, to, func(d time.Duration) { waits = append(waits, d) })
	if err != nil {
		t.Fatalf("retryHistoryRename: %v, want success after transient errors", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if len(waits) != 2 || waits[0] != 5*time.Millisecond || waits[1] != 10*time.Millisecond {
		t.Fatalf("waits = %v, want [5ms 10ms]", waits)
	}
}

func TestRetryHistoryRenameKeepsSameTempFile(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "hobby.tmp")
	to := filepath.Join(dir, "hist.jsonl")
	const body = "same bytes\n"
	if err := os.WriteFile(from, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var attempts int
	rename := func(a, b string) error {
		attempts++
		if a != from || b != to {
			t.Fatalf("attempt %d renamed %q to %q, want %q to %q", attempts, a, b, from, to)
		}
		if attempts < 3 {
			got, err := os.ReadFile(a)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != body {
				t.Fatalf("attempt %d saw temp bytes %q, want %q", attempts, got, body)
			}
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: windows.ERROR_SHARING_VIOLATION}
		}
		return os.Rename(a, b)
	}
	if err := retryHistoryRename(rename, from, to, func(time.Duration) {}); err != nil {
		t.Fatalf("retryHistoryRename: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	got, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("replaced file bytes = %q, want %q", got, body)
	}
}

func TestRetryHistoryRenameBoundedPermanentFailure(t *testing.T) {
	const from, to = "hist.tmp", "hist.jsonl"
	var attempts int
	var waits []time.Duration
	rename := func(a, b string) error {
		attempts++
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: windows.ERROR_SHARING_VIOLATION}
	}
	err := retryHistoryRename(rename, from, to, func(d time.Duration) { waits = append(waits, d) })
	if err == nil {
		t.Fatal("retryHistoryRename succeeded, want permanent failure")
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("error = %v, want ERROR_SHARING_VIOLATION", err)
	}
	if attempts != renameHistoryAttempts {
		t.Fatalf("attempts = %d, want %d", attempts, renameHistoryAttempts)
	}
	if len(waits) != renameHistoryAttempts-1 {
		t.Fatalf("waits = %v, want %d backoffs", waits, renameHistoryAttempts-1)
	}
	var total time.Duration
	for i, d := range waits {
		if d <= 0 || d > renameHistoryMaxWait {
			t.Fatalf("wait %d = %v, want within (0, %v]", i, d, renameHistoryMaxWait)
		}
		if i > 0 && d < waits[i-1] {
			t.Fatalf("wait %d = %v, want backoff not shrinking from %v", i, d, waits[i-1])
		}
		total += d
	}
	if total > 200*time.Millisecond {
		t.Fatalf("total backoff = %v, want a short bounded wait", total)
	}
}

func TestRetryHistoryRenameDoesNotRetryUnrelatedErrors(t *testing.T) {
	const from, to = "hist.tmp", "hist.jsonl"
	linkErr := func(op string, err error) error {
		return &os.LinkError{Op: op, Old: from, New: to, Err: err}
	}
	cases := []struct {
		name string
		err  error
	}{
		{"plain error", errors.New("unrelated failure")},
		{"path error with access denied", &os.PathError{Op: "rename", Path: from, Err: windows.ERROR_ACCESS_DENIED}},
		{"link error wrong op", linkErr("link", windows.ERROR_ACCESS_DENIED)},
		{"file not found", linkErr("rename", windows.ERROR_FILE_NOT_FOUND)},
		{"sharing violation on other op", &os.PathError{Op: "open", Path: from, Err: windows.ERROR_SHARING_VIOLATION}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var attempts int
			var waits []time.Duration
			rename := func(string, string) error {
				attempts++
				return c.err
			}
			err := retryHistoryRename(rename, from, to, func(d time.Duration) { waits = append(waits, d) })
			if attempts != 1 {
				t.Fatalf("attempts = %d, want 1 for unrelated error", attempts)
			}
			if len(waits) != 0 {
				t.Fatalf("waits = %v, want no backoff for unrelated error", waits)
			}
			if !errors.Is(err, c.err) {
				t.Fatalf("error = %v, want %v", err, c.err)
			}
		})
	}
}
