package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func fullDoctorProbe() doctorProbe {
	return doctorProbe{
		goos:   "linux",
		goarch: "amd64",
		wsl:    func() bool { return false },
		git: func() DoctorGit {
			return DoctorGit{Available: true, Path: "/usr/bin/git", Version: "git version 2.47.1"}
		},
		systemd: func() DoctorSystemd {
			return DoctorSystemd{Applicable: true, Manager: "system", Reachable: true, Version: "255.4-1"}
		},
		cgroup: func() DoctorCgroupV2 {
			return DoctorCgroupV2{
				Applicable: true, Mounted: true,
				Controllers: []string{"cpu", "memory", "pids"},
				CPU:         true, Memory: true,
			}
		},
	}
}

func TestDoctorJSONReport(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := doctorWith([]string{"--json"}, &stdout, &stderr, fullDoctorProbe())
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr %q", stderr.String())
	}
	var got DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("json: %v; output %q", err, stdout.String())
	}
	if got.OS != "linux" || got.Arch != "amd64" || got.WSL {
		t.Errorf("os/arch/wsl = %q/%q/%v", got.OS, got.Arch, got.WSL)
	}
	if !got.Git.Available || got.Git.Path != "/usr/bin/git" || got.Git.Version != "git version 2.47.1" {
		t.Errorf("git = %+v", got.Git)
	}
	if !got.Systemd.Applicable || got.Systemd.Manager != "system" || !got.Systemd.Reachable || got.Systemd.Version != "255.4-1" {
		t.Errorf("systemd = %+v", got.Systemd)
	}
	if !got.CgroupV2.Applicable || !got.CgroupV2.Mounted || !got.CgroupV2.CPU || !got.CgroupV2.Memory {
		t.Errorf("cgroup_v2 = %+v", got.CgroupV2)
	}
	if len(got.CgroupV2.Controllers) != 3 || got.CgroupV2.Controllers[0] != "cpu" || got.CgroupV2.Controllers[1] != "memory" {
		t.Errorf("controllers = %v", got.CgroupV2.Controllers)
	}
	if !got.Prerequisites.Linux || !got.Prerequisites.Git || !got.Prerequisites.Systemd ||
		!got.Prerequisites.CgroupV2 || !got.Prerequisites.CPUController || !got.Prerequisites.MemoryController {
		t.Errorf("prerequisites = %+v", got.Prerequisites)
	}
	if !got.PrerequisitesMet {
		t.Error("prerequisites_met is false")
	}
	if got.EnforcementProven {
		t.Error("read-only doctor claimed enforcement proven")
	}
	if len(got.Missing) != 0 {
		t.Errorf("missing = %v", got.Missing)
	}
	for _, want := range []string{"--require-limits", "exit 69", "not proven"} {
		if !strings.Contains(got.NextStep, want) {
			t.Errorf("next_step %q lacks %q", got.NextStep, want)
		}
	}
}

