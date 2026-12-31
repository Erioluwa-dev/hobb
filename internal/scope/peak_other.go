//go:build !linux

package scope

// Peak cannot be read here: memory.peak is a cgroup v2 file.
func (Job) Peak() (uint64, error) { return 0, errOther }
