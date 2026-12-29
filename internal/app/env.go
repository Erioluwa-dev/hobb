package app

import (
	"fmt"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/session"
)

// applyEnvSessions adds display evidence without changing launch records.
func applyEnvSessions(groups []model.Group, sessions []session.Session, alive map[int32]int64, read func(int32) []string) {
	byID := make(map[string]session.Session, len(sessions))
	for _, s := range sessions {
		byID[s.ID] = s
	}
	for i := range groups {
		g := &groups[i]
		if g.Session != "" {
			continue
		}
		ids := read(g.Root)
		for _, member := range g.Members {
			if len(ids) > 0 {
				break
			}
			if member.Pid != g.Root {
				ids = read(member.Pid)
			}
		}
		if len(ids) == 0 {
			continue
		}
		id := ids[0]
		unsure := len(ids) > 1
		if len(ids) > 1 {
			a, b := byID[ids[0]], byID[ids[1]]
			if envLive(a, alive) && envLive(b, alive) {
				for _, outer := range read(a.AgentPid) {
					if outer == b.ID {
						id, unsure = a.ID, false
					}
				}
				if unsure {
					for _, outer := range read(b.AgentPid) {
						if outer == a.ID {
							id, unsure = b.ID, false
						}
					}
				}
			}
		}
		// Prefer a known live session when only one of the markers is live.
		if unsure {
			firstLive, secondLive := envLive(byID[ids[0]], alive), envLive(byID[ids[1]], alive)
			if firstLive != secondLive {
				unsure = false
				if secondLive {
					id = ids[1]
				}
			}
		}
		s, known := byID[id]
		g.Session, g.SessionEnv = id, true
		if g.Agent == "" && known {
			g.Agent = s.Agent
		}
		label := "session " + model.ShortID(id)
		if known && s.Agent != "" {
			label = s.Agent + " " + label
		}
		reason := fmt.Sprintf("its environment names %s, unknown to hobb", label)
		switch {
		case known && envLive(s, alive):
			reason = fmt.Sprintf("its environment names %s, still live", label)
			if g.State == model.Orphaned && (g.Claim == nil || g.Claim.Verdict != model.Release) {
				g.State = model.Detached
			}
		case known:
			reason = fmt.Sprintf("its environment names %s, which ended or whose agent is gone", label)
		}
		if unsure {
			reason += "; unsure which session owns it"
		}
		g.Reasons = append([]string{reason}, g.Reasons...)
	}
}

func envLive(s session.Session, alive map[int32]int64) bool {
	created, ok := alive[s.AgentPid]
	return s.ID != "" && (s.Ended.IsZero() || s.Handover) && s.AgentPid != 0 && ok && created == s.AgentCreated
}
