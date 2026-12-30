package scope

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// VerifyLimits checks that the kernel cgroup files for j, including a nested
// job's existing outer scope, show the memory cap and CPU weight that landing
// the job asked systemd for. It catches a manager that reported success while
// the controllers were unavailable.
func (j Job) VerifyLimits() error {
	if j.dir == "" {
		return fmt.Errorf("verify limits: job %s has no cgroup directory: %w", j.ID, ErrLeft)
	}
	if err := checkLimit(j.dir, "memory.max", j.Cap); err != nil {
		return err
	}
	weight := uint64(min(j.CPUs*100, 10000))
	if j.CPUs <= 0 {
		weight = 100 // e.land leaves CPUWeight unset, so the kernel default stands
	}
	return checkLimit(j.dir, "cpu.weight", weight)
}

func checkLimit(dir, name string, want uint64) error {
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("verify limits: read %s: %w", path, err)
	}
	text := strings.TrimSpace(string(b))
	got, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return fmt.Errorf("verify limits: %s holds %q, not a number: %w", path, text, err)
	}
	if got != want {
		return fmt.Errorf("verify limits: %s is %d, want %d", path, got, want)
	}
	return nil
}
