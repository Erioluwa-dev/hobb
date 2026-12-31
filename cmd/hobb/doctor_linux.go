//go:build linux

package main

import (
	"os"
	"strings"
)

func platformDoctorProbe(p *doctorProbe) {
	p.wsl = func() bool {
		return wslFrom(os.ReadFile, os.Getenv)
	}
	p.systemd = func() DoctorSystemd {
		return systemdFrom(os.Geteuid(), func(args ...string) (string, error) {
			return runBounded(doctorTimeout, "systemctl", args...)
		})
	}
	p.cgroup = func() DoctorCgroupV2 {
		return cgroupFrom(os.ReadFile)
	}
}

func wslFrom(read func(string) ([]byte, error), getenv func(string) string) bool {
	if getenv("WSL_DISTRO_NAME") != "" || getenv("WSL_INTEROP") != "" {
		return true
	}
	for _, path := range []string{"/proc/version", "/proc/sys/kernel/osrelease"} {
		b, err := read(path)
		if err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
			return true
		}
	}
	return false
}

func systemdFrom(euid int, run func(...string) (string, error)) DoctorSystemd {
	out := DoctorSystemd{Applicable: true, Manager: "system"}
	args := []string{"show", "--property=Version", "--no-pager"}
	if euid != 0 {
		out.Manager = "user"
		args = append([]string{"--user"}, args...)
	}
	text, err := run(args...)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Reachable = true
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Version="); ok {
			out.Version = strings.TrimSpace(v)
			break
		}
		if line != "" && out.Version == "" {
			out.Version = line
		}
	}
	return out
}

func cgroupFrom(read func(string) ([]byte, error)) DoctorCgroupV2 {
	out := DoctorCgroupV2{Applicable: true, Controllers: []string{}}
	b, err := read("/sys/fs/cgroup/cgroup.controllers")
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Mounted = true
	out.Controllers = strings.Fields(string(b))
	for _, c := range out.Controllers {
		switch c {
		case "cpu":
			out.CPU = true
		case "memory":
			out.Memory = true
		}
	}
	return out
}
