//go:build !linux && !windows

package platform

import (
	"os"
	"testing"
)

func TestStdinIsTerminalFalseForRegularFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	defer func() {
		os.Stdin = old
		_ = f.Close()
	}()
	if StdinIsTerminal() {
		t.Fatal("regular file reported as a terminal")
	}
}
