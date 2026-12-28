// Package scope puts an agent's heavy command into a capped systemd scope of
// its own, so that a runaway job dies alone and heavy work yields CPU to
// everything else.
package scope

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Slice holds every heavy job, and so caps all of them together.
const Slice = "hobb.slice"

const (
	// weight of the slice against the default of 100 everything else has.
	weight = 20
	// reserve is what the slice never takes: the larger of this and a fifth.
	reserve = 1536 << 20
	// minAvailable is the memory the machine needs before a heavy start, and
	// minRoom what the slice has to have left under its cap.
	minAvailable = 1536 << 20
	minRoom      = 1 << 30
)

// SliceMax is the memory all heavy jobs may use together on a machine with
// total bytes. It is not ok on a machine too small to hold anything back.
func SliceMax(total uint64) (uint64, bool) {
	keep := max(uint64(reserve), total/5)
	if total <= keep {
		return 0, false
	}
	return total - keep, true
}

// keepFree is the memory hobb run leaves to everything else on the machine. Below
// it the machine counts as short.
func keepFree(total uint64) uint64 { return max(512<<20, total/8) }

// ScopeMax is the share of the slice one job may use.
func ScopeMax(slice uint64) uint64 { return slice / 4 * 3 }

var (
	sessionID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	// The random part has a fixed shape, so dashes in the session id are no
	// trouble.
	scopeName = regexp.MustCompile(`^hobb-([A-Za-z0-9-]{8,64})-[0-9a-f]{8}\.scope$`)
)

// Valid reports whether id can be part of a unit name.
func Valid(id string) bool { return sessionID.MatchString(id) }

// Name is the unit name of one job's scope.
func Name(session string, random uint32) string {
	return fmt.Sprintf("hobb-%s-%08x.scope", session, random)
}

// Session reads the session id out of a scope name or a cgroup path.
func Session(cgroupPath string) (id string, ok bool) {
	parts := strings.Split(cgroupPath, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if m := scopeName.FindStringSubmatch(parts[i]); m != nil {
			return m[1], true
		}
	}
	return "", false
}

// sliced reports whether a cgroup path lies in Slice.
func sliced(cgroupPath string) bool {
	return slices.Contains(strings.Split(cgroupPath, "/"), Slice)
}

// ErrLeft says the command runs where it was, on purpose.
var ErrLeft = errors.New("left where it is")

// ErrNoManager says systemd could not be asked, as in an agent's sandbox.
var ErrNoManager = errors.New("the service manager cannot be reached")

// Refusal says there was no room for a heavy command. It is the only error of
// Enter that should keep the command from starting.
type Refusal struct{ Short string }

func (r *Refusal) Error() string { return r.Short }
