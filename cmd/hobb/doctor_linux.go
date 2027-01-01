//go:build linux

package main

import (
	"fmt"
	"os"
	"path"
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
		return cgroupFrom(os.Geteuid(), func(args ...string) (string, error) {
			return runBounded(doctorTimeout, "systemctl", args...)
		}, os.ReadFile)
	}
}

// userManagerCgroup asks systemctl for the user manager's cgroup. It falls back
// to the usual path when the answer is missing or not an absolute clean path.
func userManagerCgroup(euid int, run func(...string) (string, error)) string {
	fallback := fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service", euid, euid)
	if run == nil {
		return fallback
	}
	text, err := run("--user", "show", "--property=Version", "--property=ControlGroup", "--no-pager")
	if err != nil {
		return fallback
	}
	for line := range strings.Lines(text) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ControlGroup="); ok {
			if strings.HasPrefix(v, "/") && v != "/" && path.Clean(v) == v {
				return v
			}
			return fallback
		}
	}
	return fallback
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

const cgroupRoot = "/sys/fs/cgroup"

// cgroupFrom reads the root controllers. A normal user's jobs live under the
// user manager, so for them the controllers come from its cgroup instead.
func cgroupFrom(euid int, run func(...string) (string, error), read func(string) ([]byte, error)) DoctorCgroupV2 {
	out := DoctorCgroupV2{Applicable: true, Controllers: []string{}}
	b, err := read(cgroupRoot + "/cgroup.controllers")
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Mounted = true
	out.Controllers = strings.Fields(string(b))
	if euid != 0 {
		out.RootControllers = out.Controllers
		out.UserManagerCgroup = userManagerCgroup(euid, run)
		file := cgroupRoot + out.UserManagerCgroup + "/cgroup.controllers"
		ub, err := read(file)
		if err != nil {
			out.Controllers = []string{}
			out.Error = fmt.Sprintf("cannot read user manager controllers: %s: %v", file, err)
			return out
		}
		out.Controllers = strings.Fields(string(ub))
	}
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
