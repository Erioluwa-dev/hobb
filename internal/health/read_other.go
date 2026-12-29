//go:build !linux

package health

// Read has no sensors off Linux yet.
func Read(_ *Tracker, warn func(string)) Result {
	warn("machine health is only available on Linux so far")
	return Result{Sources: map[string]bool{}}
}

// UnitCache is the watch loop's failed-units cache; off Linux there are none.
type UnitCache struct{}

func NewUnitCache() *UnitCache { return &UnitCache{} }

func ReadCached(t *Tracker, warn func(string), _ *UnitCache) Result {
	return Read(t, warn)
}
