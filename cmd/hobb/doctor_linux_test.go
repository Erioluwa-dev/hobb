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
			got := cgroupFrom(read)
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
