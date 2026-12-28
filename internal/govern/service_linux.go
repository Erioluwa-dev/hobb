package govern

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

type serviceSys struct {
	root      string
	cgroup    func(int32) string
	alive     func(activity.Member) bool
	systemctl func(...string) (string, error)
	// young: a child the job started after its members were listed.
	young func(pid int32, members []activity.Member, since uint64) bool
	since uint64 // when the members were listed
}

func realServiceSys() serviceSys {
	return serviceSys{
		root: "/sys/fs/cgroup", cgroup: cgroup, alive: activity.Alive, young: activity.Young,
		systemctl: func(args ...string) (string, error) { return run("systemctl", args...) },
	}
}

// ownService returns the service cgroup only when we can account for
// every PID in both directions, including delegated subgroups.
func (s serviceSys) ownService(members []activity.Member) string {
	if len(members) == 0 {
		return ""
	}
	group := s.cgroup(members[0].Pid)
	if !filepath.IsAbs(group) || filepath.Clean(group) != group {
		return ""
	}
	for !strings.HasSuffix(group, ".service") {
		if group == "/" {
			return ""
		}
		group = filepath.Dir(group)
	}
	found := make(map[int32]bool, len(members))
	for _, m := range members {
		found[m.Pid] = false
	}
	err := filepath.WalkDir(filepath.Join(s.root, group), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return err
		}
		for _, field := range strings.Fields(string(b)) {
			pid, err := strconv.ParseInt(field, 10, 32)
			_, ours := found[int32(pid)]
			if err == nil && !ours && s.young != nil {
				ours = s.young(int32(pid), members, s.since)
			}
			if err != nil || pid <= 0 || !ours {
				return fmt.Errorf("unexpected cgroup pid %q", field)
			}
			found[int32(pid)] = true
		}
		return nil
	})
	if err != nil {
		return ""
	}
	for i, m := range members {
		path := s.cgroup(m.Pid)
		if i > 0 && path == "" && !found[m.Pid] && !s.alive(m) {
			continue // ended, and its pid is unused: a busy job's processes come and go
		}
		if !found[m.Pid] || (path != group && !strings.HasPrefix(path, group+"/")) || !s.alive(m) {
			return ""
		}
	}
	return group
}

type serviceState struct {
	group, invocation string
	weight            int   // -1 when unset, 0 for idle
	quota             int64 // microseconds per second, 0 for infinity
}

var errNoService = errors.New("service not found")

func (s serviceSys) show(unit string) (serviceState, error) {
	out, err := s.systemctl("show", "--all", "-p", "LoadState", "-p", "ControlGroup", "-p", "InvocationID",
		"-p", "CPUWeight", "-p", "CPUQuotaPerSecUSec", "--", unit)
	if err != nil {
		return serviceState{}, err
	}
	props := make(map[string]string)
	for line := range strings.Lines(out) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		props[k] = v
	}
	if props["LoadState"] == "not-found" {
		return serviceState{}, errNoService
	}
	state := serviceState{group: props["ControlGroup"], invocation: props["InvocationID"], weight: -1}
	const unset = "18446744073709551615"
	switch w := props["CPUWeight"]; w {
	case "[not set]", unset:
	case "idle":
		state.weight = 0
	default:
		n, err := strconv.Atoi(w)
		if err != nil || n < 0 || n > 10000 {
			return state, fmt.Errorf("%s: invalid CPUWeight %q", unit, w)
		}
		state.weight = n
	}
	switch q := props["CPUQuotaPerSecUSec"]; q {
	case "infinity", unset:
	default:
		d, err := parseSpan(q)
		if err != nil || d <= 0 || d%time.Microsecond != 0 {
			return state, fmt.Errorf("%s: invalid CPUQuotaPerSecUSec %q", unit, q)
		}
		state.quota = d.Microseconds()
	}
	return state, nil
}

const usPerPercent = 10000

// parseProps reads back what props wrote.
func parseProps(props string) serviceState {
	v := serviceState{weight: -1}
	for _, p := range strings.Fields(props) {
		k, val, _ := strings.Cut(p, "=")
		switch k {
		case "CPUWeight":
			if n, err := strconv.Atoi(val); err == nil {
				v.weight = n
			}
		case "CPUQuota":
			if n, err := strconv.ParseFloat(strings.TrimSuffix(val, "%"), 64); err == nil {
				v.quota = int64(math.Round(n * usPerPercent))
			}
		}
	}
	return v
}

