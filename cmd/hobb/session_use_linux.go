package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// cpuUsed is the CPU time of pid and of the children it has waited for, so
// that short-lived workers count too.
func cpuUsed(pid int32) (time.Duration, error) {
	dir := fmt.Sprintf("/proc/%d/", pid)
	// The TCP table read is this network's: another's clients do not show.
	theirs, err := os.Readlink(dir + "ns/net")
	if err != nil {
		return 0, err
	}
	if ours, err := os.Readlink("/proc/self/ns/net"); err != nil || ours != theirs {
		return 0, errors.New("in another network")
	}
	b, err := os.ReadFile(dir + "stat")
	if err != nil {
		return 0, err
	}
	// The name may hold spaces and brackets; the fields follow its last one.
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(f) < 15 {
		return 0, errors.New("short stat")
	}
	var ticks uint64
	for _, v := range f[11:15] { // utime, stime, cutime, cstime
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, err
		}
		ticks += n
	}
	return time.Duration(ticks) * time.Second / 100, nil // USER_HZ
}

// programName is the kernel's short name for pid, "" when it cannot be read.
func programName(pid int32) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(string(b), "\n")
}
