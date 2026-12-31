package estimate

import "fmt"

const (
	minSuccessfulRuns = 5
	recentWindow      = 5
	minReserve        = uint64(64 << 20)
	mib               = uint64(1 << 20)
	maxUint64         = ^uint64(0)
)

type Forecast struct {
	Count     int
	Low, High uint64
	Reserve   uint64
	Reason    string
}

// Predict returns an advisory memory reservation from past samples.
//
// Heuristics, in priority order:
//   - A capped sample in the most recent five runs refuses a suggestion:
//     recent demand already exceeded its limit, so older successes are stale.
//   - Any successful run without a measured peak refuses a suggestion unless it
//     is capped. An old capped run is ignored even if its peak is zero.
//   - A suggestion needs at least five successful, uncapped, measured runs.
//   - It refuses when peak demand varies too widely (max-min above half the
//     minimum).
//   - Reserve is the observed high peak plus 25% headroom, rounded up to whole
//     MiB and floored at 64 MiB. It is never taken from the samples' Cap, so a
//     tight cap cannot shrink it; if computing it would overflow uint64, the
//     forecast is refused rather than returning Reserve below High.
func Predict(samples []Sample) Forecast {
	recentCapped := false
	start := len(samples) - recentWindow
	if start < 0 {
		start = 0
	}
	for _, s := range samples[start:] {
		if s.Capped {
			recentCapped = true
			break
		}
	}

	usable := make([]uint64, 0, len(samples))
	missing := false
	for _, s := range samples {
		if s.Capped {
			continue
		}
		if !s.Success {
			continue
		}
		if s.Peak == 0 {
			missing = true
			continue
		}
		usable = append(usable, s.Peak)
	}

	f := Forecast{Count: len(usable)}
	if recentCapped {
		f.Reason = "recent capped run: no reservation suggested"
		return f
	}
	if missing {
		f.Reason = "missing evidence: successful run without measured peak"
		return f
	}
	if len(usable) < minSuccessfulRuns {
		f.Reason = fmt.Sprintf("missing evidence: need at least 5 successful measured runs, have %d", len(usable))
		return f
	}

	low, high := usable[0], usable[0]
	for _, p := range usable[1:] {
		if p < low {
			low = p
		}
		if p > high {
			high = p
		}
	}
	if high-low > low/2 {
		f.Reason = "variable demand: observed peak range is too wide"
		return f
	}

	reserve, ok := reserveFor(high)
	if !ok || reserve < high {
		f.Reason = "overflow: reservation for observed peak exceeds representable range"
		return f
	}
	f.Low = low
	f.High = high
	f.Reserve = reserve
	f.Reason = fmt.Sprintf("advisory estimate from %d successful runs", len(usable))
	return f
}

func reserveFor(high uint64) (uint64, bool) {
	headroom := high / 4
	if high%4 != 0 {
		headroom++
	}
	if high > maxUint64-headroom {
		return 0, false
	}
	r := high + headroom
	if r < minReserve {
		r = minReserve
	}
	if rem := r % mib; rem != 0 {
		add := mib - rem
		if r > maxUint64-add {
			return 0, false
		}
		r += add
	}
	return r, true
}
