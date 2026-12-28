package platform

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

// refine corrects what /proc/<pid>/comm gets wrong and marks systemd services.
func refine(i *model.ProcInfo) {
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", i.Pid)); err == nil {
		i.Name = realName(i.Name, strings.TrimSuffix(exe, " (deleted)"))
	}
	// Orphans are reparented to init, but so is the main process of every
	// service, and only the latter carries its own pid in SYSTEMD_EXEC_PID.
	if i.PPid == 1 {
		env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", i.Pid))
		i.Supervised = err == nil && execPid(env) == i.Pid
	}
}

// realName names a process whose comm is not its program: the native Claude
// Code binary is called after its version, and node may name its main thread.
func realName(comm, exe string) string {
	switch {
	case strings.Contains(exe, "/claude/versions/"):
		return "claude"
	case strings.HasSuffix(comm, "MainThread"):
		return filepath.Base(exe)
	}
	return comm
}

func execPid(environ []byte) int32 {
	for _, kv := range bytes.Split(environ, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("SYSTEMD_EXEC_PID=")); ok {
			n, err := strconv.ParseInt(string(v), 10, 32)
			if err != nil {
				return 0
			}
			return int32(n)
		}
	}
	return 0
}

// privateBytes is anonymous memory, resident plus swapped. VMS is only
// reserved address space on Linux: a small node process reserves gigabytes.
func privateBytes(p *process.Process) uint64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.Pid))
	if err != nil {
		return 0
	}
	return parsePrivate(string(b))
}

func parsePrivate(status string) uint64 {
	var kb uint64
	for line := range strings.Lines(status) {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "RssAnon:" || f[0] == "VmSwap:") {
			n, err := strconv.ParseUint(f[1], 10, 64)
			if err == nil {
				kb += n
			}
		}
	}
	return kb * 1024
}
