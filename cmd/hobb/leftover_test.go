package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/session"
)

// SessionEnd stops leftover servers and watchers; work that may be meant to go
// on is left running.
func TestEndPlanStopsOnlyLeftoverServers(t *testing.T) {
	unreadable := func(int32) (bool, error) { return false, errors.New("gone") }
	only := func(pid int32) func(int32) (bool, error) {
		return func(p int32) (bool, error) { return p == pid, nil }
	}
	for _, c := range []struct {
		name        string
		root, child string
		listen      []int32
		inSlice     func(int32) (bool, error)
		stopped     bool
	}{
		{name: "a listener", root: "node app.js", listen: []int32{40}, stopped: true},
		{name: "a child that listens", root: "node app.js", child: "node worker.js", listen: []int32{41}, stopped: true},
		{name: "one listener and one plain member", root: "node app.js", child: "node job.js", listen: []int32{40}, stopped: true},
		{name: "a watcher without a port", root: "node /src/app/node_modules/.bin/nodemon app.js", stopped: true},
		{name: "a watching child", root: "node run.js", child: "node /src/app/node_modules/typescript/bin/tsc -w", stopped: true},
		{name: "a plain long job without a port", root: "node migrate.js"},
		{name: "a build without a port", root: "node /src/app/node_modules/.bin/vite build"},
		{name: "a member in the slice", root: "node app.js", child: "node render.js", listen: []int32{40}, inSlice: only(41)},
		{name: "a server in the slice", root: "node app.js", listen: []int32{40}, inSlice: only(40)},
		{name: "an unreadable cgroup", root: "node app.js", listen: []int32{40}, inSlice: unreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			snap := newFakeSnap()
			snap.add(40, 13, 4000, "node.exe", testWtA, c.root)
			if c.child != "" {
				snap.add(41, 40, 4100, "node.exe", testWtA, c.child)
			}
			snap.listen(c.listen...)
			if c.inSlice == nil {
				c.inSlice = noSlice
			}
			s := session.Session{
				ID: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA,
				Groups: []session.Group{{Root: 40, Created: 4000, Proven: true}},
			}
			want := []int32(nil)
			if c.stopped {
				want = []int32{40}
			}
			plan := endPlan(s, snap, c.inSlice, fakeGit{}, nil, time.UnixMilli(10000))
			if got := plannedRoots(plan); !slices.Equal(got, want) {
				t.Fatalf("planned roots = %v, want %v", got, want)
			}
		})
	}
}
