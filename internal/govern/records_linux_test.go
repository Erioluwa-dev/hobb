package govern

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRecordsPermissionsBootAndLabel(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "hobb")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir 0755: %v", err)
	}
	t.Setenv("HOBB_HOME", dir)

	at := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	rec := NewRecord("job-42", "s1", "/usr/bin/go test -run SecretToken=sk-secret-12345 ./...", 42, 9001, 20, 0, at)
	rec.Unit = "app.service"
	rec.InvocationID = "inv-abc-123"
	rec.Targets = []Target{
		{Unit: "app.service", InvocationID: "inv-abc-123", Before: "CPUWeight=100 CPUQuota=", Set: "CPUWeight=20 CPUQuota="},
	}

	if err := writePending(rec, nil); err != nil {
		t.Fatalf("writePending: %v", err)
	}

	st, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o700 {
		t.Errorf("dir perm = %04o, want 0700", got)
	}

	path := filepath.Join(dir, "limits.json")
	fst, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if got := fst.Mode().Perm(); got != 0o600 {
		t.Errorf("file perm = %04o, want 0600", got)
	}

	lst, err := os.Stat(path + ".lock")
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if got := lst.Mode().Perm(); got != 0o600 {
		t.Errorf("lock perm = %04o, want 0600", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read raw: %v", err)
	}
	if strings.Contains(string(raw), "sk-secret") || strings.Contains(string(raw), "\"command\"") {
		t.Errorf("limits.json leaked command or secret: %s", raw)
	}

	recs, err := readRecords()
	if err != nil {
		t.Fatalf("readRecords: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("len(recs) = %d, want 1", len(recs))
	}
	got := recs[0]
	if got.State != RecordPending {
		t.Errorf("state = %q, want %q", got.State, RecordPending)
	}
	if got.Label != "go test" {
		t.Errorf("label = %q, want %q", got.Label, "go test")
	}
	if got.BootID == "" {
		t.Errorf("boot_id is empty")
	}
	if got.InvocationID != "inv-abc-123" {
		t.Errorf("invocation_id = %q, want inv-abc-123", got.InvocationID)
	}
	if len(got.Targets) != 1 || got.Targets[0].Before != "CPUWeight=100 CPUQuota=" || got.Targets[0].Set != "CPUWeight=20 CPUQuota=" {
		t.Errorf("targets = %+v", got.Targets)
	}

	verified := []Target{
		{Unit: "app.service", InvocationID: "inv-abc-123", Before: "CPUWeight=100 CPUQuota=", Set: "CPUWeight=20 CPUQuota="},
	}
	if err := markApplied("job-42", verified); err != nil {
		t.Fatalf("markApplied: %v", err)
	}
	recs, err = readRecords()
	if err != nil || len(recs) != 1 || recs[0].State != RecordApplied {
		t.Fatalf("after markApplied: recs=%+v err=%v", recs, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file: %s", e.Name())
		}
	}
}

func TestRecordsTwoCallersAtOnceLoseNoRecord(t *testing.T) {
	if id := os.Getenv("HOBB_TEST_WORKER"); id != "" {
		at := time.Date(2026, 12, 24, 6, 5, 0, 0, time.UTC)
		rec := NewRecord(id, "s-"+id, "cargo build --token=secret-"+id, 1000, 555, 20, 0, at)
		rec.Targets = []Target{{Pid: 1000, Tid: 1000, Start: 555, Before: "0", Set: "15"}}
		// Hold the lock across a brief pause inside withRecords to force contention.
		err := withRecords(func(all []Record) ([]Record, error) {
			time.Sleep(15 * time.Millisecond)
			return append(all, rec), nil
		})
		if err != nil {
			t.Fatalf("worker %s withRecords: %v", id, err)
		}
		if err := markApplied(id, rec.Targets); err != nil {
			t.Fatalf("worker %s markApplied: %v", id, err)
		}
		return
	}

	dir := filepath.Join(t.TempDir(), "hobb")
	t.Setenv("HOBB_HOME", dir)

	// Two separate OS processes writing concurrently test real kernel flock behaviour.
	const procs = 4
	var wg sync.WaitGroup
	errs := make(chan error, procs)
	for i := range procs {
		wg.Add(1)
		id := fmt.Sprintf("proc-%d", i)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRecordsTwoCallersAtOnceLoseNoRecord$")
			cmd.Env = append(os.Environ(), "HOBB_HOME="+dir, "HOBB_TEST_WORKER="+id)
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("%s: %v\n%s", id, err, out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Also exercise concurrent goroutines in the same process.
	const goroutines = 8
	for i := range goroutines {
		wg.Add(1)
		id := fmt.Sprintf("go-%d", i)
		go func(idx int) {
			defer wg.Done()
			rec := NewRecord(id, "s1", "npm test --key=topsecret", int32(2000+idx), uint64(700+idx), 20, 0, time.Now())
			rec.Targets = []Target{{Pid: int32(2000 + idx), Tid: int32(2000 + idx), Start: uint64(700 + idx), Before: "0", Set: "15"}}
			if err := writePending(rec, nil); err != nil {
				t.Errorf("writePending %s: %v", id, err)
				return
			}
			if err := markApplied(id, rec.Targets); err != nil {
				t.Errorf("markApplied %s: %v", id, err)
			}
		}(i)
	}
	wg.Wait()

	recs, err := readRecords()
	if err != nil {
		t.Fatalf("readRecords: %v", err)
	}
	wantTotal := procs + goroutines
	if len(recs) != wantTotal {
		t.Fatalf("got %d records, want %d: %+v", len(recs), wantTotal, recs)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		seen[r.ID] = true
		if r.State != RecordApplied {
			t.Errorf("record %s state = %q, want %q", r.ID, r.State, RecordApplied)
		}
	}
	for i := range procs {
		id := fmt.Sprintf("proc-%d", i)
		if !seen[id] {
			t.Errorf("missing record %s", id)
		}
	}
	for i := range goroutines {
		id := fmt.Sprintf("go-%d", i)
		if !seen[id] {
			t.Errorf("missing record %s", id)
		}
	}
}

func TestRecordsCrashAfterPending(t *testing.T) {
	if os.Getenv("HOBB_TEST_CRASH") == "1" {
		at := time.Date(2026, 12, 24, 6, 10, 0, 0, time.UTC)
		rec := NewRecord("crashed-99", "s-crash", "python train.py --api-key=secret99", 99, 12345, 20, 0, at)
		rec.Targets = []Target{
			{Pid: 99, Tid: 99, Start: 12345, Before: "0", Set: "15"},
			{Pid: 99, Tid: 100, Start: 12345, Before: "5", Set: "15"},
		}
		if err := writePending(rec, nil); err != nil {
			os.Exit(2)
		}
		// Simulate an immediate crash right after writing pending, before markApplied.
		os.Exit(137)
	}

	dir := filepath.Join(t.TempDir(), "hobb")
	t.Setenv("HOBB_HOME", dir)

	// Seed an existing applied record first so a crash cannot clobber prior state.
	seed := NewRecord("kept-1", "s-kept", "make build", 11, 222, 20, 50, time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC))
	seed.Unit = "build.service"
	seed.InvocationID = "inv-build-1"
	seed.Targets = []Target{{Unit: "build.service", InvocationID: "inv-build-1", Before: "CPUWeight=100 CPUQuota=", Set: "CPUWeight=20 CPUQuota=50%"}}
	if err := writePending(seed, nil); err != nil {
		t.Fatalf("seed writePending: %v", err)
	}
	if err := markApplied(seed.ID, seed.Targets); err != nil {
		t.Fatalf("seed markApplied: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRecordsCrashAfterPending$")
	cmd.Env = append(os.Environ(), "HOBB_HOME="+dir, "HOBB_TEST_CRASH=1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected crashing child to exit non-zero")
	}

	// After the crash: the lock must be released by the kernel, both records must be
	// intact, the crashed one must still be pending with all its targets for undo,
	// and a subsequent caller must be able to acquire the lock and remove or update records.
	recs, err := readRecords()
	if err != nil {
		t.Fatalf("readRecords after crash: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records after crash, want 2: %+v", len(recs), recs)
	}

	ci := slices.IndexFunc(recs, func(r Record) bool { return r.ID == "crashed-99" })
	if ci < 0 {
		t.Fatalf("crashed record missing: %+v", recs)
	}
	crashed := recs[ci]
	if crashed.State != RecordPending {
		t.Errorf("crashed state = %q, want %q", crashed.State, RecordPending)
	}
	if crashed.Label != "python" {
		t.Errorf("crashed label = %q, want python", crashed.Label)
	}
	if crashed.BootID == "" {
		t.Errorf("crashed boot_id is empty")
	}
	if len(crashed.Targets) != 2 || crashed.Targets[1].Tid != 100 || crashed.Targets[1].Before != "5" {
		t.Errorf("crashed targets = %+v", crashed.Targets)
	}

	// Verify another caller can lock, update/clean up the crashed pending record after undo, and keep the other record.
	if err := removeRecord("crashed-99"); err != nil {
		t.Fatalf("removeRecord after crash: %v", err)
	}
	recs, err = readRecords()
	if err != nil {
		t.Fatalf("readRecords after remove: %v", err)
	}
	if len(recs) != 1 || recs[0].ID != "kept-1" || recs[0].State != RecordApplied {
		t.Fatalf("remaining records = %+v, want only kept-1 applied", recs)
	}
}

func markApplied(id string, targets []Target) error {
	all, err := readRecords()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(r Record) bool { return r.ID == id })
	if i < 0 {
		return fmt.Errorf("record %q not found", id)
	}
	all[i].State, all[i].Targets = RecordApplied, targets
	return updateRecord(all[i])
}
