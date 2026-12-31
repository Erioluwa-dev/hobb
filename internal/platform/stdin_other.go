//go:build !linux && !windows

package platform

import "os"

// StdinIsTerminal reports whether stdin is a character device, which is how a
// terminal presents itself on these systems. A character device that yields
// EOF, such as /dev/null, is still treated as a "no" answer by the prompt.
func StdinIsTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
