package history

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

var midnight = time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)

func folder(t *testing.T) string {
	t.Helper()
	t.Setenv("HOBB_HOME", t.TempDir())
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// one is a minute ending at end with one core-second in it.
func one(end time.Time) Period {
	return Period{End: end.Unix(), Secs: 60, Use: map[string]Use{"": {CPU: 1}}}
}

func save(t *testing.T, s *Store, ends ...time.Time) {
	t.Helper()
	for _, e := range ends {
		if err := s.Save(one(e)); err != nil {
			t.Fatal(err)
		}
	}
}

func onFile(t *testing.T, path string) []Period {
	t.Helper()
	ps, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// loaded is the core-seconds Load answers with for each day, oldest first.
func loaded(t *testing.T, dir string, now time.Time) []float64 {
	t.Helper()
	ds, err := Load(dir, now, 90)
	if err != nil {
		t.Fatal(err)
	}
	var out []float64
	for _, d := range ds {
		out = append(out, total(d))
	}
	return out
}

func want(t *testing.T, dir string, now time.Time, secs ...float64) {
	t.Helper()
	got := loaded(t, dir, now)
	ok := len(got) == len(secs)
	for i := range got {
		ok = ok && got[i] == secs[i]
	}
	if !ok {
		t.Errorf("core-seconds by day %v, want %v", got, secs)
	}
}

func TestRollupAtMidnightAndRestarts(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(-2*time.Minute), midnight.Add(-time.Second))
	if n := len(onFile(t, s.days())); n != 0 {
		t.Fatalf("today rolled up: %d", n)
	}
	save(t, s, midnight)
	if d := onFile(t, s.days()); len(d) != 1 || total(d[0]) != 2 {
		t.Fatalf("days %+v", d)
	}
	for i := range 3 {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = open(t, dir)
		if !s.Ended.Equal(midnight.Add(time.Duration(i) * time.Minute)) {
			t.Fatalf("ended %v", s.Ended)
		}
		save(t, s, midnight.Add(time.Duration(i+1)*time.Minute))
	}
	want(t, dir, midnight.Add(time.Hour), 2, 4)
	save(t, s, midnight.Add(24*time.Hour))
	if n := len(onFile(t, s.days())); n != 2 {
		t.Errorf("%d day lines for two finished days", n)
	}
	want(t, dir, midnight.Add(25*time.Hour), 2, 4, 1)
	if ds, _ := Load(dir, midnight.Add(25*time.Hour), 2); len(ds) != 2 {
		t.Errorf("two days asked, %d given", len(ds))
	}
}

func TestCrashBetweenDaysAndMinutes(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(-2*time.Minute), midnight.Add(-time.Minute))
	// The days were written; the minutes were not yet trimmed.
	if err := os.WriteFile(s.days(), lines(rollup(onFile(t, s.minutes()))), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, dir, midnight, 2)
	_ = s.Close()
	s = open(t, dir)
	save(t, s, midnight.Add(time.Minute))
	if n := len(onFile(t, s.days())); n != 1 {
		t.Errorf("%d lines for one day", n)
	}
	want(t, dir, midnight.Add(time.Hour), 2, 1)
}

func TestAgeLimits(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	first := midnight.Add(10 * time.Hour)
	save(t, s, first, first.Add(47*time.Hour))
	if n := len(onFile(t, s.minutes())); n != 2 {
		t.Fatalf("%d minutes after 47 hours", n)
	}
	// The same day, two hours on.
	save(t, s, first.Add(49*time.Hour))
	if ms := onFile(t, s.minutes()); len(ms) != 2 || ms[0].End == first.Unix() {
		t.Errorf("a minute older than 48 hours stays: %d", len(ms))
	}
	save(t, s, first.AddDate(0, 0, 89))
	if d := onFile(t, s.days()); len(d) != 2 || !day(d[0]).Equal(midnight) {
		t.Fatalf("days at 89: %+v", d)
	}
	save(t, s, first.AddDate(0, 0, 91))
	if d := onFile(t, s.days()); len(d) != 2 || day(d[0]).Equal(midnight) {
		t.Errorf("days at 91: %+v", d)
	}
}

func TestSizeLimit(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(-48*time.Hour+time.Hour), midnight.Add(-24*time.Hour+time.Hour))
	s.maxSize = 2000
	var last time.Time
	for i := range 100 {
		last = midnight.Add(time.Duration(i) * time.Minute)
		save(t, s, last)
		if n := size(s.minutes()) + size(s.days()); n > s.maxSize {
			t.Fatalf("%d bytes after minute %d", n, i)
		}
	}
	ms := onFile(t, s.minutes())
	if len(ms) == 0 || ms[len(ms)-1].End != last.Unix() || ms[0].End <= midnight.Unix() {
		t.Errorf("the oldest minutes go first: %d left", len(ms))
	}
	if n := len(onFile(t, s.days())); n != 2 {
		t.Errorf("%d days kept", n)
	}
	s.maxSize = 100
	save(t, s, last.Add(time.Minute))
	if n := size(s.minutes()) + size(s.days()); n > 100 {
		t.Errorf("%d bytes over a limit days alone pass", n)
	}
}

