package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/govern"
)

func TestListSaysWhatHobbSetByItself(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	// A record is listed while what it names exists: this process stands for the job.
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	start, err := strconv.ParseUint(strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	mine := govern.NewRecord("job-auto", "s1", "render", int32(os.Getpid()), start, 0, 0, time.Now())
	mine.State, mine.Auto = govern.RecordApplied, true
	theirs := mine
	theirs.ID, theirs.Auto = "job-manual", false
	data, err := json.Marshal([]govern.Record{mine, theirs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "limits.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := limitCmd([]string{"--list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "job-auto") || !strings.Contains(lines[0], "set by hobb") || strings.Contains(lines[1], "set by hobb") {
		t.Errorf("%q", stdout.String())
	}
}
