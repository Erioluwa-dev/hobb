//go:build !linux

package health

// Read has no sensors off Linux yet.
func Read(_ *Tracker, warn func(string)) Result {
	warn("machine health is only available on Linux so far")
	return Result{Sources: map[string]bool{}}
}
