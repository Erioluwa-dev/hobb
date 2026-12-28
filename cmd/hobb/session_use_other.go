//go:build !linux

package main

import (
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

func cpuUsed(pid int32) (time.Duration, error) {
	p, err := process.NewProcess(pid)
	if err != nil {
		return 0, err
	}
	t, err := p.Times()
	if err != nil {
		return 0, err
	}
	return time.Duration((t.User + t.System) * float64(time.Second)), nil
}

// programName only matters for memory kills, which only Linux reports.
func programName(int32) string { return "" }
