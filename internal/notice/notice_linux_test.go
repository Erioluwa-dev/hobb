package notice_test

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/notice"
)

func TestMailboxIsPrivate(t *testing.T) {
	path := box(t)
	post(t, path, "a", "k", "x", at)
	for _, p := range []string{path, path + ".lock"} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", p, st.Mode(), err)
		}
	}
}

func TestAHeldLockIsNotWaitedForLong(t *testing.T) {
	path := box(t)
	post(t, path, "a", "k", "x", at)
	f, err := os.OpenFile(path+".lock", os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if got := notice.Take(path, "a", at); got != nil {
		t.Errorf("delivered without the lock: %v", got)
	}
	if err := notice.Post(path, notice.Note{Session: "a", Text: "y", At: at}); err == nil {
		t.Error("posted without the lock")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("waited %v", d)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if got := texts(notice.Take(path, "a", at)); got != "x" {
		t.Errorf("after the lock was freed: %q", got)
	}
}
