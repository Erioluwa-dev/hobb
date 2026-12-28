package health

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Read takes every vital sign. Failed sensors are named so their old alerts
// can wait until the reader can look again.
func Read(t *Tracker, warn func(string)) Result {
	out := Result{Sources: map[string]bool{}}
	space(&out, warn)
	memory(&out, warn)
	pressure(&out, warn)
	oom(t, &out, warn)
	failedUnits(&out, warn)
	return out
}

func space(out *Result, warn func(string)) {
	b, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		warn(err.Error())
		out.Sources["disk:*"] = false
		out.Sources["inodes:*"] = false
		return
	}
	disks(out, string(b), syscall.Statfs, warn)
}

// disks reads each device once, whatever number of places it is mounted at:
// one full disk is one alert, under the first mount that can be read.
func disks(out *Result, mounts string, statfs func(string, *syscall.Statfs_t) error, warn func(string)) {
	out.Sources["disk:*"] = true
	out.Sources["inodes:*"] = true
	seen := map[string]bool{}
	for line := range strings.Lines(mounts) {
		f := strings.Fields(line)
		if len(f) < 4 || !strings.HasPrefix(f[0], "/dev/") || strings.HasPrefix(f[0], "/dev/loop") {
			continue
		}
		mount := strings.ReplaceAll(f[1], `\040`, " ")
		if seen[f[0]] {
			// Read, and without a reading of its own: an old alert here is over.
			out.Sources["disk:"+mount] = true
			out.Sources["inodes:"+mount] = true
			continue
		}
		out.Sources["disk:"+mount] = false
		out.Sources["inodes:"+mount] = false
		var st syscall.Statfs_t
		if err := statfs(mount, &st); err != nil {
			warn(fmt.Sprintf("disk %s: %v", mount, err))
			continue
		}
		seen[f[0]] = true
		out.Sources["disk:"+mount] = true
		out.Sources["inodes:"+mount] = true
		bs := float64(st.Bsize)
		used, free := float64(st.Blocks-st.Bfree), float64(st.Bavail)
		out.Disks = append(out.Disks, Disk{mount, uint64((used + free) * bs), uint64(free * bs)})
		if used+free > 0 {
			pct := used / (used + free) * 100
			out.Readings = append(out.Readings, reading("disk:"+mount, pct, spaceRule,
				fmt.Sprintf("disk %s is %.0f%% full, %.1f GB free", mount, pct, free*bs/(1<<30))))
		}
		if st.Files > 0 {
			pct := float64(st.Files-st.Ffree) / float64(st.Files) * 100
			out.Readings = append(out.Readings, reading("inodes:"+mount, pct, spaceRule, fmt.Sprintf("disk %s has used %.0f%% of its inodes", mount, pct)))
		}
	}
}

func memory(out *Result, warn func(string)) {
	kb, err := keyed("/proc/meminfo")
	if err != nil || kb["MemTotal:"] == 0 {
		warn(fmt.Sprintf("memory unreadable: %v", err))
		out.Sources["memory"] = false
		return
	}
	out.Sources["memory"] = true
	total, avail := float64(kb["MemTotal:"]), float64(kb["MemAvailable:"])
	pct := (1 - avail/total) * 100
	out.Readings = append(out.Readings, reading("memory", pct, memRule, fmt.Sprintf("memory is %.0f%% used, %.1f GB available", pct, avail/(1<<20))))
}

