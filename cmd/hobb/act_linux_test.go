package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/act"
	"github.com/Erioluwa-dev/hobb/internal/home"
)

func TestOnlyOneWatcherActs(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	path, err := home.File("act.lock")
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := act.Lock(path)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	var errs bytes.Buffer
	if a := startActing(time.Second, false, io.Discard, &errs); a != nil || !strings.Contains(errs.String(), "another") {
		t.Fatalf("acted beside another: %v %q", a, errs.String())
	}
	errs.Reset()
	if a := startActing(time.Second, true, io.Discard, &errs); a == nil {
		t.Fatalf("a dry run needs no lock: %q", errs.String())
	}
	release()
	a := startActing(time.Second, false, io.Discard, &errs)
	if a == nil {
		t.Fatalf("not acting: %q", errs.String())
	}
	a.release()
}
