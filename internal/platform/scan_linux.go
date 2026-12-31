package platform

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

// scan reads the process table with one stat read per process. gopsutil reads
// the boot time again, after probing for virtualization, for every process.
func scan() ([]*process.Process, []model.ProcInfo, error) {
	pids, err := process.Pids()
	if err != nil {
		return nil, nil, err
	}
	// Read on every scan, not cached: it moves when the clock is stepped, and
	// creation times must agree with other hobb processes.
	btime, btimeErr := bootTime()
	// gopsutil honours HOST_PROC, so leave a relocated /proc to it.
	direct := btimeErr == nil && os.Getenv("HOST_PROC") == ""

	procs := make([]*process.Process, 0, len(pids))
	infos := make([]model.ProcInfo, 0, len(pids))
	for _, pid := range pids {
		p := &process.Process{Pid: pid}
		if direct {
			name, ppid, created, err := readProcInfo(pid, btime)
			if gone(err) {
				continue
			}
			if err == nil {
				i := scannedInfo(p, name, ppid, created)
				procs, infos = append(procs, p), append(infos, i)
				continue
			}
		}
		if p, err = process.NewProcess(pid); err == nil {
			procs, infos = append(procs, p), append(infos, info(p))
		}
	}
	return procs, infos, nil
}

func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// Parents reads only the caller and its parent chain. On an incomplete
// walk the caller can fall back to List, including its gopsutil fallback.
func Parents(pid int32) ([]model.ProcInfo, error) {
	if pid <= 0 || os.Getenv("HOST_PROC") != "" {
		return nil, fs.ErrInvalid
	}
	boot, err := bootTime()
	if err != nil {
		return nil, err
	}
	var chain []model.ProcInfo
	for pid > 0 {
		if len(chain) >= 64 {
			return nil, fs.ErrInvalid
		}
		name, parent, created, err := readProcInfo(pid, boot)
		if err != nil {
			return nil, err
		}
		chain = append(chain, scannedInfo(&process.Process{Pid: pid}, name, parent, created))
		pid = parent
	}
	return chain, nil
}

func scannedInfo(p *process.Process, name string, parent int32, created int64) model.ProcInfo {
	i := model.ProcInfo{Pid: p.Pid, Name: name, PPid: parent, Created: created}
	// The kernel cuts comm at 15 bytes. gopsutil recovers the rest.
	if len(name) >= 15 {
		i.Name, _ = p.Name()
	}
	refine(&i)
	return i
}
