package main

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDoctorWSLDetection(t *testing.T) {
	noEnv := func(string) string { return "" }
	for name, c := range map[string]struct {
		version   string
		release   string
		env       string
		wantWSL   bool
		readError bool
	}{
		"proc version microsoft": {version: "Linux version 5.15 Microsoft WSL2", wantWSL: true},
		"osrelease microsoft":    {release: "6.6.87.2-microsoft-standard-WSL2", wantWSL: true},
		"distro env":             {version: "Linux generic", release: "generic", env: "Ubuntu", wantWSL: true},
		"plain linux":            {version: "Linux version 6.8 generic", release: "6.8.0-generic", wantWSL: false},
		"unreadable":             {readError: true, wantWSL: false},
	} {
		t.Run(name, func(t *testing.T) {
			read := func(path string) ([]byte, error) {
				if c.readError {
					return nil, fs.ErrNotExist
				}
				if strings.Contains(path, "osrelease") {
					return []byte(c.release + "\n"), nil
				}
				return []byte(c.version + "\n"), nil
			}
			env := noEnv
			if c.env != "" {
				env = func(k string) string {
					if k == "WSL_DISTRO_NAME" {
						return c.env
					}
					return ""
				}
			}
			if got := wslFrom(read, env); got != c.wantWSL {
				t.Errorf("wsl = %v, want %v", got, c.wantWSL)
			}
		})
	}
}

func TestDoctorSystemdRootVsUser(t *testing.T) {
	for name, c := range map[string]struct {
		uid     int
		out     string
		err     error
		manager string
		prefix  []string
		ok      bool
		says    string
	}{
		"root uses system manager": {uid: 0, out: "Version=255.4-1\n", manager: "system", prefix: []string{"show", "--property=Version", "--no-pager"}, ok: true},
		"user uses user manager":   {uid: 1000, out: "Version=255.4-1\n", manager: "user", prefix: []string{"--user", "show", "--property=Version", "--no-pager"}, ok: true},
		"unreachable":              {uid: 1000, err: errors.New("Failed to connect to bus"), manager: "user", prefix: []string{"--user", "show"}, ok: false, says: "Failed to connect to bus"},
	} {
		t.Run(name, func(t *testing.T) {
			var gotArgs []string
			run := func(args ...string) (string, error) {
				gotArgs = args
				return c.out, c.err
			}
			got := systemdFrom(c.uid, run)
			if !got.Applicable || got.Manager != c.manager || got.Reachable != c.ok {
				t.Errorf("systemd = %+v", got)
			}
			if len(gotArgs) < len(c.prefix) || !reflect.DeepEqual(gotArgs[:len(c.prefix)], c.prefix) {
				t.Errorf("args = %v, want prefix %v", gotArgs, c.prefix)
			}
			if c.ok && got.Version != "255.4-1" {
				t.Errorf("version = %q", got.Version)
			}
			if c.says != "" && !strings.Contains(got.Error, c.says) {
				t.Errorf("error = %q, want %q", got.Error, c.says)
			}
			if c.err == nil && got.Error != "" {
				t.Errorf("error = %q, want empty", got.Error)
			}
		})
	}
}

func TestDoctorSystemdReachableWithEmptyVersion(t *testing.T) {
	got := systemdFrom(0, func(...string) (string, error) { return "", nil })
	if !got.Reachable {
		t.Errorf("systemd = %+v", got)
	}
}

