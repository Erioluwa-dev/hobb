package scope

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Systemd is the few things asked of the service manager.
type Systemd interface {
	// Root is the manager's own cgroup, under which its slices are.
	Root() (string, error)
	// LimitSlice sets the slice's limits until the next boot.
	LimitSlice(name string, weight, memoryMax uint64) error
	// StartScope begins moving pid into a new scope. It returns before the
	// move is done. A cpuWeight of 0 leaves the default.
	StartScope(name, slice string, pid int32, cpuWeight, memoryMax uint64) error
}

// callPatience bounds every call: a command is waiting.
const callPatience = 3 * time.Second

type busctl struct {
	user bool
	run  func(...string) (string, error)
}

// Busctl asks systemd through busctl, which run runs.
func Busctl(user bool, run func(...string) (string, error)) Systemd { return busctl{user, run} }

func (b busctl) manager(verb string, args ...string) (string, error) {
	all := []string{verb, "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager"}
	if b.user {
		all = append([]string{"--user"}, all...)
	}
	return b.run(append(all, args...)...)
}

func (b busctl) Root() (string, error) {
	out, err := b.manager("get-property", "ControlGroup")
	if err != nil {
		return "", err
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(out), "s ")
	root, err := strconv.Unquote(v)
	if !ok || err != nil {
		return "", fmt.Errorf("unexpected answer from busctl: %q", out)
	}
	return root, nil
}

func (b busctl) LimitSlice(name string, weight, memoryMax uint64) error {
	_, err := b.manager("call", "SetUnitProperties", "sba(sv)", name, "true", "2",
		"CPUWeight", "t", strconv.FormatUint(weight, 10), "MemoryMax", "t", strconv.FormatUint(memoryMax, 10))
	return err
}

func (b busctl) StartScope(name, slice string, pid int32, cpuWeight, memoryMax uint64) error {
	props := []string{
		"PIDs", "au", "1", strconv.Itoa(int(pid)),
		"Slice", "s", slice,
		"MemoryMax", "t", strconv.FormatUint(memoryMax, 10),
		// The default stops the whole scope, and the shell with it.
		"OOMPolicy", "s", "continue",
		"CollectMode", "s", "inactive-or-failed",
	}
	count := "5"
	if cpuWeight > 0 {
		props, count = append(props, "CPUWeight", "t", strconv.FormatUint(cpuWeight, 10)), "6"
	}
	args := append([]string{"StartTransientUnit", "ssa(sv)a(sa(sv))", name, "fail", count}, props...)
	_, err := b.manager("call", append(args, "0")...)
	return err
}

func runBusctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callPatience)
	defer cancel()
	cmd := exec.CommandContext(ctx, "busctl", args...)
	cmd.WaitDelay = time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("busctl: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}
