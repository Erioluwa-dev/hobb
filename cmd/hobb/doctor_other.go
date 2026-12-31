//go:build !linux

package main

func platformDoctorProbe(p *doctorProbe) {
	p.wsl = func() bool { return false }
	p.systemd = func() DoctorSystemd { return DoctorSystemd{Applicable: false} }
	p.cgroup = func() DoctorCgroupV2 { return DoctorCgroupV2{Applicable: false, Controllers: []string{}} }
}