func TestDoctorCgroupV2Controllers(t *testing.T) {
	for name, c := range map[string]struct {
		content     string
		err         error
		mounted     bool
		cpu, memory bool
		controllers []string
	}{
		"all controllers": {content: "cpuset cpu io memory hugetlb pids\n", mounted: true, cpu: true, memory: true,
			controllers: []string{"cpuset", "cpu", "io", "memory", "hugetlb", "pids"}},
		"cpu only":    {content: "cpu pids\n", mounted: true, cpu: true, memory: false, controllers: []string{"cpu", "pids"}},
		"memory only": {content: "memory pids\n", mounted: true, cpu: false, memory: true, controllers: []string{"memory", "pids"}},
		"not mounted": {err: fs.ErrNotExist, mounted: false},
	} {
		t.Run(name, func(t *testing.T) {
			read := func(string) ([]byte, error) {
				if c.err != nil {
					return nil, c.err
				}
				return []byte(c.content), nil
			}
			got := cgroupFrom(0, nil, read)
			if !got.Applicable || got.Mounted != c.mounted || got.CPU != c.cpu || got.Memory != c.memory {
				t.Errorf("cgroup = %+v", got)
			}
			if c.err != nil {
				if got.Error == "" {
					t.Error("missing error")
				}
				return
			}
			if !reflect.DeepEqual(got.Controllers, c.controllers) {
				t.Errorf("controllers = %v, want %v", got.Controllers, c.controllers)
			}
		})
	}
}

func TestDoctorCommandIsBounded(t *testing.T) {
	start := time.Now()
	_, err := runBounded(50*time.Millisecond, "sleep", "5")
	if err == nil {
		t.Fatal("bounded command did not fail")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("bounded command took %s", took)
	}
}

type cgFixture struct {
	files  map[string]string
	show   string
	runErr error
	ran    [][]string
	read   []string
}

func (f *cgFixture) run(args ...string) (string, error) {
	f.ran = append(f.ran, args)
	return f.show, f.runErr
}

func (f *cgFixture) readFile(path string) ([]byte, error) {
	f.read = append(f.read, path)
	if s, ok := f.files[path]; ok {
		return []byte(s), nil
	}
	return nil, fs.ErrNotExist
}

const (
	rootCtl     = "/sys/fs/cgroup/cgroup.controllers"
	fallbackCtl = "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/cgroup.controllers"
)

func TestDoctorCgroupUserManagerDelegation(t *testing.T) {
	f := &cgFixture{
		show:  "Version=249\nControlGroup=/user.slice/user-1000.slice/user@1000.service\n",
		files: map[string]string{rootCtl: "cpuset cpu io memory pids\n", fallbackCtl: "memory pids\n"},
	}
	got := cgroupFrom(1000, f.run, f.readFile)
	if !got.Mounted || got.CPU || !got.Memory {
		t.Fatalf("cgroup = %+v", got)
	}
	if !reflect.DeepEqual(got.Controllers, []string{"memory", "pids"}) {
		t.Errorf("controllers = %v", got.Controllers)
	}
	want := []string{"show", "--property=Version", "--property=ControlGroup", "--no-pager"}
	if len(f.ran) != 1 || !reflect.DeepEqual(f.ran[0], append([]string{"--user"}, want...)) {
		t.Errorf("systemctl calls = %v", f.ran)
	}
	rep := reportFor(got)
	if rep.PrerequisitesMet {
		t.Fatal("prerequisites met without cpu")
	}
	joined := strings.Join(rep.Missing, "\n")
	if !strings.Contains(joined, "cpu") || !strings.Contains(joined, "not delegated to the user manager") {
		t.Errorf("missing = %q", joined)
	}
	if strings.Contains(joined, "memory") {
		t.Errorf("memory reported missing: %q", joined)
	}
	for _, want := range []string{"/etc/systemd/system/user@.service.d/delegate.conf", "Delegate=pids memory cpu", "sudo systemctl daemon-reload"} {
		if !strings.Contains(rep.NextStep, want) {
			t.Errorf("next step %q lacks %q", rep.NextStep, want)
		}
	}
}

func TestDoctorCgroupUserManagerDelegated(t *testing.T) {
	f := &cgFixture{
		show:  "ControlGroup=/user.slice/user-1000.slice/user@1000.service\nVersion=255\n",
		files: map[string]string{rootCtl: "cpu memory pids\n", fallbackCtl: "cpu memory pids\n"},
	}
	got := cgroupFrom(1000, f.run, f.readFile)
	if !got.CPU || !got.Memory || !got.Mounted {
		t.Fatalf("cgroup = %+v", got)
	}
	if rep := reportFor(got); !rep.PrerequisitesMet {
		t.Errorf("not met: %v", rep.Missing)
	}
}

