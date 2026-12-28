package main

import (
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/shirou/gopsutil/v4/net"

	"github.com/Erioluwa-dev/hobb/internal/kill"
)

const (
	useSample = 500 * time.Millisecond
	useCPU    = useSample / 20 // 5% of one core
)

// tcpConn is one row of the machine's TCP table; Pid is 0 when its holder
// cannot be read.
type tcpConn struct {
	Pid           int32
	Local, Remote netip.AddrPort
	Status        string
}

// outOfUse returns the members, by root, of the planned groups that are shown
// to be out of use: nothing outside them is connected to their ports and they
// did next to nothing over one shared sample. What cannot be read counts as use.
func outOfUse(items []kill.Item, d endDeps) map[int32][]int32 {
	before := map[int32]time.Duration{}
	for _, it := range items {
		for _, m := range it.Group.Members {
			if used, err := d.cpu(m.Pid); err == nil {
				before[m.Pid] = used
			}
		}
	}
	d.wait(useSample)
	spent := map[int32]time.Duration{}
	for pid, was := range before {
		if used, err := d.cpu(pid); err == nil {
			spent[pid] = used - was
		}
	}
	conns, err := d.conns()
	if err != nil {
		return nil
	}
	out := map[int32][]int32{}
	for _, it := range items {
		var pids []int32
		var total time.Duration
		read := true
		for _, m := range it.Group.Members {
			used, ok := spent[m.Pid]
			read = read && ok
			total += used
			pids = append(pids, m.Pid)
		}
		if read && total < useCPU && !connectedTo(pids, it.Group.Ports, conns) {
			slices.Sort(pids)
			out[it.Group.Root] = pids
		}
	}
	return out
}

// connectedTo reports whether anything but pids holds a connection to one of
// ports, or to a port the table shows pids listening on.
func connectedTo(pids []int32, ports []uint32, conns []tcpConn) bool {
	served := map[uint32]bool{}
	for _, p := range ports {
		served[p] = true
	}
	// Both ends of a local connection are in the table, mirrored.
	ours := map[[2]netip.AddrPort]bool{}
	for _, c := range conns {
		if !slices.Contains(pids, c.Pid) {
			continue
		}
		switch c.Status {
		case "LISTEN":
			served[uint32(c.Local.Port())] = true
		case "ESTABLISHED":
			ours[ends(c.Remote, c.Local)] = true
		}
	}
	return slices.ContainsFunc(conns, func(c tcpConn) bool {
		return c.Status == "ESTABLISHED" && served[uint32(c.Local.Port())] && !ours[ends(c.Local, c.Remote)]
	})
}

// ends unmaps, so that both ends of a connection to a dual-stack socket read
// the same.
func ends(local, remote netip.AddrPort) [2]netip.AddrPort {
	unmap := func(a netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) }
	return [2]netip.AddrPort{unmap(local), unmap(remote)}
}

func tcpTable() ([]tcpConn, error) {
	rows, err := net.Connections("tcp")
	if err != nil {
		return nil, fmt.Errorf("list tcp connections: %w", err)
	}
	out := make([]tcpConn, 0, len(rows))
	for _, r := range rows {
		c := tcpConn{Pid: r.Pid, Status: r.Status}
		if c.Local, err = addrPort(r.Laddr); err != nil {
			return nil, err
		}
		if r.Status == "ESTABLISHED" {
			if c.Remote, err = addrPort(r.Raddr); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func addrPort(a net.Addr) (netip.AddrPort, error) {
	// A listener on every address is written "*".
	if a.IP == "*" {
		return netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(a.Port)), nil
	}
	ip, err := netip.ParseAddr(a.IP)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("read tcp address: %w", err)
	}
	return netip.AddrPortFrom(ip, uint16(a.Port)), nil
}
