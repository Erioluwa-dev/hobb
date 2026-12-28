// Package replay measures how accurate hobb's decisions are: recorded
// situations go through the real decision code and the answers are compared
// with what a careful person says is right. It holds tests only.
//
// Each file in testdata is one area. A scenario's want is written from the
// situation, not from what the code does. One the code gets wrong stays as it
// is, marked known_miss with the reason.
package replay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/govern"
	"github.com/Erioluwa-dev/hobb/internal/health"
)

type scenario struct {
	Name      string          `json:"name"`
	Situation string          `json:"situation"`
	Input     json.RawMessage `json:"input"`
	// Want is every claim the tool should make; empty means it should be quiet.
	Want      []string `json:"want"`
	Reason    string   `json:"reason"`
	KnownMiss string   `json:"known_miss,omitempty"`
}

type machineInput struct {
	At      time.Time      `json:"at"`
	Machine govern.Machine `json:"machine"`
	worldInput
	Limited []int32 `json:"limited"`
}

type worldInput struct {
	Procs     []proc   `json:"procs"`
	Claude    []record `json:"claude"`
	Hidden    int      `json:"hidden"`
	IdleLimit string   `json:"idle_limit"`
}

type proc struct {
	Pid       int32     `json:"pid"`
	PPid      int32     `json:"ppid"`
	Comm      string    `json:"comm"`
	Args      []string  `json:"args"`
	Cwd       string    `json:"cwd"`
	Started   time.Time `json:"started"`
	CPU       float64   `json:"cpu"`
	PrivateMB uint64    `json:"private_mb"`
	Ports     []uint32  `json:"ports"`
	EnvClaude string    `json:"env_claude"`
	ClaudePid int32     `json:"claude_pid"`
}

