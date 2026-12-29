package health

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// bufReader reuses one buffer for the small proc files read each round.
type bufReader struct {
	buf []byte
}

func (r *bufReader) read(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	b := r.buf[:0]
	for {
		if len(b) == cap(b) {
			n := cap(b) * 2
			if n < 4096 {
				n = 4096
			}
			nb := make([]byte, len(b), n)
			copy(nb, b)
			b = nb
		}
		n, err := unix.Read(fd, b[len(b):cap(b)])
		if n > 0 {
			b = b[:len(b)+n]
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			r.buf = b[:0]
			return nil, &fs.PathError{Op: "read", Path: path, Err: err}
		}
		if n == 0 {
			r.buf = b[:0]
			return b, nil
		}
	}
}

// Read takes every vital sign. Failed sensors are named so their old alerts
// can wait until the reader can look again.
func Read(t *Tracker, warn func(string)) Result {
	return read(t, warn, nil)
}

// unitReuse is how long a watch loop trusts the last failed-units answer.
// A 15 s watch asks every round; a faster one asks at most every 10 s, so a
// service that fails and recovers in between can still show.
const unitReuse = 10 * time.Second

// UnitCache keeps the failed-units answer for one watch loop, so systemctl
// runs at most every 10 seconds rather than every round of a faster loop.
type UnitCache struct {
	now func() time.Time
	at  time.Time
	out []byte
	err error
}

func NewUnitCache() *UnitCache {
	return &UnitCache{now: time.Now}
}

// ReadCached is Read for a watch loop: failed units are asked of systemd at
// most once every 10 seconds.
func ReadCached(t *Tracker, warn func(string), units *UnitCache) Result {
	if units == nil {
		return Read(t, warn)
	}
	return read(t, warn, units)
}

func read(t *Tracker, warn func(string), units *UnitCache) Result {
	out := Result{Sources: map[string]bool{}}
	br := &bufReader{}
	space(&out, warn, br)
	memory(&out, warn, br)
	pressure(&out, warn, br)
	oom(t, &out, warn, br)
	if units == nil {
		failedUnits(&out, warn)
	} else {
		units.failed(&out, warn)
	}
	return out
}

func space(out *Result, warn func(string), br *bufReader) {
	b, err := br.read("/proc/self/mounts")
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

var (
	memTotal  = []byte("MemTotal:")
	memAvail  = []byte("MemAvailable:")
	oomKills  = []byte("oom_kill")
	bootTicks = []byte("btime")
)

// lineValue reads the first number on the line that starts with key.
func lineValue(b, key []byte) (uint64, bool) {
	for len(b) > 0 {
		line := b
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			b = nil
		}
		if !bytes.HasPrefix(line, key) {
			continue
		}
		rest := line[len(key):]
		if len(rest) > 0 && rest[0] > ' ' {
			continue
		}
		for len(rest) > 0 && rest[0] <= ' ' {
			rest = rest[1:]
		}
		end := 0
		for end < len(rest) && rest[end] > ' ' {
			end++
		}
		if end == 0 {
			return 0, false
		}
		var n uint64
		for _, c := range rest[:end] {
			if c < '0' || c > '9' {
				return 0, false
			}
			n = n*10 + uint64(c-'0')
		}
		return n, true
	}
	return 0, false
}

func memory(out *Result, warn func(string), br *bufReader) {
	b, err := br.read("/proc/meminfo")
	totalKB, ok := lineValue(b, memTotal)
	availKB, _ := lineValue(b, memAvail)
	if err != nil || !ok || totalKB == 0 {
		warn(fmt.Sprintf("memory unreadable: %v", err))
		out.Sources["memory"] = false
		return
	}
	out.Sources["memory"] = true
	total, avail := float64(totalKB), float64(availKB)
	pct := (1 - avail/total) * 100
	out.Readings = append(out.Readings, reading("memory", pct, memRule, fmt.Sprintf("memory is %.0f%% used, %.1f GB available", pct, avail/(1<<20))))
}

// NoPressure is the warning for a kernel built or started without it. Nothing
// is wrong then, and nothing can be done about it while it runs.
const NoPressure = "this kernel does not report how long work waits (/proc/pressure is missing)"

func pressure(out *Result, warn func(string), br *bufReader) {
	for _, s := range []struct {
		name, line, window string
		rule               Rule
		text               string
	}{
		{"memory", "full", "avg60=", memPSI, "all work stood still waiting for memory %.0f%% of the last minute"},
		{"io", "full", "avg60=", ioPSI, "all work stood still waiting for disk %.0f%% of the last minute"},
		{"cpu", "some", "avg300=", cpuPSI, "some work waited for CPU %.0f%% of the last 5 minutes"},
	} {
		b, err := br.read("/proc/pressure/" + s.name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				warn(NoPressure)
			} else {
				warn(err.Error())
			}
			out.Sources["pressure:"+s.name] = false
			continue
		}
		text := string(b)
		v, ok := psi(text, s.line, s.window)
		if !ok {
			warn("cannot parse /proc/pressure/" + s.name)
			out.Sources["pressure:"+s.name] = false
			continue
		}
		if waited, ok := psi(text, "some", "avg60="); ok && s.name == "cpu" {
			out.CPUWait = &waited
		}
		out.Sources["pressure:"+s.name] = true
		out.Readings = append(out.Readings, reading("pressure:"+s.name, v, s.rule, fmt.Sprintf(s.text, v)))
	}
}

// Pressure is the share of time work waited for a resource (cpu, memory, io).
// line is some or full, window is avg10, avg60 or avg300.
func Pressure(resource, line, window string) (float64, error) {
	b, err := (&bufReader{}).read("/proc/pressure/" + resource)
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
	b, err := (&bufReader{}).read("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	t, _ := lineValue(b, memTotal)
	a, _ := lineValue(b, memAvail)
	return t << 10, a << 10, nil
}

// Load is the average number of tasks that ran or wanted to in the last minute.
func Load() (float64, error) {
	b, err := (&bufReader{}).read("/proc/loadavg")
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
func oom(t *Tracker, out *Result, warn func(string), br *bufReader) {
	vm, err := br.read("/proc/vmstat")
	n, _ := lineValue(vm, oomKills)
	stat, err2 := br.read("/proc/stat")
	boot64, _ := lineValue(stat, bootTicks)
	if err != nil || err2 != nil {
		warn("out-of-memory counter unreadable")
		out.Sources["oom:*"] = false
		return
	}
	out.Sources["oom:*"] = true
	boot := int64(boot64)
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

var systemctlFailed = func() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "systemctl", "--failed", "--no-legend", "--plain", "--no-pager").Output()
}

func failedUnits(out *Result, warn func(string)) {
	b, err := systemctlFailed()
	addFailedUnits(out, b, err, warn)
}

func (c *UnitCache) failed(out *Result, warn func(string)) {
	now := c.now()
	if c.at.IsZero() || now.Sub(c.at) >= unitReuse || now.Before(c.at) {
		c.at = now
		c.out, c.err = systemctlFailed()
	}
	addFailedUnits(out, c.out, c.err, warn)
}

func addFailedUnits(out *Result, b []byte, err error, warn func(string)) {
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
