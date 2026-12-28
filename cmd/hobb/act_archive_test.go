package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/autoarchive"
	"github.com/Erioluwa-dev/hobb/internal/health"
)

const archivedID = "0a1b2c3d-1111-2222-3333-444455556666"

// archiveRig adds the archive duty, over a fake archiver, and notes when it
// was called, counted from the start.
func archiveRig(t *testing.T, dry bool) (*rig, *archiveDuty, *[]time.Duration) {
	r := newRig(t, dry)
	calls := &[]time.Duration{}
	start := r.now.Add(15 * time.Second) // the first look
	d := newArchiveDuty(12 * time.Hour)
	d.run = func(after time.Duration) ([]autoarchive.Result, error) {
		if after != 12*time.Hour {
			t.Errorf("after %v", after)
		}
		*calls = append(*calls, r.now.Sub(start))
		return nil, nil
	}
	d.look = func(time.Duration) (autoarchive.Look, error) {
		t.Error("looked outside a dry run")
		return autoarchive.Look{}, nil
	}
	r.a.duties = []duty{d}
	return r, d, calls
}

func minutes(n ...int) []time.Duration {
	var out []time.Duration
	for _, m := range n {
		out = append(out, time.Duration(m)*time.Minute)
	}
	return out
}

func TestArchiveEveryTenMinutes(t *testing.T) {
	r, _, calls := archiveRig(t, false)
	r.run(31 * time.Minute)
	if got, want := *calls, minutes(10, 20, 30); !slices.Equal(got, want) {
		t.Fatalf("called at %v, want %v", got, want)
	}
}

func TestArchiveAtOnceWhenMemoryIsCritical(t *testing.T) {
	for _, key := range []string{"memory", "pressure:memory"} {
		r, _, calls := archiveRig(t, false)
		r.seen.readings = []health.Reading{{Key: key, Level: health.Critical}}
		r.run(5 * time.Minute)
		if got, want := *calls, minutes(0, 2, 4); !slices.Equal(got, want) {
			t.Fatalf("%s: called at %v, want %v", key, got, want)
		}
	}
	r, _, calls := archiveRig(t, false)
	r.seen.readings = []health.Reading{{Key: "memory", Level: health.Warning}, {Key: "disk", Level: health.Critical}}
	r.run(5 * time.Minute)
	if len(*calls) != 0 {
		t.Fatalf("called at %v", *calls)
	}
}

func TestArchiveIsRecorded(t *testing.T) {
	r, d, _ := archiveRig(t, false)
	done := false
	d.run = func(time.Duration) ([]autoarchive.Result, error) {
		if done {
			return nil, nil
		}
		done = true
		return []autoarchive.Result{{Session: archivedID, Agent: "claude", Cwd: "/home/u/code/shop", Stopped: []int32{10},
			Freed: 3 << 29, Reason: "archived by hobb: idle for 13h"}}, nil
	}
	r.run(25 * time.Minute)
	got := r.actions()
	if len(got) != 1 || got[0].Action != "archive" || got[0].Session != archivedID {
		t.Fatalf("actions %+v", got)
	}
	for _, s := range []string{"shop", "idle for 13h", "1.5 GB", "claude --resume " + archivedID} {
		if !strings.Contains(got[0].Text, s) {
			t.Errorf("lacks %q: %s", s, got[0].Text)
		}
	}
	if strings.Contains(got[0].Text, "/home/u") {
		t.Errorf("more than the folder name: %s", got[0].Text)
	}
}

func TestArchiveErrorIsSaidOnceAndLimitsStillWork(t *testing.T) {
	r, d, _ := archiveRig(t, false)
	d.run = func(time.Duration) ([]autoarchive.Result, error) { return nil, errors.New("no process table") }
	r.a.duties = []duty{d, r.d}
	r.run(31 * time.Minute)
	if n := strings.Count(r.errs.String(), "no process table"); n != 1 || len(r.applied) == 0 {
		t.Fatalf("said %d times, limited %v", n, r.applied)
	}
}

func TestArchiveDryRunOnlySaysOnce(t *testing.T) {
	r, d, _ := archiveRig(t, true)
	d.run = func(time.Duration) ([]autoarchive.Result, error) {
		t.Error("ran in a dry run")
		return nil, nil
	}
	used := r.now.Add(-13 * time.Hour)
	d.look = func(time.Duration) (autoarchive.Look, error) {
		s := activity.Session{Agent: "claude", ID: archivedID, Pid: 10, Cwd: "/home/u/code/shop",
			Status: activity.Idle, Unused: true, LastActive: &used}
		busy := s
		busy.ID, busy.Pid, busy.Status = "1a1b2c3d-1111-2222-3333-444455556666", 11, activity.Busy
		return autoarchive.Look{Report: activity.Report{Sessions: []activity.Session{s, busy}}, Facts: autoarchive.Facts{
			Created: map[int32]int64{10: 1, 11: 1}, Parents: map[int32]int32{}, Ancestors: map[int32]bool{},
			Listening: func(int32) ([]uint32, error) { return nil, nil },
			Attached:  func(activity.Session) (bool, error) { return false, nil },
		}}, nil
	}
	r.run(35 * time.Minute)
	got := r.out.String()
	if strings.Count(got, "would archive") != 1 || !strings.Contains(got, "shop") || !strings.Contains(got, archivedID) {
		t.Fatalf("out %s", got)
	}
	if left, err := os.ReadDir(filepath.Dir(r.a.log)); err != nil || len(left) != 0 {
		t.Fatalf("left %v %v", left, err)
	}
}

func TestWatchArchiveAfterIsRefused(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	for _, args := range [][]string{
		{"watch", "--act", "--dry-run", "--archive-after", "59m"},
		{"watch", "--act", "--dry-run", "--archive-after", "-1h"},
		{"watch", "--archive-after", "12h"},
	} {
		var out, errs bytes.Buffer
		if code := run(args, &out, &errs); code != 2 || !strings.Contains(errs.String(), "--archive-after") {
			t.Errorf("%v: %d %s", args, code, errs.String())
		}
	}
}

func TestArchiveOff(t *testing.T) {
	if d := newArchiveDuty(0); d != nil {
		t.Fatal("0 must turn archiving off")
	}
}