func pressure(out *Result, warn func(string)) {
	for _, s := range []struct {
		name, line, window string
		rule               Rule
		text               string
	}{
		{"memory", "full", "avg60=", memPSI, "all work stood still waiting for memory %.0f%% of the last minute"},
		{"io", "full", "avg60=", ioPSI, "all work stood still waiting for disk %.0f%% of the last minute"},
		{"cpu", "some", "avg300=", cpuPSI, "some work waited for CPU %.0f%% of the last 5 minutes"},
	} {
		b, err := os.ReadFile("/proc/pressure/" + s.name)
		if err != nil {
			warn(err.Error())
			out.Sources["pressure:"+s.name] = false
			continue
		}
		v, ok := psi(string(b), s.line, s.window)
		if !ok {
			warn("cannot parse /proc/pressure/" + s.name)
			out.Sources["pressure:"+s.name] = false
			continue
		}
		if waited, ok := psi(string(b), "some", "avg60="); ok && s.name == "cpu" {
			out.CPUWait = &waited
		}
		out.Sources["pressure:"+s.name] = true
		out.Readings = append(out.Readings, reading("pressure:"+s.name, v, s.rule, fmt.Sprintf(s.text, v)))
	}
}

// Pressure is the share of time work waited for a resource (cpu, memory, io).
// line is some or full, window is avg10, avg60 or avg300.
func Pressure(resource, line, window string) (float64, error) {
	b, err := os.ReadFile("/proc/pressure/" + resource)
	if err != nil {
		return 0, err
	}
	v, ok := psi(string(b), line, window+"=")
	if !ok {
		return 0, fmt.Errorf("cannot parse /proc/pressure/%s", resource)
	}
	return v, nil
}

// Memory returns total and available memory in bytes.
func Memory() (total, available uint64, err error) {
	kb, err := keyed("/proc/meminfo")
	return kb["MemTotal:"] << 10, kb["MemAvailable:"] << 10, err
}

// Load is the average number of tasks that ran or wanted to in the last minute.
func Load() (float64, error) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(string(b), " ")
	return strconv.ParseFloat(first, 64)
}

func psi(text, line, window string) (float64, bool) {
	for l := range strings.Lines(text) {
		f := strings.Fields(l)
		if len(f) == 0 || f[0] != line {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, window); ok {
				n, err := strconv.ParseFloat(v, 64)
				return n, err == nil
			}
		}
	}
	return 0, false
}

// oom reports kills since the last look. The first look only sets the mark.
func oom(t *Tracker, out *Result, warn func(string)) {
	vm, err := keyed("/proc/vmstat")
	stat, err2 := keyed("/proc/stat")
	if err != nil || err2 != nil {
		warn("out-of-memory counter unreadable")
		out.Sources["oom:*"] = false
		return
	}
	out.Sources["oom:*"] = true
	n, boot := vm["oom_kill"], int64(stat["btime"])
	out.Kills = n
	last, first := t.OOM, t.Boot == 0
	if t.Boot != boot {
		last = 0 // the counter restarts with the machine
	}
	t.OOM, t.Boot = n, boot
	if first || n <= last {
		return
	}
	out.Readings = append(out.Readings, reading(fmt.Sprintf("oom:%d", n), float64(n-last), eventRule,
		fmt.Sprintf("the kernel killed %d process(es) because memory ran out", n-last)))
}

// oneOff matches the names systemd-run makes up. Agents run tests that way, and
// a failing test is not a failing service.
var oneOff = regexp.MustCompile(`^run-(u\d+|r[0-9a-f]+|p\d+-i\d+)\.(service|scope)$`)

func failedUnits(out *Result, warn func(string)) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "systemctl", "--failed", "--no-legend", "--plain", "--no-pager").Output()
	if err != nil {
		warn(fmt.Sprintf("systemctl: %v", err))
		out.Sources["unit:*"] = false
		return
	}
	out.Sources["unit:*"] = true
	for line := range bytes.Lines(b) {
		if f := strings.Fields(string(line)); len(f) > 0 && !oneOff.MatchString(f[0]) {
			out.Readings = append(out.Readings, reading("unit:"+f[0], 1, eventRule, "service "+f[0]+" has failed"))
		}
	}
}

func keyed(path string) (map[string]uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]uint64{}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) >= 2 {
			if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				out[f[0]] = n
			}
		}
	}
	return out, nil
}
