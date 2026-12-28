// Package platform is the OS seam: it reads processes and listening ports
// through gopsutil and exposes them as model data.
package platform

import (
	"fmt"
	"os"
	"slices"

	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

// Snapshot is a point-in-time process table. Details are read lazily because
// cwd, command line and memory cost a syscall each and only dev processes and
// their wrappers need them.
type Snapshot struct {
	procs   map[int32]*process.Process
	infos   []model.ProcInfo
	ports   map[int32][]uint32
	details map[int32]model.Detail
	// PortErr is kept rather than returned: a process list without ports is
	// still worth showing.
	PortErr error
}

func Take() (*Snapshot, error) {
	procs, err := process.Processes()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	s := &Snapshot{
		procs:   make(map[int32]*process.Process, len(procs)),
		infos:   make([]model.ProcInfo, 0, len(procs)),
		details: map[int32]model.Detail{},
	}
	for _, p := range procs {
		s.procs[p.Pid] = p
		s.infos = append(s.infos, info(p))
	}
	s.ports, s.PortErr = listeningPorts()
	return s, nil
}

// List reads the process table without ports or details, for the re-read
// after a kill.
func List() ([]model.ProcInfo, error) {
	procs, err := process.Processes()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	out := make([]model.ProcInfo, 0, len(procs))
	for _, p := range procs {
		out = append(out, info(p))
	}
	return out, nil
}

func info(p *process.Process) model.ProcInfo {
	i := model.ProcInfo{Pid: p.Pid}
	// Errors here mean a protected or already-exited process; a zero value is
	// the honest representation and the chain walk tolerates it.
	i.Name, _ = p.Name()
	i.PPid, _ = p.Ppid()
	i.Created, _ = p.CreateTime()
	refine(&i)
	return i
}

func (s *Snapshot) Processes() []model.ProcInfo { return s.infos }

func (s *Snapshot) Ports() map[int32][]uint32 { return s.ports }

func (s *Snapshot) Self() int32 { return int32(os.Getpid()) }

func (s *Snapshot) Detail(pid int32) model.Detail {
	if d, ok := s.details[pid]; ok {
		return d
	}
	var d model.Detail
	p, ok := s.procs[pid]
	if !ok {
		return d
	}
	// An unreadable command line or memory figure (protected or exited
	// process) leaves the zero value; attribution falls back to cwd.
	d.Cmdline, _ = p.Cmdline()
	d.PrivateBytes = privateBytes(p)
	cwd, err := p.Cwd()
	d.Cwd = cwd
	if err != nil {
		d.CwdErr = err.Error()
	}
	s.details[pid] = d
	return d
}

func listeningPorts() (map[int32][]uint32, error) {
	out := map[int32][]uint32{}
	conns, err := net.Connections("tcp")
	if err != nil {
		return out, fmt.Errorf("list tcp connections: %w", err)
	}
	for _, c := range conns {
		// tcp4 and tcp6 listeners on the same port show up as two rows.
		if c.Status == "LISTEN" && !slices.Contains(out[c.Pid], c.Laddr.Port) {
			out[c.Pid] = append(out[c.Pid], c.Laddr.Port)
		}
	}
	return out, nil
}
