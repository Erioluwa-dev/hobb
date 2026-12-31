//go:build !linux

package scope

import "fmt"

// VerifyLimits cannot check kernel limits without Linux cgroups.
func (j Job) VerifyLimits() error {
	return fmt.Errorf("limits cannot be verified without Linux cgroups: %w", ErrLeft)
}
