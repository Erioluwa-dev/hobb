package main

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

func row(pid int32, local, remote, status string) tcpConn {
	c := tcpConn{Pid: pid, Status: status, Local: netip.MustParseAddrPort(local)}
	if remote != "" {
		c.Remote = netip.MustParseAddrPort(remote)
	}
	return c
}

// endRig is a session that provably started server 40 (port 3040) and its
// worker 41.
func endRig(t *testing.T) (*fakeSnap, *fakeKiller, endDeps) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	path := filepath.Join(home, "sessions.jsonl")
	for _, e := range []session.Event{
		{Kind: session.Start, Time: time.UnixMilli(1000), Session: testSID, Agent: "claude", AgentPid: 12, AgentCreated: 1200, Worktree: testWtA, Cwd: testWtA},
		{Kind: session.Launch, Time: time.UnixMilli(4500), Session: testSID, Root: 40, RootCreated: 4000, Proven: true},
	} {
		if err := session.Append(path, e); err != nil {
			t.Fatal(err)
		}
	}
	snap := newFakeSnap()
	snap.add(40, 13, 4000, "node.exe", testWtA, "node server.js")
	snap.add(41, 40, 4100, "node.exe", testWtA, "node worker.js")
	snap.listen(40)
	k := newFakeKiller(snap)
	return snap, k, fakeEndDeps(snap, k, time.UnixMilli(10000))
}

func TestEndKillLeavesAGroupInUse(t *testing.T) {
	server := row(40, "127.0.0.1:3040", "127.0.0.1:50000", "ESTABLISHED")
	table := func(rows ...tcpConn) func(*endDeps) {
		return func(d *endDeps) { d.conns = func() ([]tcpConn, error) { return rows, nil } }
	}
	// spend makes pid use this much CPU during the sample.
	spend := func(pid int32, used time.Duration) func(*endDeps) {
		return func(d *endDeps) {
			var waited time.Duration
			d.wait = func(w time.Duration) { waited += w }
			d.cpu = func(p int32) (time.Duration, error) {
				if p == pid && waited > 0 {
					return used, nil
				}
				return 0, nil
			}
		}
	}
	for _, c := range []struct {
		name    string
		set     func(*endDeps)
		stopped bool
	}{
		{name: "idle", set: table(row(40, "0.0.0.0:3040", "", "LISTEN")), stopped: true},
		{name: "a connection closing", set: table(row(40, "127.0.0.1:3040", "127.0.0.1:50000", "TIME_WAIT")), stopped: true},
		{name: "a client outside", set: table(server, row(500, "127.0.0.1:50000", "127.0.0.1:3040", "ESTABLISHED"))},
		{name: "a client elsewhere", set: table(server)},
		{name: "a client that cannot be read", set: table(server, row(0, "127.0.0.1:50000", "127.0.0.1:3040", "ESTABLISHED"))},
		{name: "a member as client", set: table(server, row(41, "127.0.0.1:50000", "127.0.0.1:3040", "ESTABLISHED")), stopped: true},
		{name: "a member as client of a dual-stack socket", set: table(
			row(40, "[::ffff:127.0.0.1]:3040", "[::ffff:127.0.0.1]:50000", "ESTABLISHED"),
			row(41, "127.0.0.1:50000", "127.0.0.1:3040", "ESTABLISHED")), stopped: true},
		{name: "a client of a port only the table shows", set: table(
			row(41, "0.0.0.0:9100", "", "LISTEN"),
			row(41, "127.0.0.1:9100", "127.0.0.1:50001", "ESTABLISHED"))},
		{name: "a member busy", set: spend(41, 100*time.Millisecond)},
		{name: "a member nearly idle", set: spend(41, 10*time.Millisecond), stopped: true},
		{name: "connections unreadable", set: func(d *endDeps) {
			d.conns = func() ([]tcpConn, error) { return nil, errors.New("no") }
		}},
		{name: "cpu unreadable", set: func(d *endDeps) {
			d.cpu = func(int32) (time.Duration, error) { return 0, errors.New("no") }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, k, d := endRig(t)
			c.set(&d)
			if err := endKillWith(testSID, d); err != nil {
				t.Fatal(err)
			}
			want := []int32(nil)
			if c.stopped {
				want = []int32{41, 40}
			}
			if !slices.Equal(k.killed, want) {
				t.Fatalf("killed = %v, want %v", k.killed, want)
			}
		})
	}
}

