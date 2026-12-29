package govern

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

const testGroup = "/workers.slice/workers-ci.slice/build@one.service"

var testJob = []activity.Member{{Pid: 41, StartTicks: 1}, {Pid: 42, StartTicks: 2}}

func procs(t *testing.T, root, group, pids string) {
	t.Helper()
	dir := filepath.Join(root, group)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(pids), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServiceMembership(t *testing.T) {
	for _, tc := range []struct {
		name, group, top, child string
		want                    bool
	}{
		{"custom slice", testGroup, "42", "41", true},
		{"system slice", "/system.slice/work.service", "", "41\n42", true},
		{"shared", testGroup, "42\n43", "41", false},
		{"shared subgroup", testGroup, "42", "41\n43", false},
		{"job spans services", testGroup, "", "41", false},
		{"empty", testGroup, "", "", false},
		{"bad pid", testGroup, "42", "41\nbad", false},
		{"scope", "/user.slice/job.scope", "42", "41", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			procs(t, root, tc.group, tc.top)
			procs(t, root, tc.group+"/sub", tc.child)
			s := serviceSys{
				root:  root,
				alive: func(activity.Member) bool { return true },
				cgroup: func(pid int32) string {
					if pid == 42 && strings.Contains(tc.top, "42") {
						return tc.group
					}
					return tc.group + "/sub"
				},
			}
			got := s.ownService(testJob)
			if (got != "") != tc.want || tc.want && got != tc.group {
				t.Errorf("ownService = %q, want group %q matched=%t", got, tc.group, tc.want)
			}
			s.alive = func(m activity.Member) bool { return m.Pid != 42 }
			if got := s.ownService(testJob); got != "" {
				t.Errorf("accepted recycled pid in %q", got)
			}
		})
	}
}

func TestServiceRequiresExactGroup(t *testing.T) {
	f := newFakeService(t, "100", "infinity")
	f.group = "/system.slice/build@one.service"
	if target, err := f.plan(testJob, 20, 0); err != nil || target.Unit != "" {
		t.Fatalf("same unit name elsewhere: %+v, %v", target, err)
	}
	f.group = testGroup
	f.cgroup = func(pid int32) string {
		if pid == 42 {
			return testGroup + "-other"
		}
		return testGroup
	}
	if target, err := f.plan(testJob, 20, 0); err != nil || target.Unit != "" {
		t.Fatalf("member moved during lookup: %+v, %v", target, err)
	}
	f.cgroup = func(int32) string { return testGroup }
	if err := os.Mkdir(filepath.Join(f.root, testGroup, "unknown"), 0o700); err != nil {
		t.Fatal(err)
	}
	if target, err := f.plan(testJob, 20, 0); err != nil || target.Unit != "" {
		t.Fatalf("missing subgroup procs: %+v, %v", target, err)
	}
}

func TestServiceRejectsStalePlan(t *testing.T) {
	for name, change := range map[string]func(*fakeService){
		"stranger":      func(f *fakeService) { procs(t, f.root, testGroup+"/new", "55") },
		"restart":       func(f *fakeService) { f.invocation = "second" },
		"tighter quota": func(f *fakeService) { f.quota = "5ms" },
	} {
		f := newFakeService(t, "100", "125ms")
		target, err := f.plan(testJob, 20, 10)
		if err != nil {
			t.Fatal(err)
		}
		change(f)
		if err := f.apply(testJob, target); err == nil || len(f.writes) != 0 {
			t.Errorf("%s: writes %v, err %v", name, f.writes, err)
		}
	}
}

func TestServiceChecksProperties(t *testing.T) {
	f := newFakeService(t, "100", "unknown")
	if _, err := f.plan(testJob, 20, 10); err == nil {
		t.Fatal("accepted unreadable quota")
	}
	f.quota = "125ms"
	if _, err := f.plan(testJob, 20, math.MaxInt); strconv.IntSize == 64 && err == nil {
		t.Fatal("accepted overflowing quota")
	}
	target, err := f.plan(testJob, 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	f.systemctl = func(args ...string) (string, error) {
		if args[0] == "set-property" {
			return "", nil
		}
		return f.run(args...)
	}
	if err := f.apply(testJob, target); err == nil {
		t.Fatal("reported success without applying changes")
	}
	f.weight, f.quota = "20", "100ms"
	if _, err := f.undo("boot", "boot", target); err == nil {
		t.Fatal("reported success without undoing changes")
	}
}

func TestServiceUndoOnlyOurValues(t *testing.T) {
	for _, tc := range []struct {
		name, boot, weight, quota, writes, left string
	}{
		{"weight changed", "boot", "15", "100ms", "CPUQuota=12.5%", "CPUWeight=15"},
		{"quota changed", "boot", "20", "5ms", "CPUWeight=90", "CPUQuota=0.5%"},
		{"pending only", "boot", "90", "125ms", "", ""},
		{"partially applied", "boot", "90", "100ms", "CPUQuota=12.5%", ""},
		{"after reboot", "later", "20", "100ms", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeService(t, "90", "125ms")
			target, err := f.plan(testJob, 20, 10)
			if err != nil {
				t.Fatal(err)
			}
			f.weight, f.quota = tc.weight, tc.quota
			f.alive = func(activity.Member) bool { return false }
			left, err := f.undo(tc.boot, "boot", target)
			if err != nil || strings.Join(f.writes, " ") != tc.writes || len(left) != len(strings.Fields(tc.left)) ||
				!strings.Contains(strings.Join(left, " "), tc.left) {
				t.Errorf("writes %v, left %v, err %v", f.writes, left, err)
			}
		})
	}
}