type record struct {
	Pid        int32     `json:"pid"`
	Session    string    `json:"session"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	LastActive time.Time `json:"last_active"`
}

func decode(t *testing.T, raw []byte, into any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T, at time.Time, w worldInput) activity.Report {
	t.Helper()
	idle, err := time.ParseDuration(w.IdleLimit)
	if err != nil || at.IsZero() {
		t.Fatalf("need at and idle_limit: %v", err)
	}
	in := activity.Input{Now: at, IdleLimit: idle, Hidden: w.Hidden, Procs: map[int32]*activity.Proc{}}
	for _, p := range w.Procs {
		in.Procs[p.Pid] = &activity.Proc{Pid: p.Pid, PPid: p.PPid, Comm: p.Comm, Args: p.Args, Cwd: p.Cwd,
			Started: p.Started, StartTicks: uint64(p.Started.Unix()), CPU: p.CPU, Private: p.PrivateMB << 20,
			Ports: p.Ports, Env: activity.EnvIDs{Claude: p.EnvClaude, ClaudePid: p.ClaudePid}}
	}
	for _, r := range w.Claude {
		p := in.Procs[r.Pid]
		if p == nil {
			t.Fatalf("record for missing process %d", r.Pid)
		}
		in.Claude = append(in.Claude, activity.ClaudeRecord{Pid: r.Pid, ProcStart: strconv.FormatUint(p.StartTicks, 10),
			SessionID: r.Session, Name: r.Name, Status: r.Status, UpdatedAt: r.LastActive.UnixMilli()})
	}
	return activity.Build(in)
}

func advise(t *testing.T, raw []byte) []string {
	var in machineInput
	decode(t, raw, &in)
	limited := map[int32]bool{}
	for _, pid := range in.Limited {
		limited[pid] = true
	}
	var got []string
	report := build(t, in.At, in.worldInput)
	for _, i := range govern.Advise(in.Machine, report, limited).Items {
		switch {
		case i.Resource == "cpu" && report.Other != nil && i.Pid == report.Other.Pid:
			got = append(got, fmt.Sprintf("outsider %d", i.Pid))
		case i.Resource == "cpu" && i.Command != "":
			got = append(got, fmt.Sprintf("limit %d", i.Pid))
		case i.Resource == "cpu" && i.Pid != 0:
			got = append(got, fmt.Sprintf("yields %d", i.Pid))
		case i.Resource == "cpu":
			got = append(got, "cpu nobody")
		case i.Command != "":
			got = append(got, "archive "+i.Session)
		default:
			got = append(got, fmt.Sprintf("memory hog %d", i.Pid))
		}
	}
	return got
}

func room(t *testing.T, raw []byte) []string {
	var in struct {
		At      time.Time      `json:"at"`
		Machine govern.Machine `json:"machine"`
	}
	decode(t, raw, &in)
	if d := govern.Room(in.Machine); !d.OK {
		return []string{"no " + d.Short}
	}
	return nil
}

// alerts runs the watch's rounds over one bottleneck. A segment's state holds
// until the next one: calm, unreadable (the advice reader fails) or the name
// of the job that is the bottleneck. Only the bottleneck reading can be built
// from outside package health, so the other sensors are not replayed.
func alerts(t *testing.T, raw []byte) []string {
	var in struct {
		Every    string    `json:"every"`
		Until    time.Time `json:"until"`
		Segments []struct {
			At      time.Time `json:"at"`
			State   string    `json:"state"`
			Restart bool      `json:"restart"`
		} `json:"segments"`
	}
	decode(t, raw, &in)
	every, err := time.ParseDuration(in.Every)
	if err != nil || every <= 0 || len(in.Segments) == 0 {
		t.Fatalf("need every and segments: %v", err)
	}
	tracker := &health.Tracker{}
	var got []string
	next, state := 0, ""
	for at := in.Segments[0].At; !at.After(in.Until); at = at.Add(every) {
		for next < len(in.Segments) && !in.Segments[next].At.After(at) {
			state = in.Segments[next].State
			if in.Segments[next].Restart {
				// What the watch does: save, stop, load.
				saved, err := json.Marshal(tracker)
				if err != nil {
					t.Fatal(err)
				}
				tracker = &health.Tracker{}
				if err := json.Unmarshal(saved, tracker); err != nil {
					t.Fatal(err)
				}
			}
			next++
		}
		result := health.Result{Sources: map[string]bool{"bottleneck": state != "unreadable"}}
		switch state {
		case "unreadable":
		case "calm":
			result.Readings = []health.Reading{health.Bottleneck(false, "calm")}
		default:
			result.Readings = []health.Reading{health.Bottleneck(true, state, state)}
		}
		for _, a := range tracker.UpdateResult(at, result) {
			claim := a.Time.UTC().Format("15:04:05") + " " + a.Level.String()
			if a.Level != health.OK {
				claim += " " + a.Text
			}
			if a.Repeat {
				claim += " repeat"
			}
			got = append(got, claim)
		}
	}
	return got
}

func unused(t *testing.T, raw []byte) []string {
	var in struct {
		At time.Time `json:"at"`
		worldInput
	}
	decode(t, raw, &in)
	var got []string
	for _, s := range build(t, in.At, in.worldInput).Sessions {
		if s.Unused {
			got = append(got, s.ID)
		}
	}
	return got
}

// beyond counts the claims in a that b does not hold, repeats included.
func beyond(a, b []string) int {
	left := slices.Clone(b)
	n := 0
	for _, x := range a {
		if i := slices.Index(left, x); i >= 0 {
			left = slices.Delete(left, i, i+1)
		} else {
			n++
		}
	}
	return n
}

// TestReplay fails when a scenario is wrong and not a known miss, and when a
// known miss is no longer wrong. The score counts scenarios, known misses as
// wrong; one scenario can be both a false alarm and a miss.
func TestReplay(t *testing.T) {
	areas := []struct {
		name   string
		answer func(*testing.T, []byte) []string
	}{{"advise", advise}, {"room", room}, {"alerts", alerts}, {"unused", unused}}
	table := []string{"area    right  total  false alarms  misses  known misses  a silent tool gets"}
	row := func(name string, n [6]int) {
		table = append(table, fmt.Sprintf("%-6s  %5d  %5d  %12d  %6d  %12d  %18d", name, n[0], n[1], n[2], n[3], n[4], n[5]))
	}
	var all [6]int
	for _, area := range areas {
		raw, err := os.ReadFile("testdata/" + area.name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var list []scenario
		decode(t, raw, &list)
		// right, total, false alarms, misses, known misses, quiet wanted
		var n [6]int
		names := map[string]bool{}
		for _, s := range list {
			if s.Name == "" || s.Situation == "" || s.Reason == "" || s.Want == nil || names[s.Name] {
				t.Errorf("%s/%q: needs a unique name, a situation, a want and a reason", area.name, s.Name)
			}
			names[s.Name] = true
			t.Run(area.name+"/"+s.Name, func(t *testing.T) {
				got := area.answer(t, s.Input)
				extra, missed := beyond(got, s.Want), beyond(s.Want, got)
				right := extra == 0 && missed == 0
				n[1]++
				if right {
					n[0]++
				}
				n[2] += min(extra, 1)
				n[3] += min(missed, 1)
				if len(s.Want) == 0 {
					n[5]++
				}
				answer := fmt.Sprintf("want [%s], got [%s]: %s", strings.Join(s.Want, "; "), strings.Join(got, "; "), s.Reason)
				switch {
				case s.KnownMiss == "" && !right:
					t.Error(answer)
				case s.KnownMiss != "" && right:
					t.Errorf("known miss now passes, remove known_miss: %s", answer)
				case s.KnownMiss != "":
					n[4]++
					t.Logf("known miss: %s\n%s", s.KnownMiss, answer)
				}
			})
		}
		row(area.name, n)
		for i := range all {
			all[i] += n[i]
		}
	}
	row("all", all)
	t.Log("scenarios, counted once each\n" + strings.Join(table, "\n"))
}
