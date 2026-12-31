//go:build !linux && !windows

package platform

import "fmt"

// Terminator refuses to kill on systems without a pinned process handle to
// verify identity through. Checking a pid and then killing it leaves a gap in
// which the pid can be recycled.
type Terminator struct{}

// Kill always fails closed: identity cannot be verified on this system, so no
// signal is sent.
func (Terminator) Kill(pid int32, created int64) error {
	return fmt.Errorf("process termination is not supported on this system; refusing to kill pid %d without verifying its identity", pid)
}
