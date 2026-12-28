//go:build !linux

package main

import (
	"errors"
	"os/exec"
	"syscall"
)

func dieWithUs(*exec.Cmd) {}

func dieBy(syscall.Signal) {}

func become(string, []string) error { return errors.New("not on this system") }
