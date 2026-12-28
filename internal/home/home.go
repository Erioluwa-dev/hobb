// Package home locates hobb's state directory, shared by the kill log,
// the du cache and the session events.
package home

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Env overrides the state directory so tests and trial runs never touch the
// real one.
const Env = "HOBB_HOME"

// Dir is $HOBB_HOME, else %LOCALAPPDATA%\hobb, else
// $XDG_STATE_HOME/hobb or ~/.local/state/hobb off Windows.
func Dir() (string, error) {
	if h := os.Getenv(Env); h != "" {
		return h, nil
	}
	if l := os.Getenv("LOCALAPPDATA"); l != "" {
		return filepath.Join(l, "hobb"), nil
	}
	if runtime.GOOS != "windows" {
		if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
			return filepath.Join(x, "hobb"), nil
		}
		h, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot place hobb's state: %w", err)
		}
		return filepath.Join(h, ".local", "state", "hobb"), nil
	}
	return "", errors.New("neither " + Env + " nor LOCALAPPDATA is set; cannot place hobb's state")
}

// File is name inside Dir.
func File(name string) (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, name), nil
}
