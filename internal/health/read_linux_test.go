package health

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPSI(t *testing.T) {
	text := "some avg10=1.00 avg60=2.00 avg300=3.50 total=9\nfull avg10=0.00 avg60=7.25 avg300=0.00 total=1\n"
	if v, ok := psi(text, "full", "avg60="); !ok || v != 7.25 {
		t.Fatal(v, ok)
	}
	if v, ok := psi(text, "some", "avg300="); !ok || v != 3.5 {
		t.Fatal(v, ok)
	}
}

func TestReadThisMachine(t *testing.T) {
	keys := map[string]bool{}
	result := Read(&Tracker{}, func(w string) { t.Log(w) })
	for _, r := range result.Readings {
		keys[r.Key] = true
	}
	if !keys["memory"] {
		t.Fatalf("no memory reading in %v", keys)
	}
	if ok, found := result.Sources["memory"]; !found || !ok {
		t.Fatalf("memory source status = %v, found %v", ok, found)
	}
	for _, source := range []string{"disk:*", "inodes:*", "pressure:memory", "pressure:io", "pressure:cpu", "oom:*", "unit:*"} {
		if _, found := result.Sources[source]; !found {
			t.Errorf("no read status for %s", source)
		}
	}
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for line := range strings.Lines(string(mounts)) {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasPrefix(fields[0], "/dev/") || strings.HasPrefix(fields[0], "/dev/loop") {
			continue
		}
		mount := strings.ReplaceAll(fields[1], `\040`, " ")
		if seen[mount] {
			continue
		}
		seen[mount] = true
		for _, key := range []string{"disk:" + mount, "inodes:" + mount} {
			if _, found := result.Sources[key]; !found {
				t.Errorf("no read status for mount source %s", key)
			}
		}
	}
}

func TestOneOffRunsAreNotServices(t *testing.T) {
	for unit, want := range map[string]bool{
		"run-u199.service": true, "run-r0a1b2c.service": true, "run-p12-i34.scope": true,
		"ftps-render.service": false, "run-backup.service": false, "runner.service": false,
	} {
		if got := oneOff.MatchString(unit); got != want {
			t.Errorf("%s: got %v", unit, got)
		}
	}
}

func TestOneFullDiskIsOneAlertHoweverOftenMounted(t *testing.T) {
	mounts := "/dev/sda1 / ext4 rw 0 0\n/dev/sda1 /var/lib/docker ext4 rw 0 0\n/dev/sdb1 /data\\040old ext4 rw 0 0\n/dev/loop1 /snap ext4 ro 0 0\ntmpfs /tmp tmpfs rw 0 0\n"
	broken := map[string]bool{}
	read := func() Result {
		out := Result{Sources: map[string]bool{}}
		disks(&out, mounts, func(path string, st *syscall.Statfs_t) error {
			if broken[path] {
				return errors.New("no")
			}
			st.Bsize, st.Blocks, st.Bfree, st.Bavail, st.Files, st.Ffree = 4096, 1000, 100, 100, 1000, 900
			return nil
		}, func(string) {})
		return out
	}
	keys := func(alerts []Alert) string {
		var out []string
		for _, a := range alerts {
			out = append(out, a.Level.String()+" "+a.Key)
		}
		return strings.Join(out, ", ")
	}
	var tr Tracker
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := keys(tr.UpdateResult(t0, read())); got != "warning disk:/, warning disk:/data old" {
		t.Fatalf("first look: %s", got)
	}
	broken["/data old"] = true
	r := read()
	if r.Sources["disk:/data old"] || !r.Sources["disk:/"] || !r.Sources["disk:/var/lib/docker"] {
		t.Fatalf("sources %v", r.Sources)
	}
	if got := keys(tr.UpdateResult(t0.Add(time.Minute), r)); got != "" {
		t.Fatalf("a disk that cannot be read: %s", got)
	}
	// The device is still known by another mount when the first one goes.
	mounts = strings.TrimPrefix(mounts, "/dev/sda1 / ext4 rw 0 0\n")
	if got := keys(tr.UpdateResult(t0.Add(2*time.Minute), read())); got != "warning disk:/var/lib/docker, ok disk:/" {
		t.Fatalf("after unmounting: %s", got)
	}
}
