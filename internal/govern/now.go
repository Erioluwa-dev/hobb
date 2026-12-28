package govern

import (
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// inYieldSlice says whether every member runs in scope.Slice, where heavy jobs
// are started and all together yield to other work. One that has ended
// has no cgroup and uses nothing, so it does not count.
func inYieldSlice(members []activity.Member, cgroup func(int32) string) bool {
	in := false
	for _, m := range members {
		switch group := cgroup(m.Pid); {
		case group == "":
		case slices.Contains(strings.Split(group, "/"), scope.Slice):
			in = true
		default:
			return false
		}
	}
	return in
}

// Look is how long CPU use is measured for advice.
const Look = 300 * time.Millisecond

// Now looks at the machine and advises.
func Now(warn func(string)) (Advice, error) {
	r, err := activity.Take(Look, 3*time.Hour, warn)
	if err != nil {
		return Advice{}, err
	}
	return From(r, warn)
}

// From advises on a report just taken.
func From(r activity.Report, warn func(string)) (Advice, error) {
	m, err := ReadMachine()
	if err != nil {
		return Advice{}, err
	}
	ls, err := List()
	if err != nil {
		warn(err.Error())
	}
	limited := map[int32]bool{}
	for _, l := range ls {
		limited[l.Pid] = true
	}
	for _, s := range r.Sessions {
		for _, j := range s.Jobs {
			if inYieldSlice(j.Members(), cgroup) {
				limited[j.Pid] = true
			}
		}
	}
	return Advise(m, r, limited), nil
}
