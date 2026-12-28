package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

// A password on a command line must not outlive the process in our files or in
// what watch prints, which ends up in logs and mail.
func TestNoCommandLineIsKept(t *testing.T) {
	const secret = "hunter2"
	command := "/usr/bin/node server.js --db=postgres://app:" + secret + "@db/x"
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	t.Setenv(kill.LogEnv, "")
	now := time.Now()
	g := model.Group{Root: 40, Command: command, Session: "s1", Agent: "claude", StartedAt: now.Add(-time.Hour), State: model.Orphaned,
		Owner:   &model.Owner{Worktree: "/w", Branch: "b"},
		Members: []model.Process{{ProcInfo: model.ProcInfo{Pid: 40, Created: 4000}}}}

	path, err := inquiry.Path()
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := inquiry.Open(path, inquiry.Request{Group: g, From: "cleaner"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inquiry.Reply(path, q.ID, model.Keep, "mine", "", 0, "", now); err != nil {
		t.Fatal(err)
	}
	logPath, err := kill.LogPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := kill.AppendLog(logPath, kill.NewEntry(kill.Result{Item: kill.Item{Group: g}, Killed: g.Members}, now)); err != nil {
		t.Fatal(err)
	}

	job := activity.Job{Pid: 40, Command: command, CPU: 390, Private: 4 << 30, Started: now}
	idle := activity.Report{Time: now, Sessions: []activity.Session{{ID: "s1", Agent: "claude", Name: "film"}}}
	busy := activity.Report{Time: now, Sessions: []activity.Session{{ID: "s1", Agent: "claude", Name: "film", Jobs: []activity.Job{job}}}}
	events := append(activity.Changes(idle, busy), activity.Changes(busy, idle)...)
	if len(events) != 2 || events[0].Command != "node" || events[1].Command != "node" {
		t.Errorf("events %+v", events)
	}
	a := govern.Advise(govern.Machine{CPUs: 4, CPUNow: 90, CPUMinute: 90, MemoryTotal: 8 << 30, MemoryFree: 1 << 28}, busy, nil)
	if len(a.Items) < 2 {
		t.Fatalf("advice %+v", a)
	}
	printed, err := json.Marshal([]any{events, a, bottleneck(a)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(printed), secret) {
		t.Errorf("printed: %s", printed)
	}

	files := 0
	err = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), secret) {
			t.Errorf("%s: %s", p, b)
		}
		return err
	})
	if err != nil || files != 2 {
		t.Errorf("%d files, want inquiries and kills: %v", files, err)
	}
}