func (v serviceState) tighter(weight, quota int) serviceState {
	if v.weight < 0 || weight < v.weight {
		v.weight = weight
	}
	if q := int64(quota) * usPerPercent; q > 0 && (v.quota == 0 || q < v.quota) {
		v.quota = q
	}
	return v
}

func (v serviceState) props() []string {
	w, q := "CPUWeight=", "CPUQuota="
	if v.weight >= 0 {
		w += strconv.Itoa(v.weight)
	}
	if v.quota > 0 {
		n := fmt.Sprintf("%d.%04d", v.quota/usPerPercent, v.quota%usPerPercent)
		q += strings.TrimSuffix(strings.TrimRight(n, "0"), ".") + "%"
	}
	return []string{w, q}
}

// An empty target selects the nice path. Save a nonempty target before apply.
func (s serviceSys) plan(members []activity.Member, weight, quota int) (Target, error) {
	group := s.ownService(members)
	if group == "" {
		return Target{}, nil
	}
	unit := filepath.Base(group)
	v, err := s.show(unit)
	if errors.Is(err, errNoService) || err == nil && v.group != group {
		return Target{}, nil
	}
	if err != nil {
		return Target{}, err
	}
	if v.invocation == "" {
		return Target{}, fmt.Errorf("%s has no InvocationID", unit)
	}
	if weight < 1 || weight > 100 || quota < 0 || int64(quota) > math.MaxInt64/usPerPercent {
		return Target{}, errors.New("invalid CPU weight or quota")
	}
	return Target{
		Unit: unit, InvocationID: v.invocation, Pid: members[0].Pid, Start: members[0].StartTicks,
		Before: strings.Join(v.props(), " "), Set: strings.Join(v.tighter(weight, quota).props(), " "),
	}, nil
}

// unwritten marks an apply that was refused before it wrote anything.
type unwritten struct{ error }

func (u unwritten) Unwrap() error { return u.error }

func (s serviceSys) apply(members []activity.Member, target Target) error {
	v, err := s.show(target.Unit)
	if err != nil {
		return unwritten{err}
	}
	current := v.props()
	if len(members) == 0 || members[0].Pid != target.Pid || members[0].StartTicks != target.Start ||
		v.invocation != target.InvocationID || v.group == "" || v.group != s.ownService(members) ||
		strings.Join(current, " ") != target.Before {
		return unwritten{fmt.Errorf("%s changed since planning", target.Unit)}
	}
	var changes []string
	for _, p := range strings.Fields(target.Set) {
		if !slices.Contains(current, p) {
			changes = append(changes, p)
		}
	}
	if err := s.write(target.Unit, changes); err != nil {
		return err
	}
	if s.ownService(members) != v.group {
		return fmt.Errorf("%s has other work in it since, or has ended", target.Unit)
	}
	return nil
}

func (s serviceSys) write(unit string, changes []string) error {
	if len(changes) == 0 {
		return nil
	}
	if _, err := s.systemctl(append([]string{"set-property", "--runtime", "--", unit}, changes...)...); err != nil {
		return err
	}
	v, err := s.show(unit)
	if err != nil {
		return err
	}
	current := v.props()
	for _, p := range changes {
		if !slices.Contains(current, p) {
			return fmt.Errorf("%s did not retain %s", unit, p)
		}
	}
	return nil
}

// Runtime properties survive a service restart, but not a reboot. Restore
// each independently, including after a partially applied pending record.
func (s serviceSys) undo(currentBoot, recordBoot string, target Target) ([]string, error) {
	if currentBoot == "" || recordBoot == "" {
		return nil, errors.New("cannot verify service boot ID")
	}
	if currentBoot != recordBoot {
		return nil, nil
	}
	v, err := s.show(target.Unit)
	if errors.Is(err, errNoService) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	before, set := strings.Fields(target.Before), strings.Fields(target.Set)
	if len(before) != 2 || len(set) != 2 {
		return nil, fmt.Errorf("invalid limits for %s", target.Unit)
	}
	var changes, left []string
	for i, cur := range v.props() {
		key, _, _ := strings.Cut(cur, "=")
		if !strings.HasPrefix(before[i], key+"=") || !strings.HasPrefix(set[i], key+"=") {
			return nil, fmt.Errorf("invalid %s record for %s", key, target.Unit)
		}
		switch {
		case before[i] == set[i], cur == before[i]:
			continue
		case cur == set[i]:
			changes = append(changes, before[i])
		default:
			left = append(left, fmt.Sprintf("%s has %s, expected %s; left alone", target.Unit, cur, set[i]))
		}
	}
	return left, s.write(target.Unit, changes)
}