func TestDoctorCgroupRootUnchanged(t *testing.T) {
	f := &cgFixture{files: map[string]string{rootCtl: "cpu memory\n"}}
	got := cgroupFrom(0, f.run, f.readFile)
	if !got.CPU || !got.Memory || len(f.ran) != 0 || !reflect.DeepEqual(f.read, []string{rootCtl}) {
		t.Errorf("cgroup = %+v ran=%v read=%v", got, f.ran, f.read)
	}
}

func TestDoctorCgroupUserPathChoice(t *testing.T) {
	custom := "/sys/fs/cgroup/user.slice/custom/cgroup.controllers"
	for name, c := range map[string]struct {
		show, wantPath string
		runErr         error
	}{
		"valid":         {show: "Version=255\nControlGroup=/user.slice/custom\n", wantPath: custom},
		"swapped order": {show: "ControlGroup=/user.slice/custom\nVersion=255\n", wantPath: custom},
		"missing":       {show: "Version=255\n", wantPath: fallbackCtl},
		"empty":         {show: "Version=255\nControlGroup=\n", wantPath: fallbackCtl},
		"root slash":    {show: "ControlGroup=/\n", wantPath: fallbackCtl},
		"relative":      {show: "ControlGroup=user.slice/custom\n", wantPath: fallbackCtl},
		"dot dot":       {show: "ControlGroup=/user.slice/../x\n", wantPath: fallbackCtl},
		"double slash":  {show: "ControlGroup=/user.slice//custom\n", wantPath: fallbackCtl},
		"trailing":      {show: "ControlGroup=/user.slice/custom/\n", wantPath: fallbackCtl},
		"dot":           {show: "ControlGroup=/user.slice/./custom\n", wantPath: fallbackCtl},
		"run fails":     {runErr: errors.New("no bus"), wantPath: fallbackCtl},
	} {
		t.Run(name, func(t *testing.T) {
			f := &cgFixture{show: c.show, runErr: c.runErr,
				files: map[string]string{rootCtl: "cpu memory\n", c.wantPath: "cpu memory\n"}}
			got := cgroupFrom(1000, f.run, f.readFile)
			if !got.CPU || !got.Memory {
				t.Errorf("cgroup = %+v, read %v", got, f.read)
			}
			if f.read[len(f.read)-1] != c.wantPath {
				t.Errorf("read %v, want last %s", f.read, c.wantPath)
			}
		})
	}
}

func TestDoctorCgroupUserFileUnreadable(t *testing.T) {
	f := &cgFixture{show: "ControlGroup=/user.slice/x\n", files: map[string]string{rootCtl: "cpu memory pids\n"}}
	got := cgroupFrom(1000, f.run, f.readFile)
	if !got.Mounted || got.CPU || got.Memory || got.Error == "" {
		t.Fatalf("cgroup = %+v", got)
	}
	if !strings.Contains(got.Error, "/sys/fs/cgroup/user.slice/x/cgroup.controllers") {
		t.Errorf("error = %q", got.Error)
	}
	rep := reportFor(got)
	if rep.PrerequisitesMet {
		t.Error("met with unreadable user file")
	}
	var out strings.Builder
	writeDoctorText(&out, rep)
	if !strings.Contains(out.String(), got.Error) {
		t.Errorf("text lacks error:\n%s", out.String())
	}
}

// reportFor builds a report around a cgroup result with everything else healthy.
func reportFor(cg DoctorCgroupV2) DoctorReport {
	return buildDoctorReport(doctorProbe{
		goos: "linux", goarch: "amd64",
		wsl:     func() bool { return false },
		git:     func() DoctorGit { return DoctorGit{Available: true, Path: "/usr/bin/git", Version: "git version 2"} },
		systemd: func() DoctorSystemd { return DoctorSystemd{Applicable: true, Manager: "user", Reachable: true} },
		cgroup:  func() DoctorCgroupV2 { return cg },
	})
}
