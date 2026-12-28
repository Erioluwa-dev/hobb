package main

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

// dieWithUs has the kernel kill cmd when the thread that starts it ends.
func dieWithUs(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }

// dieBy ends this program by sig, and returns only when it cannot.
func dieBy(sig syscall.Signal) {
	signal.Reset(sig)
	if syscall.Kill(os.Getpid(), sig) == nil {
		time.Sleep(time.Second)
	}
}

// become replaces this program with another, and only returns when it cannot.
func become(path string, args []string) error { return syscall.Exec(path, args, os.Environ()) }
