// Package model holds the plain data shared by the platform, engine and
// render layers.
package model

import "time"

type State string

const (
	Active   State = "active"
	Orphaned State = "orphaned"
	// Detached: the launcher is gone but a live host process has its cwd in
	// the group's worktree, so someone may still be using it.
	Detached State = "detached"
	Stale    State = "stale"
)

// LiveInWorktree starts the part of a detached group's reason that names the
// live process, so kill can quote it without re-deriving it.
const LiveInWorktree = "live in the worktree: "

// Owner is the git worktree a process works for. Project is the directory
// holding the common .git dir, so every worktree of one repo shares it.
type Owner struct {
	Worktree string `json:"worktree"`
	Branch   string `json:"branch"`
	Project  string `json:"project"`
	Main     bool   `json:"main"`
}

// ProcInfo is the cheap part of a process, read for every process on the
// machine so the parent chain can be walked.
type ProcInfo struct {
	Pid  int32  `json:"pid"`
	PPid int32  `json:"ppid"`
	Name string `json:"name"`
	// Created is ms since epoch; 0 when the process could not be queried.
	Created int64 `json:"created"`
	// Supervised: a service manager runs it, so having no launcher is normal.
	Supervised bool `json:"supervised,omitempty"`
}

// Detail is the expensive part, read only for processes that may be listed.
type Detail struct {
	Cmdline      string `json:"cmdline"`
	Cwd          string `json:"cwd"`
	CwdErr       string `json:"cwdErr,omitempty"`
	PrivateBytes uint64 `json:"privateBytes"`
}

type Process struct {
	ProcInfo
	Detail
	Ports    []uint32 `json:"ports"`
	Owner    *Owner   `json:"owner"`
	OwnerVia string   `json:"ownerVia"`
}

// SessionFact is what the engine needs to know about the agent session that
// launched a group.
type SessionFact struct {
	ID    string
	Agent string
	// AgentPid and AgentCreated identify the agent process exactly; a pid
	// alone may since have been recycled.
	AgentPid     int32
	AgentCreated int64
	Ended        bool
	Proven       bool
}

// ShortID is the first 8 characters of a session id, enough to tell
// sessions apart in a table.
func ShortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Verdict is an agent's answer about a group it may still be using.
type Verdict string

const (
	Keep    Verdict = "keep"
	Release Verdict = "release"
)

// Claim is what agents have said about a group: the newest live verdict,
// if any, and the inquiry still waiting for one, if any.
type Claim struct {
	Verdict Verdict   `json:"verdict,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at,omitzero"`
	// Until is when a keep stops counting; zero for a release.
	Until time.Time `json:"until,omitzero"`
	Note  string    `json:"note,omitempty"`
	// Session is the agent session that gave the verdict, when known.
	Session string `json:"session,omitempty"`
	// Overrode is the state a release replaced (detached), so a kill run by
	// the releasing session itself can put it back.
	Overrode State `json:"overrode,omitempty"`
	// Inquiry is the id of an open inquiry on the group.
	Inquiry string `json:"inquiry,omitempty"`
}

// ClaimText is the one-line form of a verdict, shared by the engine's
// reasons and kill's blocks so both name the same who and until.
func ClaimText(c Claim) string {
	switch c.Verdict {
	case Keep:
		return "kept by " + c.By + " until " + c.Until.Local().Format("2006-01-02 15:04")
	case Release:
		return "released by " + c.By
	}
	return ""
}

type Group struct {
	Root    int32  `json:"root"`
	Command string `json:"command"`
	// StartedAt is the root's creation time; zero when it could not be read.
	StartedAt time.Time `json:"startedAt,omitzero"`
	Owner     *Owner    `json:"owner"`
	OwnerVia  string    `json:"ownerVia"`
	Agent     string    `json:"agent,omitempty"`
	// Session is the agent session that recorded launching this group.
	Session       string `json:"session,omitempty"`
	SessionProven bool   `json:"sessionProven,omitempty"`
	SessionEnv    bool   `json:"sessionEnv,omitempty"`
	// Claim is set when an agent keeps or releases the group, or has been
	// asked to.
	Claim *Claim `json:"claim,omitempty"`
	State State  `json:"state"`
	// Merged is set whenever the owner worktree's branch is merged, whatever
	// the state, because `kill --stale` targets merged groups in any state.
	Merged       bool      `json:"merged"`
	Reasons      []string  `json:"reasons,omitempty"`
	Chain        []string  `json:"chain"`
	PrivateBytes uint64    `json:"privateBytes"`
	Ports        []uint32  `json:"ports"`
	Members      []Process `json:"members"`
}
