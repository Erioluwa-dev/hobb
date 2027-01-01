package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

const doctorTimeout = 3 * time.Second

type DoctorGit struct {
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

type DoctorSystemd struct {
	Applicable bool   `json:"applicable"`
	Manager    string `json:"manager,omitempty"`
	Reachable  bool   `json:"reachable"`
	Version    string `json:"version,omitempty"`
	Error      string `json:"error,omitempty"`
}

type DoctorCgroupV2 struct {
	Applicable  bool     `json:"applicable"`
	Mounted     bool     `json:"mounted"`
	Controllers []string `json:"controllers"`
	CPU         bool     `json:"cpu"`
	Memory      bool     `json:"memory"`
	Error       string   `json:"error,omitempty"`
	// For a normal user, Controllers, CPU and Memory describe the user
	// manager. These two fields are set only for that case.
	RootControllers   []string `json:"root_controllers,omitempty"`
	UserManagerCgroup string   `json:"user_manager_cgroup,omitempty"`
}

// notDelegated reports a controller that the root cgroup has but the user
// manager lacks.
func (c DoctorCgroupV2) notDelegated(name string) bool {
	return c.UserManagerCgroup != "" && c.Error == "" && slices.Contains(c.RootControllers, name)
}

type DoctorPrerequisites struct {
	Linux            bool `json:"linux"`
	Git              bool `json:"git"`
	Systemd          bool `json:"systemd"`
	CgroupV2         bool `json:"cgroup_v2"`
	CPUController    bool `json:"cpu_controller"`
	MemoryController bool `json:"memory_controller"`
}

type DoctorReport struct {
	OS                string              `json:"os"`
	Arch              string              `json:"arch"`
	WSL               bool                `json:"wsl"`
	Git               DoctorGit           `json:"git"`
	Systemd           DoctorSystemd       `json:"systemd"`
	CgroupV2          DoctorCgroupV2      `json:"cgroup_v2"`
	Prerequisites     DoctorPrerequisites `json:"prerequisites"`
	PrerequisitesMet  bool                `json:"prerequisites_met"`
	EnforcementProven bool                `json:"enforcement_proven"`
	Missing           []string            `json:"missing"`
	NextStep          string              `json:"next_step"`
}

type doctorProbe struct {
	goos, goarch string
	wsl          func() bool
	git          func() DoctorGit
	systemd      func() DoctorSystemd
	cgroup       func() DoctorCgroupV2
}

func doctorCmd(args []string, stdout, stderr io.Writer) int {
	return doctorWith(args, stdout, stderr, runtimeDoctorProbe())
}

func runtimeDoctorProbe() doctorProbe {
	p := doctorProbe{
		goos:   runtime.GOOS,
		goarch: runtime.GOARCH,
		git: func() DoctorGit {
			return gitFrom(exec.LookPath, func() (string, error) {
				return runBounded(doctorTimeout, "git", "--version")
			})
		},
	}
	platformDoctorProbe(&p)
	return p
}

func gitFrom(lookPath func(string) (string, error), version func() (string, error)) DoctorGit {
	path, err := lookPath("git")
	if err != nil {
		return DoctorGit{Available: false, Error: err.Error()}
	}
	v, err := version()
	if err != nil {
		return DoctorGit{Available: false, Path: path, Error: err.Error()}
	}
	return DoctorGit{Available: true, Path: path, Version: v}
}

func runBounded(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 500 * time.Millisecond
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return "", fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return strings.TrimSpace(out.String()), nil
}

func doctorWith(args []string, stdout, stderr io.Writer, p doctorProbe) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "doctor takes only --json")
		return 2
	}
	rep := buildDoctorReport(p)
	if *asJSON {
		return writeJSON(stdout, stderr, rep)
	}
	writeDoctorText(stdout, rep)
	return 0
}

