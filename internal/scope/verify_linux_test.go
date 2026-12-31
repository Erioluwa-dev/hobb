package scope_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

func writeLimits(t *testing.T, e scope.Entrance, j scope.Job, files map[string]string) {
	t.Helper()
	dir := filepath.Join(e.CgroupRoot, j.Scope)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, v := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVerifyLimitsRejectsMissingKernelFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"scope directory": nil,
		"memory.max":      {"cpu.weight": "200\n"},
		"cpu.weight":      {"memory.max": fmt.Sprint(3 * gib)},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := newRunBox(t)
			j, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
			if err != nil {
				t.Fatal(err)
			}
			if files != nil {
				writeLimits(t, e, j, files)
			}
			err = j.VerifyLimits()
			if err == nil {
				t.Fatal("verified limits that the kernel does not show")
			}
			if name != "scope directory" && !strings.Contains(err.Error(), name) {
				t.Errorf("error %q does not name %s", err, name)
			}
		})
	}
}

func TestVerifyLimitsRejectsMismatchedKernelFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"memory.max": {"memory.max": fmt.Sprint(3*gib - 1), "cpu.weight": "200\n"},
		"cpu.weight": {"memory.max": fmt.Sprint(3 * gib), "cpu.weight": "100\n"},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := newRunBox(t)
			j, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
			if err != nil {
				t.Fatal(err)
			}
			writeLimits(t, e, j, files)
			err = j.VerifyLimits()
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("error %q does not reject mismatched %s", err, name)
			}
		})
	}
}

func TestVerifyLimitsAcceptsWhatTheKernelShows(t *testing.T) {
	_, e := newRunBox(t)
	j, err := e.Start(job1, want("session-a", 3*gib, 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeLimits(t, e, j, map[string]string{
		"memory.max": fmt.Sprintf("%d\n", 3*gib),
		"cpu.weight": fmt.Sprintf("%d\n", 2*100),
	})
	if err := j.VerifyLimits(); err != nil {
		t.Fatalf("valid limits rejected: %v", err)
	}
}