func TestDoctorMissingCapabilitiesStillExitZero(t *testing.T) {
	p := doctorProbe{
		goos:   "linux",
		goarch: "amd64",
		wsl:    func() bool { return true },
		git:    func() DoctorGit { return DoctorGit{Available: false, Error: "not in PATH"} },
		systemd: func() DoctorSystemd {
			return DoctorSystemd{Applicable: true, Manager: "user", Reachable: false, Error: "Failed to connect to bus"}
		},
		cgroup: func() DoctorCgroupV2 {
			return DoctorCgroupV2{
				Applicable: true, Mounted: true,
				Controllers: []string{"cpu", "pids"},
				CPU:         true, Memory: false,
			}
		},
	}
	var stdout, stderr bytes.Buffer
	code := doctorWith([]string{"--json"}, &stdout, &stderr, p)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	var got DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("json: %v", err)
	}
	if got.PrerequisitesMet {
		t.Error("prerequisites_met is true with missing capabilities")
	}
	if got.EnforcementProven {
		t.Error("enforcement proven despite missing capabilities")
	}
	if !got.WSL || got.Systemd.Manager != "user" || got.Systemd.Reachable || got.CgroupV2.Memory {
		t.Errorf("report = %+v", got)
	}
	joined := strings.Join(got.Missing, "; ")
	for _, want := range []string{"git", "systemd", "memory"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q lacks %q", joined, want)
		}
	}
	for _, want := range []string{"--require-limits", "exit 69", "not proven"} {
		if !strings.Contains(got.NextStep, want) {
			t.Errorf("next_step %q lacks %q", got.NextStep, want)
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := doctorWith(nil, &stdout, &stderr, p); code != 0 {
		t.Fatalf("text exit %d", code)
	}
	text := stdout.String()
	for _, want := range []string{"os: linux/amd64", "wsl: yes", "git: missing", "systemd: unreachable", "memory: no", "prerequisites: missing", "enforcement: not proven", "missing:", "--require-limits"} {
		if !strings.Contains(text, want) {
			t.Errorf("text %q lacks %q", text, want)
		}
	}
}

func TestDoctorGitFrom(t *testing.T) {
	found := func(string) (string, error) { return "/usr/bin/git", nil }
	for name, c := range map[string]struct {
		lookPath func(string) (string, error)
		version  func() (string, error)
		want     DoctorGit
	}{
		"available": {
			lookPath: found,
			version:  func() (string, error) { return "git version 2.47.1", nil },
			want:     DoctorGit{Available: true, Path: "/usr/bin/git", Version: "git version 2.47.1"},
		},
		"not on path": {
			lookPath: func(string) (string, error) { return "", errors.New("executable file not found") },
			version:  func() (string, error) { return "", errors.New("must not run") },
			want:     DoctorGit{Available: false, Error: "executable file not found"},
		},
		"version fails": {
			lookPath: found,
			version:  func() (string, error) { return "", errors.New("exit status 128") },
			want:     DoctorGit{Available: false, Path: "/usr/bin/git", Error: "exit status 128"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := gitFrom(c.lookPath, c.version); got != c.want {
				t.Errorf("git = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestDoctorWindowsReportsLinuxControlsUnavailable(t *testing.T) {
	p := doctorProbe{
		goos:   "windows",
		goarch: "amd64",
		wsl:    func() bool { return false },
		git:    func() DoctorGit { return DoctorGit{Available: true, Path: `C:\Git\cmd\git.exe`} },
		systemd: func() DoctorSystemd {
			return DoctorSystemd{Applicable: false}
		},
		cgroup: func() DoctorCgroupV2 {
			return DoctorCgroupV2{Applicable: false, Controllers: []string{}}
		},
	}
	var stdout, stderr bytes.Buffer
	code := doctorWith([]string{"--json"}, &stdout, &stderr, p)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	var got DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("json: %v", err)
	}
	if got.OS != "windows" || got.Systemd.Applicable || got.CgroupV2.Applicable || got.Prerequisites.Linux {
		t.Errorf("report = %+v", got)
	}
	if got.PrerequisitesMet || got.EnforcementProven {
		t.Errorf("windows claimed prerequisites or enforcement: %+v", got)
	}
	joined := strings.Join(got.Missing, "; ")
	if !strings.Contains(joined, "Linux") || strings.Contains(joined, "git") {
		t.Errorf("missing = %q", joined)
	}
	if strings.Contains(joined, "observation-only") {
		t.Errorf("missing falsely calls the platform observation-only: %q", joined)
	}
	for _, want := range []string{"Windows supports", "kill", "Linux resource", "--require-limits", "exit 69", "NOT started"} {
		if !strings.Contains(got.NextStep, want) {
			t.Errorf("next_step %q lacks %q", got.NextStep, want)
		}
	}
	for _, unwanted := range []string{"observation-only", "To prove enforcement with", "build-only", "no process termination"} {
		if strings.Contains(got.NextStep, unwanted) {
			t.Errorf("next_step %q contains %q", got.NextStep, unwanted)
		}
	}
}

func TestDoctorDarwinReportsBuildOnlyAndNoTermination(t *testing.T) {
	p := doctorProbe{
		goos:   "darwin",
		goarch: "arm64",
		wsl:    func() bool { return false },
		git:    func() DoctorGit { return DoctorGit{Available: true, Path: "/usr/bin/git"} },
		systemd: func() DoctorSystemd {
			return DoctorSystemd{Applicable: false}
		},
		cgroup: func() DoctorCgroupV2 {
			return DoctorCgroupV2{Applicable: false, Controllers: []string{}}
		},
	}
	got := buildDoctorReport(p)
	for _, want := range []string{"build-only", "runtime untested", "no process termination", "Linux resource", "--require-limits", "exit 69", "NOT started"} {
		if !strings.Contains(got.NextStep, want) {
			t.Errorf("next_step %q lacks %q", got.NextStep, want)
		}
	}
	for _, unwanted := range []string{"still work", "kill", "Windows supports"} {
		if strings.Contains(got.NextStep, unwanted) {
			t.Errorf("next_step %q contains %q", got.NextStep, unwanted)
		}
	}
}

func TestDoctorNextStepDoesNotOverpromise(t *testing.T) {
	for name, p := range map[string]doctorProbe{
		"met": fullDoctorProbe(),
		"missing": func() doctorProbe {
			p := fullDoctorProbe()
			p.systemd = func() DoctorSystemd { return DoctorSystemd{Applicable: true, Manager: "system", Reachable: false} }
			return p
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			next := buildDoctorReport(p).NextStep
			for _, want := range []string{"--require-limits", "exit 69", "NOT started", "not proven"} {
				if !strings.Contains(next, want) {
					t.Errorf("next_step %q lacks %q", next, want)
				}
			}
			if strings.Contains(next, "To prove enforcement with") || strings.Contains(next, "prove enforcement with") {
				t.Errorf("next_step %q overpromises proof", next)
			}
		})
	}
}

func TestDoctorUsage(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nope"}} {
		var stdout, stderr bytes.Buffer
		if code := doctorWith(args, &stdout, &stderr, fullDoctorProbe()); code != 2 {
			t.Errorf("%q: exit %d", args, code)
		}
		if stderr.Len() == 0 {
			t.Errorf("%q: no stderr", args)
		}
	}
}
