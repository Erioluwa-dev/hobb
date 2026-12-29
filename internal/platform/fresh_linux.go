//go:build linux

package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/host"
)

// Linux USER_HZ is 100 for /proc stat start times, as gopsutil assumes.
const clockTicks = 100

// bootSlack covers /proc start-time ticks and boot-time rounding between hook
// processes, so a fresh process is never reported as old.
const bootSlack = 50

// agentTolerance lets a session's recorded agent creation time differ a little
// from this process's reading while still rejecting a recycled pid.
const agentTolerance = 250

// Fresh reports whether any process other than the hook and its ancestors
// below the agent may have started at or after since (Unix ms). When the
// hook's chain cannot be matched to agentPid it reports true, so the caller
// takes a full snapshot rather than risk missing a launch.
func Fresh(since int64, agentPid int32, agentCreated int64) (bool, error) {
	if agentPid <= 0 {
		return true, nil
	}
	btime, err := bootTime()
	if err != nil {
		return true, err
	}
	ignore, ok, err := ignoreChain(btime, agentPid, agentCreated)
	if err != nil || !ok {
		return true, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true, err
	}
	for _, ent := range entries {
		n, err := strconv.ParseInt(ent.Name(), 10, 32)
		if err != nil || n <= 0 {
			continue
		}
		pid := int32(n)
		if ignore[pid] {
			continue
		}
		_, created, err := readProcStat(pid, btime)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return true, err
		}
		if created+bootSlack >= since {
			return true, nil
		}
	}
	return false, nil
}

// ignoreLevels is how many levels above the hook, counting the hook itself,
// can be part of the hook's own launch.
const ignoreLevels = 4

type chainEntry struct {
	pid     int32
	ppid    int32
	name    string
	created int64
}

// ignoreChain walks from this process up to, but not including, the agent.
func ignoreChain(btime int64, agentPid int32, agentCreated int64) (map[int32]bool, bool, error) {
	var chain []chainEntry
	cur := int32(os.Getpid())
	for range 64 {
		name, ppid, created, err := readProcInfo(cur, btime)
		if err != nil {
			return nil, false, err
		}
		chain = append(chain, chainEntry{pid: cur, ppid: ppid, name: name, created: created})
		if cur == agentPid {
			break
		}
		if ppid <= 0 {
			return nil, false, nil
		}
		cur = ppid
	}
	ignore, ok := ignoreIn(chain, agentPid, agentCreated)
	return ignore, ok, nil
}

// ignoreIn picks the hook and the shell or hobb ancestors that could be its
// own launch, at most ignoreLevels levels counting the hook. ok is false when
// the chain does not reach the agent with a matching creation time.
func ignoreIn(chain []chainEntry, agentPid int32, agentCreated int64) (map[int32]bool, bool) {
	ignore := map[int32]bool{}
	for i, p := range chain {
		if p.pid == agentPid {
			if agentCreated != 0 && absDiff(p.created, agentCreated) > agentTolerance {
				return nil, false
			}
			return ignore, true
		}
		if i == 0 {
			ignore[p.pid] = true
			continue
		}
		if i < ignoreLevels && ignorableAncestor(p.name) {
			ignore[p.pid] = true
		}
	}
	return nil, false
}

func ignorableAncestor(name string) bool {
	switch name {
	case "sh", "bash", "dash", "zsh", "hobb":
		return true
	}
	return false
}

func absDiff(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}

// bootTime uses the same gopsutil boot time as process snapshots, so the
// creation times here and in a snapshot agree.
func bootTime() (int64, error) {
	t, err := host.BootTime()
	if err != nil {
		return 0, err
	}
	return int64(t), nil
}

// readProcStat returns ppid and creation time (Unix ms) from /proc/pid/stat.
func readProcStat(pid int32, btime int64) (int32, int64, error) {
	_, ppid, created, err := readProcInfo(pid, btime)
	return ppid, created, err
}

// readProcInfo returns the name, ppid and creation time (Unix ms) from
// /proc/pid/stat.
func readProcInfo(pid int32, btime int64) (string, int32, int64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, err
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	o := strings.IndexByte(s, '(')
	if o < 0 || i < o || i+2 > len(s) {
		return "", 0, 0, fmt.Errorf("process %d stat is malformed", pid)
	}
	name := s[o+1 : i]
	f := strings.Fields(s[i+2:])
	if len(f) < 20 {
		return "", 0, 0, fmt.Errorf("process %d stat has %d fields", pid, len(f))
	}
	ppid, err := strconv.ParseInt(f[1], 10, 32)
	if err != nil {
		return "", 0, 0, err
	}
	start, err := strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return "", 0, 0, err
	}
	created := int64(start*1000/clockTicks) + btime*1000
	return name, int32(ppid), created, nil
}