func buildDoctorReport(p doctorProbe) DoctorReport {
	rep := DoctorReport{OS: p.goos, Arch: p.goarch}
	rep.WSL = p.wsl()
	rep.Git = p.git()
	rep.Systemd = p.systemd()
	rep.CgroupV2 = p.cgroup()
	if rep.CgroupV2.Controllers == nil {
		rep.CgroupV2.Controllers = []string{}
	}
	rep.Prerequisites = DoctorPrerequisites{
		Linux:            rep.OS == "linux",
		Git:              rep.Git.Available,
		Systemd:          rep.Systemd.Applicable && rep.Systemd.Reachable,
		CgroupV2:         rep.CgroupV2.Applicable && rep.CgroupV2.Mounted,
		CPUController:    rep.CgroupV2.Applicable && rep.CgroupV2.Mounted && rep.CgroupV2.CPU,
		MemoryController: rep.CgroupV2.Applicable && rep.CgroupV2.Mounted && rep.CgroupV2.Memory,
	}
	rep.PrerequisitesMet = rep.Prerequisites.Linux && rep.Prerequisites.Git && rep.Prerequisites.Systemd &&
		rep.Prerequisites.CgroupV2 && rep.Prerequisites.CPUController && rep.Prerequisites.MemoryController
	rep.EnforcementProven = false
	rep.Missing = doctorMissing(rep)
	rep.NextStep = doctorNextStep(rep)
	return rep
}

func doctorMissing(rep DoctorReport) []string {
	missing := []string{}
	if !rep.Prerequisites.Linux {
		missing = append(missing, fmt.Sprintf("Linux with systemd and cgroup v2 (this is %s/%s; Linux resource controls are unavailable here)", rep.OS, rep.Arch))
	}
	if !rep.Prerequisites.Git {
		switch {
		case rep.Git.Path != "" && rep.Git.Error != "":
			missing = append(missing, "git (unavailable: "+rep.Git.Error+")")
		case rep.Git.Error != "":
			missing = append(missing, "git (not on PATH: "+rep.Git.Error+")")
		default:
			missing = append(missing, "git (not on PATH)")
		}
	}
	if !rep.Prerequisites.Linux {
		missing = append(missing, "systemd manager (Linux only)", "cgroup v2 cpu and memory controllers (Linux only)")
		return missing
	}
	if !rep.Prerequisites.Systemd {
		msg := "systemd manager"
		if rep.Systemd.Manager != "" {
			msg += " (" + rep.Systemd.Manager + ")"
		}
		if rep.Systemd.Error != "" {
			msg += ": " + rep.Systemd.Error
		}
		if rep.WSL {
			msg += "; WSL detected: enable systemd in /etc/wsl.conf ([boot] systemd=true) and restart WSL"
		}
		missing = append(missing, msg)
	}
	if !rep.Prerequisites.CgroupV2 {
		msg := "cgroup v2 (/sys/fs/cgroup/cgroup.controllers"
		if rep.CgroupV2.Error != "" {
			msg += ": " + rep.CgroupV2.Error
		}
		msg += ")"
		missing = append(missing, msg)
	} else {
		for _, c := range []struct {
			ok   bool
			name string
		}{{rep.Prerequisites.CPUController, "cpu"}, {rep.Prerequisites.MemoryController, "memory"}} {
			switch {
			case c.ok:
			case rep.CgroupV2.notDelegated(c.name):
				missing = append(missing, "cgroup v2 "+c.name+" controller (not delegated to the user manager)")
			case rep.CgroupV2.Error != "":
				missing = append(missing, "cgroup v2 "+c.name+" controller ("+rep.CgroupV2.Error+")")
			default:
				missing = append(missing, "cgroup v2 "+c.name+" controller")
			}
		}
	}
	return missing
}

