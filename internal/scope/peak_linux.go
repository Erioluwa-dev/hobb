package scope

import "path/filepath"

// Peak is the most memory the job's scope held at once, as the kernel
// recorded it in memory.peak.
func (j Job) Peak() (uint64, error) {
	if j.dir == "" {
		return 0, ErrLeft
	}
	return number(filepath.Join(j.dir, "memory.peak"))
}
