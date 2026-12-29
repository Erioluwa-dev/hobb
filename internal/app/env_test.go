package app

import (
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

func TestEnvironmentSessions(t *testing.T) {
	const id = "abcd1234-session"
	live := session.Session{ID: id, Agent: "claude", AgentPid: 12, AgentCreated: 42}
	ended := live
	ended.Ended = time.Unix(1, 0)
	for _, c := range []struct {
		name     string
		sessions []session.Session
		ids      []string
		initial  model.Group
		want     string
		state    model.State
		reason   string
	}{
		{"live", []session.Session{live}, []string{id}, model.Group{Root: 10, State: model.Orphaned}, id, model.Detached, "still live"},
		{"ended", []session.Session{ended}, []string{id}, model.Group{Root: 10, State: model.Orphaned}, id, model.Orphaned, "ended"},
		{"unknown", nil, []string{id}, model.Group{Root: 10, State: model.Orphaned}, id, model.Orphaned, "unknown"},
		{"both", []session.Session{live, {ID: "other", Agent: "codex", AgentPid: 13, AgentCreated: 43}}, []string{id, "other"}, model.Group{Root: 10, State: model.Orphaned}, id, model.Detached, "unsure"},
		{"recorded wins", []session.Session{live}, []string{id}, model.Group{Root: 10, State: model.Orphaned, Session: "recorded", SessionProven: true}, "recorded", model.Orphaned, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			groups := []model.Group{c.initial}
			applyEnvSessions(groups, c.sessions, map[int32]int64{12: 42, 13: 43}, func(pid int32) []string {
				if pid == 10 {
					return c.ids
				}
				return nil
			})
			g := groups[0]
			if g.Session != c.want || g.State != c.state || (c.name != "recorded wins" && g.SessionProven) || (c.reason != "" && !strings.Contains(strings.Join(g.Reasons, " "), c.reason)) {
				t.Fatalf("got %+v", g)
			}
		})
	}
}

func TestEnvironmentDoesNotMakeGroupsOrphaned(t *testing.T) {
	for _, state := range []model.State{model.Active, model.Stale, model.Detached} {
		groups := []model.Group{{Root: 10, State: state}}
		applyEnvSessions(groups, []session.Session{{ID: "gone", Ended: time.Unix(1, 0)}}, nil, func(int32) []string { return []string{"gone"} })
		if groups[0].State != state {
			t.Fatalf("state %s became %s", state, groups[0].State)
		}
	}
}

func TestEnvironmentReleaseMembersAndHandover(t *testing.T) {
	s := session.Session{ID: "inner", Agent: "codex", AgentPid: 12, AgentCreated: 42, Ended: time.Unix(1, 0), Handover: true}
	groups := []model.Group{{Root: 10, Members: []model.Process{{Pid: 11}, {Pid: 10}}, State: model.Orphaned, Claim: &model.Claim{Verdict: model.Release}}}
	var reads []int32
	applyEnvSessions(groups, []session.Session{s}, map[int32]int64{12: 42}, func(pid int32) []string {
		reads = append(reads, pid)
		if pid == 11 {
			return []string{"inner"}
		}
		return nil
	})
	if groups[0].Session != "inner" || groups[0].State != model.Orphaned || !strings.Contains(strings.Join(groups[0].Reasons, " "), "still live") {
		t.Fatalf("got %+v", groups[0])
	}
	if len(reads) < 2 || reads[0] != 10 || reads[1] != 11 {
		t.Fatalf("read order %v", reads)
	}
}

func TestEnvironmentNestedSession(t *testing.T) {
	sessions := []session.Session{{ID: "outer", Agent: "claude", AgentPid: 12, AgentCreated: 42}, {ID: "inner", Agent: "codex", AgentPid: 13, AgentCreated: 43}}
	groups := []model.Group{{Root: 10, State: model.Orphaned}}
	applyEnvSessions(groups, sessions, map[int32]int64{12: 42, 13: 43}, func(pid int32) []string {
		if pid == 10 {
			return []string{"outer", "inner"}
		}
		if pid == 13 {
			return []string{"outer"}
		}
		return nil
	})
	if groups[0].Session != "inner" || strings.Contains(strings.Join(groups[0].Reasons, " "), "unsure") {
		t.Fatalf("got %+v", groups[0])
	}
}
