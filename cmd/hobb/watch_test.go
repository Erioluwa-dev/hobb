package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
)

func TestSaveJSONPermissionsAndNoTempFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "watch.json")
	t.Setenv("HOBB_HOME", filepath.Dir(path))
	if err := saveJSON(path, map[string]string{"state": "saved"}); err != nil {
		t.Fatal(err)
	}
	checkMode := func(path string, want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", path, got, want)
		}
	}
	if runtime.GOOS != "windows" { // which has no such modes
		checkMode(dir, 0o700)
		checkMode(path, 0o600)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "watch.json" {
		t.Fatalf("temporary file remains: %v", entries)
	}
}

func TestBottleneckIdentityIncludesProcessStart(t *testing.T) {
	started := time.Unix(100, 0)
	first := bottleneck(govern.Advice{Items: []govern.Item{{
		Session: "session-a", Pid: 42, Started: &started, Command: "do work",
	}}})
	recycledStart := time.Unix(101, 0)
	recycled := bottleneck(govern.Advice{Items: []govern.Item{{
		Session: "session-a", Pid: 42, Started: &recycledStart, Command: "do work",
	}}})
	changedText := bottleneck(govern.Advice{Items: []govern.Item{{
		Session: "session-a", Pid: 42, Started: &started, Command: "different command",
	}}})
	otherSession := bottleneck(govern.Advice{Items: []govern.Item{{
		Session: "session-b", Pid: 42, Started: &started, Command: "do work",
	}}})
	otherPID := bottleneck(govern.Advice{Items: []govern.Item{{
		Session: "session-a", Pid: 43, Started: &started, Command: "do work",
	}}})
	if first.Identity == recycled.Identity {
		t.Fatal("recycled pid kept the same identity")
	}
	if first.Identity == otherSession.Identity || first.Identity == otherPID.Identity {
		t.Fatal("session or pid change kept the same identity")
	}
	if first.Identity != changedText.Identity {
		t.Fatal("command text changed the identity")
	}
}

func TestWatchRoundFailedSourcesKeepExactAlertSequence(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		source string
	}{
		{"systemctl", "unit:demo.service", "unit:*"},
		{"govern.Now", "bottleneck", "bottleneck"},
		{"disk stat", "disk:/mnt", "disk:/mnt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, cleared := range []bool{false, true} {
				label := "still bad"
				if cleared {
					label = "cleared"
				}
				t.Run(label, func(t *testing.T) {
					var tr health.Tracker
					now := time.Unix(1_700_000_000, 0)
					clock := func() time.Time { return now }
					bad := func(ok bool) health.Result {
						reading := health.Bottleneck(ok, "sensor is bad", "session:42:100")
						reading.Key = tc.key
						return health.Result{Readings: []health.Reading{reading}, Sources: map[string]bool{tc.source: true}}
					}
					failed := health.Result{Sources: map[string]bool{tc.source: false}}
					var got []health.Alert
					for _, step := range []struct {
						at     time.Duration
						result health.Result
					}{{0, bad(true)}, {5 * time.Minute, bad(true)}, {5*time.Minute + 15*time.Second, failed}, {time.Hour + 5*time.Minute + 15*time.Second, failed}} {
						now = time.Unix(1_700_000_000, 0).Add(step.at)
						got = append(got, watchRound(&tr, step.result, clock)...)
					}
					returnAt := time.Hour + 5*time.Minute + 30*time.Second
					returned := bad(!cleared)
					now = time.Unix(1_700_000_000, 0).Add(returnAt)
					got = append(got, watchRound(&tr, returned, clock)...)
					if cleared {
						now = time.Unix(1_700_000_000, 0).Add(returnAt + 5*time.Minute)
						got = append(got, watchRound(&tr, returned, clock)...)
					}
					want := []health.Alert{{Time: time.Unix(1_700_000_000, 0).Add(5 * time.Minute), Key: tc.key, Level: health.Warning}}
					if cleared {
						want = append(want, health.Alert{Time: time.Unix(1_700_000_000, 0).Add(returnAt + 5*time.Minute), Key: tc.key, Level: health.OK})
					}
					if len(got) != len(want) {
						t.Fatalf("alerts = %+v, want %+v", got, want)
					}
					for i := range want {
						if !got[i].Time.Equal(want[i].Time) || got[i].Level != want[i].Level || got[i].Key != want[i].Key {
							t.Errorf("alert %d = (%s, %s, %s), want (%s, %s, %s)", i, got[i].Time, got[i].Level, got[i].Key, want[i].Time, want[i].Level, want[i].Key)
						}
					}
				})
			}
		})
	}
}