func doctorNextStep(rep DoctorReport) string {
	const limits = "`hobb run --require-limits --mem 1G --cpus 1 -- <command>`"
	const check = "run " + limits + "; it reports exit 69 and NOT started if limits cannot be set or verified."
	const notProven = " Enforcement is not proven by this read-only check."
	if !rep.Prerequisites.Linux {
		const linuxCheck = " On a Linux host with systemd and cgroup v2, " + check + notProven
		switch rep.OS {
		case "windows":
			return "Windows supports doctor, ps, port, kill, du, ask and claim. Linux resource controls (systemd and cgroup v2) are unavailable here." + linuxCheck
		case "darwin":
			return "macOS is build-only: runtime untested and no process termination. Linux resource controls (systemd and cgroup v2) are unavailable here." + linuxCheck
		default:
			return "This platform is build-only: runtime untested and no process termination. Linux resource controls (systemd and cgroup v2) are unavailable here." + linuxCheck
		}
	}
	if !rep.PrerequisitesMet {
		if rep.Prerequisites.CgroupV2 && (rep.CgroupV2.notDelegated("cpu") || rep.CgroupV2.notDelegated("memory")) {
			return "Delegate the controllers to the user manager. Create /etc/systemd/system/user@.service.d/delegate.conf with `[Service]` and `Delegate=pids memory cpu`, run `sudo systemctl daemon-reload`, then log in again (or reboot). After that, " + check + notProven
		}
		if rep.WSL && !rep.Prerequisites.Systemd {
			return "WSL detected: set [boot] systemd=true in /etc/wsl.conf, restart WSL, and fix other missing prerequisites. Then " + check + notProven
		}
		return "Fix the missing prerequisites above, then " + check + notProven
	}
	return "Prerequisites are met." + notProven + " To check limits, " + check
}

func writeDoctorText(w io.Writer, rep DoctorReport) {
	fmt.Fprintf(w, "os: %s/%s\n", rep.OS, rep.Arch)
	fmt.Fprintf(w, "wsl: %s\n", yesNo(rep.WSL))
	if rep.Git.Available {
		detail := rep.Git.Path
		if rep.Git.Version != "" {
			detail = strings.TrimSpace(detail + ", " + rep.Git.Version)
		}
		fmt.Fprintf(w, "git: available (%s)\n", detail)
	} else if rep.Git.Path != "" && rep.Git.Error != "" {
		fmt.Fprintf(w, "git: unavailable (%s: %s)\n", rep.Git.Path, rep.Git.Error)
	} else if rep.Git.Error != "" {
		fmt.Fprintf(w, "git: missing (%s)\n", rep.Git.Error)
	} else {
		fmt.Fprintln(w, "git: missing")
	}
	if !rep.Systemd.Applicable {
		fmt.Fprintln(w, "systemd: not applicable (Linux only)")
	} else if rep.Systemd.Reachable {
		fmt.Fprintf(w, "systemd: reachable (%s manager%s)\n", rep.Systemd.Manager, versionSuffix(rep.Systemd.Version))
	} else if rep.Systemd.Error != "" {
		fmt.Fprintf(w, "systemd: unreachable (%s manager: %s)\n", rep.Systemd.Manager, rep.Systemd.Error)
	} else {
		fmt.Fprintf(w, "systemd: unreachable (%s manager)\n", rep.Systemd.Manager)
	}
	if !rep.CgroupV2.Applicable {
		fmt.Fprintln(w, "cgroup v2: not applicable (Linux only)")
	} else if !rep.CgroupV2.Mounted {
		if rep.CgroupV2.Error != "" {
			fmt.Fprintf(w, "cgroup v2: not mounted (%s)\n", rep.CgroupV2.Error)
		} else {
			fmt.Fprintln(w, "cgroup v2: not mounted")
		}
	} else {
		fmt.Fprintf(w, "cgroup v2: mounted; controllers: %s; cpu: %s; memory: %s\n",
			strings.Join(rep.CgroupV2.Controllers, " "), yesNo(rep.CgroupV2.CPU), yesNo(rep.CgroupV2.Memory))
		if rep.CgroupV2.Error != "" {
			fmt.Fprintf(w, "cgroup v2 error: %s\n", rep.CgroupV2.Error)
		}
	}
	if rep.PrerequisitesMet {
		fmt.Fprintln(w, "prerequisites: met")
	} else {
		fmt.Fprintln(w, "prerequisites: missing")
	}
	fmt.Fprintln(w, "enforcement: not proven (read-only doctor launches no job)")
	if len(rep.Missing) == 0 {
		fmt.Fprintln(w, "missing: none")
	} else {
		fmt.Fprintln(w, "missing:")
		for _, m := range rep.Missing {
			fmt.Fprintf(w, "  - %s\n", m)
		}
	}
	fmt.Fprintf(w, "next step: %s\n", rep.NextStep)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func versionSuffix(v string) string {
	if v == "" {
		return ""
	}
	return ", " + v
}