// A test run that starts while the group is being measured was never measured.
func TestEndKillLeavesAGroupThatGrewDuringTheSample(t *testing.T) {
	snap, k, d := endRig(t)
	d.wait = func(time.Duration) {
		snap.add(42, 40, 4200, "node.exe", testWtA, "node test.js")
		k.live[42] = 4200
	}
	if err := endKillWith(testSID, d); err != nil {
		t.Fatal(err)
	}
	if len(k.killed) != 0 {
		t.Fatalf("killed = %v, want none", k.killed)
	}
}

func TestEndKillSamplesOnceAndOnlyWithCandidates(t *testing.T) {
	_, _, d := endRig(t)
	waits := 0
	d.wait = func(time.Duration) { waits++ }
	if err := endKillWith(testSID, d); err != nil || waits != 1 {
		t.Fatalf("waited %d times (%v)", waits, err)
	}
	_, _, d = endRig(t)
	waits = 0
	d.wait = func(time.Duration) { waits++ }
	d.snapshot = func() (engine.Snapshot, error) { return newFakeSnap(), nil }
	if err := endKillWith(testSID, d); err != nil || waits != 0 {
		t.Fatalf("waited %d times with nothing to stop (%v)", waits, err)
	}
}

// What changes between the first look and the stop still counts: the second look
// reads the session and the claims again, and connections are asked for last.
func TestEndKillSeesWhatChangedWhileItMeasured(t *testing.T) {
	add := func(t *testing.T, name string, write func(path string) error) {
		t.Helper()
		if err := write(filepath.Join(os.Getenv("HOBB_HOME"), name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		during func(*testing.T)
	}{
		{"handed over", func(t *testing.T) {
			add(t, "sessions.jsonl", func(p string) error {
				return session.Append(p, session.Event{Kind: session.End, Time: time.UnixMilli(9000), Session: testSID, Handover: true})
			})
		}},
		{"claimed to keep", func(t *testing.T) {
			add(t, "inquiries.jsonl", func(p string) error {
				return inquiry.Append(p, inquiry.Event{Kind: inquiry.Claim, Time: time.UnixMilli(10000), Root: 40, RootCreated: 4000,
					Verdict: model.Keep, By: "other-agent", Until: time.UnixMilli(10000).Add(time.Hour)})
			})
		}},
		{"claims unreadable", func(t *testing.T) {
			add(t, "inquiries.jsonl", func(p string) error { return os.WriteFile(p, []byte("not-json\n"), 0o600) })
		}},
		{"sessions unreadable", func(t *testing.T) {
			add(t, "sessions.jsonl", func(p string) error { return os.WriteFile(p, []byte("not-json\n"), 0o600) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, k, d := endRig(t)
			d.wait = func(time.Duration) { c.during(t) }
			if err := endKillWith(testSID, d); err != nil {
				t.Fatal(err)
			}
			if len(k.killed) != 0 {
				t.Fatalf("killed = %v, want none", k.killed)
			}
		})
	}
}

func TestEndKillLeavesAServerAClientReachedDuringTheSecondLook(t *testing.T) {
	for name, table := range map[string]func() ([]tcpConn, error){
		"a client": func() ([]tcpConn, error) {
			return []tcpConn{row(500, "127.0.0.1:50000", "127.0.0.1:3040", "ESTABLISHED"), row(40, "127.0.0.1:3040", "127.0.0.1:50000", "ESTABLISHED")}, nil
		},
		"unreadable": func() ([]tcpConn, error) { return nil, errors.New("no") },
	} {
		t.Run(name, func(t *testing.T) {
			snap, k, d := endRig(t)
			looks, late := 0, false
			d.snapshot = func() (engine.Snapshot, error) {
				looks++
				late = looks > 1
				return snap, nil
			}
			d.conns = func() ([]tcpConn, error) {
				if late {
					return table()
				}
				return nil, nil
			}
			if err := endKillWith(testSID, d); err != nil {
				t.Fatal(err)
			}
			if len(k.killed) != 0 {
				t.Fatalf("killed = %v, want none", k.killed)
			}
		})
	}
}

// killHook runs before once, just ahead of the first kill.
type killHook struct {
	*fakeKiller
	before func()
}

func (k *killHook) Kill(pid int32, created int64) error {
	if f := k.before; f != nil {
		k.before = nil
		f()
	}
	return k.fakeKiller.Kill(pid, created)
}

// Stopping a server can take seconds: the next one is looked at again first.
func TestEndKillLooksAgainBeforeEachServer(t *testing.T) {
	at := time.UnixMilli(10000)
	file := func(name string) string { return filepath.Join(os.Getenv("HOBB_HOME"), name) }
	for _, c := range []struct {
		name   string
		during func(*testing.T, *fakeSnap, *endDeps)
		killed []int32
		errs   []string
	}{
		{name: "nothing changed", during: func(*testing.T, *fakeSnap, *endDeps) {}, killed: []int32{41, 40, 50}},
		{name: "claimed to keep", during: func(t *testing.T, _ *fakeSnap, _ *endDeps) {
			if err := inquiry.Append(file("inquiries.jsonl"), inquiry.Event{Kind: inquiry.Claim, Time: at, Root: 50, RootCreated: 5000,
				Verdict: model.Keep, By: "other-agent", Until: at.Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}, killed: []int32{41, 40}},
		{name: "handed over", during: func(t *testing.T, _ *fakeSnap, _ *endDeps) {
			if err := session.Append(file("sessions.jsonl"), session.Event{Kind: session.End, Time: time.UnixMilli(9000), Session: testSID, Handover: true}); err != nil {
				t.Fatal(err)
			}
		}, killed: []int32{41, 40}},
		{name: "members changed", during: func(_ *testing.T, snap *fakeSnap, _ *endDeps) {
			snap.add(51, 50, 5100, "node.exe", testWtA, "node test.js")
		}, killed: []int32{41, 40}},
		// The log is a directory too, so the first server's own problem must
		// come back with the failed look.
		{name: "look fails", during: func(t *testing.T, _ *fakeSnap, d *endDeps) {
			if err := os.Mkdir(file("kills.jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
			d.snapshot = func() (engine.Snapshot, error) { return nil, errors.New("no snapshot") }
		}, killed: []int32{41, 40}, errs: []string{"no snapshot", "group 40 was NOT logged"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			snap, k, d := endRig(t)
			if err := session.Append(file("sessions.jsonl"), session.Event{Kind: session.Launch, Time: time.UnixMilli(5500), Session: testSID,
				Root: 50, RootCreated: 5000, Proven: true}); err != nil {
				t.Fatal(err)
			}
			snap.add(50, 13, 5000, "node.exe", testWtA, "node other.js")
			snap.listen(50)
			k.live[50] = 5000
			// endKillWith gets a copy of d, so the snapshot goes through this one.
			live := d
			d.snapshot = func() (engine.Snapshot, error) { return live.snapshot() }
			d.killer = &killHook{fakeKiller: k, before: func() { c.during(t, snap, &live) }}
			err := endKillWith(testSID, d)
			if len(c.errs) == 0 && err != nil {
				t.Fatal(err)
			}
			for _, want := range c.errs {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q in it", err, want)
				}
			}
			if !slices.Equal(k.killed, c.killed) {
				t.Fatalf("killed = %v, want %v", k.killed, c.killed)
			}
		})
	}
}