type fakeService struct {
	// Callers take turns by a file lock, which the race detector cannot see.
	mu sync.Mutex
	serviceSys
	group, invocation, weight, quota string
	writes                           []string
}

func newFakeService(t *testing.T, weight, quota string) *fakeService {
	t.Helper()
	f := &fakeService{
		group: testGroup, invocation: "first", weight: weight, quota: quota,
		serviceSys: serviceSys{
			root: t.TempDir(), cgroup: func(int32) string { return testGroup },
			alive: func(activity.Member) bool { return true },
		},
	}
	procs(t, f.root, testGroup, "41\n42\n")
	f.systemctl = f.run
	return f
}

func (f *fakeService) run(args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if args[0] == "show" && args[len(args)-1] == "build@one.service" {
		return fmt.Sprintf("LoadState=loaded\nControlGroup=%s\nInvocationID=%s\nCPUWeight=%s\nCPUQuotaPerSecUSec=%s\n",
			f.group, f.invocation, f.weight, f.quota), nil
	}
	if len(args) < 5 || !slices.Equal(args[:4], []string{"set-property", "--runtime", "--", "build@one.service"}) {
		return "", fmt.Errorf("unexpected systemctl %v", args)
	}
	for _, prop := range args[4:] {
		f.writes = append(f.writes, prop)
		key, value, _ := strings.Cut(prop, "=")
		switch key {
		case "CPUWeight":
			f.weight = value
			if value == "" {
				f.weight = "[not set]"
			}
		case "CPUQuota":
			f.quota = map[string]string{"": "infinity", "10%": "100ms", "12.5%": "125ms", "12.5001%": "125ms 1us"}[value]
			if f.quota == "" {
				return "", fmt.Errorf("unexpected quota %q", value)
			}
		default:
			return "", fmt.Errorf("unexpected property %q", prop)
		}
	}
	return "", nil
}

func TestServiceLimit(t *testing.T) {
	for _, tc := range []struct {
		weight, quota       string
		request             int
		before, set, writes string
	}{
		{"100", "125ms", 0, "CPUWeight=100 CPUQuota=12.5%", "CPUWeight=20 CPUQuota=12.5%", "CPUWeight=20"},
		{"100", "5ms", 10, "CPUWeight=100 CPUQuota=0.5%", "CPUWeight=20 CPUQuota=0.5%", "CPUWeight=20"},
		{"5", "125ms", 10, "CPUWeight=5 CPUQuota=12.5%", "CPUWeight=5 CPUQuota=10%", "CPUQuota=10%"},
		{"[not set]", "125ms 1us", 10, "CPUWeight= CPUQuota=12.5001%", "CPUWeight=20 CPUQuota=10%", "CPUWeight=20 CPUQuota=10%"},
		{"[not set]", "infinity", 10, "CPUWeight= CPUQuota=", "CPUWeight=20 CPUQuota=10%", "CPUWeight=20 CPUQuota=10%"},
		{"0", "5ms", 100, "CPUWeight=0 CPUQuota=0.5%", "CPUWeight=0 CPUQuota=0.5%", ""},
	} {
		t.Run(tc.before, func(t *testing.T) {
			f := newFakeService(t, tc.weight, tc.quota)
			target, err := f.plan(testJob, 20, tc.request)
			if err != nil || target.Unit != "build@one.service" || target.InvocationID != "first" ||
				target.Pid != 41 || target.Start != 1 || target.Before != tc.before || target.Set != tc.set || len(f.writes) != 0 {
				t.Fatalf("plan = %+v, writes %v, err %v", target, f.writes, err)
			}
			if err := f.apply(testJob, target); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(f.writes, " "); got != tc.writes {
				t.Fatalf("wrote %q, want %q", got, tc.writes)
			}
			f.invocation = "restarted"
			left, err := f.undo("boot", "boot", target)
			if err != nil || len(left) != 0 || f.weight != tc.weight || f.quota != tc.quota {
				t.Fatalf("undo: weight=%s quota=%s left=%v err=%v", f.weight, f.quota, left, err)
			}
		})
	}
}
