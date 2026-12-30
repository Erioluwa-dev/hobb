//go:build !linux

package platform

import (
	"github.com/shirou/gopsutil/v4/process"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

func refine(*model.ProcInfo) {}

// On Windows VMS is the private commit charge. Idle processes get their
// working set trimmed to ~0, so RSS under-reports badly.
func privateBytes(p *process.Process) uint64 {
	m, err := p.MemoryInfo()
	if err != nil {
		return 0
	}
	return m.VMS
}

func scan() ([]*process.Process, []model.ProcInfo, error) {
	procs, err := process.Processes()
	if err != nil {
		return nil, nil, err
	}
	infos := make([]model.ProcInfo, 0, len(procs))
	for _, p := range procs {
		infos = append(infos, info(p))
	}
	return procs, infos, nil
}
