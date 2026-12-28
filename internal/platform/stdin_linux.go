package platform

import (
	"os"

	"golang.org/x/sys/unix"
)

// StdinIsTerminal reports whether a person can answer a prompt on stdin.
func StdinIsTerminal() bool {
	_, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS)
	return err == nil
}
