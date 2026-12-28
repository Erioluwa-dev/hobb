package govern

import (
	"syscall"
	"testing"
)

// unsureLimiter is sharedLimiter where the identity of 41 stops being readable
// right after a priority is written to it, until heal is called.
func unsureLimiter(t *testing.T, after int) (nice map[int32]int, l limiter, heal func()) {
	t.Helper()
	nice, born, l := sharedLimiter(t)
	blind, healed := false, false
	l.nice.procBorn = func(pid int32) (uint64, bool) {
		if pid == 41 && blind {
			return 0, false
		}
		return born[pid], true
	}
	l.nice.setNice = func(tid int32, n int) error {
		if tid == 41 && blind && n < nice[tid] {
			return syscall.EACCES // lowering is refused
		}
		nice[tid] = n
		blind = blind || !healed && tid == 41 && n == after
		return nil
	}
	return nice, l, func() { blind, healed = false, true }
}

func TestAPriorityThatCouldNotBeTakenBackStaysOnRecord(t *testing.T) {
	nice, l, heal := unsureLimiter(t, niceTarget)
	if _, err := l.applyAuto("s1", secretCommand, 41, testJob); err == nil {
		t.Fatal("reported as done")
	}
	all := records(t)
	if len(all) != 1 || nice[41] != niceTarget {
		t.Fatalf("records=%+v nice=%v", all, nice)
	}
	// Still unreadable: undo cannot be sure, so the record stays.
	if _, err := l.undo(all[0].ID); err == nil || len(records(t)) != 1 {
		t.Fatalf("undo while unreadable: err=%v records=%+v", err, records(t))
	}
	heal()
	if _, err := l.undo(all[0].ID); err != nil || nice[41] != 0 || nice[42] != 3 || len(records(t)) != 0 {
		t.Fatalf("undo: err=%v nice=%v records=%+v", err, nice, records(t))
	}
}

// Undo puts our value back when it cannot tell whose thread it restored, so
// that is not the end of the limit either.
func TestUndoThatPutOurValueBackKeepsTheRecord(t *testing.T) {
	nice, l, heal := unsureLimiter(t, 0)
	r, err := l.applyAuto("s1", secretCommand, 41, testJob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.undo(r.ID); err == nil || nice[41] != niceTarget || len(records(t)) != 1 {
		t.Fatalf("err=%v nice=%v records=%+v", err, nice, records(t))
	}
	heal()
	if _, err := l.undo(r.ID); err != nil || nice[41] != 0 || len(records(t)) != 0 {
		t.Fatalf("second undo: err=%v nice=%v records=%+v", err, nice, records(t))
	}
}