func TestBrokenLastLine(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(time.Minute))
	_ = s.Close()
	f, err := os.OpenFile(s.minutes(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"t":17`)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir)
	if !s.Ended.Equal(midnight.Add(time.Minute)) {
		t.Errorf("ended %v", s.Ended)
	}
	save(t, s, midnight.Add(2*time.Minute))
	want(t, dir, midnight.Add(time.Hour), 2)
}

func TestSecondWriter(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	if _, err := Open(dir); !errors.Is(err, ErrTaken) {
		t.Errorf("second writer: %v", err)
	}
	_ = s.Close()
	open(t, dir)
}

func TestFullDisk(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(time.Minute))
	if err := os.Rename(s.minutes(), s.minutes()+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", s.minutes()); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(one(midnight.Add(2 * time.Minute))); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("full disk: %v", err)
	}
	if err := os.Rename(s.minutes()+".aside", s.minutes()); err != nil {
		t.Fatal(err)
	}
	save(t, s, midnight.Add(3*time.Minute))
	want(t, dir, midnight.Add(time.Hour), 2)
}

// A disk that fills in the middle of a line must not take the next minute too.
func TestHalfWrittenMinute(t *testing.T) {
	// The limit below is for the whole process, and go test writes a log of its
	// own that would run into it: so a process without that log.
	if os.Getenv("HOBB_TEST_ALONE") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHalfWrittenMinute$", "-test.v")
		cmd.Env = append(os.Environ(), "HOBB_TEST_ALONE=1")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestHalfWrittenMinute") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(time.Minute))
	// Ignored signal, so that a write past the limit fails as on a full disk.
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
		t.Fatal(err)
	}
	low := was
	low.Cur = uint64(size(s.minutes())) + 10
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &low); err != nil {
		t.Fatal(err)
	}
	err := s.Save(one(midnight.Add(2 * time.Minute)))
	if e := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was); e != nil {
		t.Fatal(e)
	}
	if err == nil {
		t.Fatal("no error for half a line")
	}
	save(t, s, midnight.Add(3*time.Minute))
	want(t, dir, midnight.Add(time.Hour), 2)
}

func TestDaysCannotBeWritten(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	save(t, s, midnight.Add(-time.Minute))
	if err := os.Remove(s.days()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.days(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(one(midnight.Add(time.Minute))); err == nil {
		t.Error("no error with a folder in the way")
	}
	if err := os.Remove(s.days()); err != nil {
		t.Fatal(err)
	}
	save(t, s, midnight.Add(2*time.Minute))
	if d := onFile(t, s.days()); len(d) != 1 {
		t.Errorf("the finished day was not written later: %+v", d)
	}
	want(t, dir, midnight.Add(time.Hour), 1, 2)
}

// A compaction while another process reads must not hide a day from it. A pipe
// for the minutes holds the reader where the writer can overtake it.
func TestLoadDuringCompaction(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	if err := syscall.Mkfifo(s.minutes(), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan []Period)
	go func() {
		ds, _ := Load(dir, midnight, 90)
		done <- ds
	}()
	w, err := os.OpenFile(s.minutes(), os.O_WRONLY, 0) // waits for the reader
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(s.days(), lines([]Period{one(midnight.Add(-72 * time.Hour))}), 0o600)
	_, e := w.Write(lines([]Period{one(midnight)}))
	if err = errors.Join(err, e, w.Close()); err != nil {
		t.Fatal(err)
	}
	if ds := <-done; len(ds) != 2 {
		t.Errorf("%d days, want 2", len(ds))
	}
}

func TestLeftoversOfACrash(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	key := s.Key
	_ = s.Close()
	tmp := filepath.Join(dir, "minutes.jsonl-123.tmp")
	if err := os.WriteFile(tmp, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if s = open(t, dir); !bytes.Equal(s.Key, key) {
		t.Error("the key changed")
	}
	if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a temporary file stays for good: %v", err)
	}
	_ = s.Close()
	// Power lost before the key reached the disk.
	if err := os.Truncate(filepath.Join(dir, "key"), 0); err != nil {
		t.Fatal(err)
	}
	if s = open(t, dir); len(s.Key) != 32 {
		t.Errorf("hashes with a key of %d bytes", len(s.Key))
	}
}

func TestNothingPrivateOnDisk(t *testing.T) {
	dir := folder(t)
	s := open(t, dir)
	r := NewRecorder(s.Key, func(string) string { return "/srv/SECRETproject" }, 90*time.Second, s.Ended)
	u := activity.Use{Member: activity.Member{Pid: 1, StartTicks: 1}, Started: midnight.Add(-23 * time.Hour),
		Cwd: "/home/SECRETcwd/branch-SECRET", Job: 1, Command: "SECRETprog --token=SECRETtoken", Private: 1 << 20}
	at := midnight.Add(-24 * time.Hour)
	for i := range 6 {
		smp := Sample{Time: at, Boot: "SECRETboot", Uses: []activity.Use{u}, Disks: []Disk{{"/mnt/SECRETmount", 10, 5}}}
		if i == 4 {
			smp.Uses = nil
		}
		if p, ok := r.Add(smp); ok {
			if err := s.Save(p); err != nil {
				t.Fatal(err)
			}
		}
		at = at.Add(time.Minute)
	}
	save(t, s, midnight.Add(time.Minute))
	names := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			if st.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v", path, st.Mode())
			}
			return nil
		}
		names[d.Name()] = true
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", path, st.Mode())
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b)+path, "SECRET") {
			t.Errorf("%s tells a secret: %s", path, b)
		}
		return err
	})
	if err != nil || !names["days.jsonl"] || !names["minutes.jsonl"] || !names["key"] || !names["lock"] {
		t.Errorf("%v %v", names, err)
	}
	if d := onFile(t, s.days()); len(d) != 1 || len(d[0].Jobs["other"]) != 1 || len(d[0].Disks) != 1 {
		t.Errorf("nothing was recorded to look through: %+v", d)
	}
}
