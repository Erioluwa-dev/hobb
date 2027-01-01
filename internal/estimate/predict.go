package estimate

import "fmt"

const (
	minSuccessfulRuns = 5
	recentWindow      = 5
	predictWindow     = 10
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
//   - A capped sample in the most recent five stored runs refuses a
//     suggestion: recent demand already exceeded its limit, so older successes
//     are stale.
//   - Only the latest ten successful, uncapped samples are considered. The
//     rules below all use this window.
//   - Any sample in the window without a measured peak refuses a suggestion.
//   - A suggestion needs at least five samples in the window.
//   - A sample is at its limit when its cap is set and its peak is within
//     1 MiB of the cap or above it. memory.peak includes page cache, so such a
//     run only shows that the cap was enough. It counts towards the five runs.
//   - The peak range check (max-min above half the minimum) uses only samples
//     that are not at their limit.
//   - Reserve is the larger of the highest not-at-limit peak plus 25%, and the
//     largest cap among at-limit samples with no headroom. It is rounded up to
//     whole MiB and floored at 64 MiB. Five runs at a 200 MiB cap give exactly
//     200 MiB. If computing it would overflow uint64, the forecast is refused.
//
// Low and High are the observed peaks. A peak can be a page above its cap, so
// High may exceed Reserve when at-limit samples decided it.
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

	// Walk back from the newest sample to collect the window.
	window := make([]Sample, 0, predictWindow)
	for i := len(samples) - 1; i >= 0 && len(window) < predictWindow; i-- {
		s := samples[i]
		if s.Capped || !s.Success {
			continue
		}
		window = append(window, s)
	}

	missing := false
	var peaks []uint64
	var normal []uint64
	var limitCap uint64
	haveLimit := false
	for _, s := range window {
		if s.Peak == 0 {
			missing = true
			continue
		}
		peaks = append(peaks, s.Peak)
		if sampleAtLimit(s) {
			haveLimit = true
			if s.Cap > limitCap {
				limitCap = s.Cap
			}
			continue
		}
		normal = append(normal, s.Peak)
	}

	f := Forecast{Count: len(peaks)}
	if recentCapped {
		f.Reason = "recent capped run: no reservation suggested"
		return f
	}
	if missing {
		f.Reason = "missing evidence: successful run without measured peak"
		return f
	}
	if len(peaks) < minSuccessfulRuns {
		f.Reason = fmt.Sprintf("missing evidence: need at least 5 successful measured runs, have %d", len(peaks))
		return f
	}

	low, high := peaks[0], peaks[0]
	for _, p := range peaks[1:] {
		if p < low {
			low = p
		}
		if p > high {
			high = p
		}
	}

	var normalReserve uint64
	if len(normal) > 0 {
		nlow, nhigh := normal[0], normal[0]
		for _, p := range normal[1:] {
			if p < nlow {
				nlow = p
			}
			if p > nhigh {
				nhigh = p
			}
		}
		if nhigh-nlow > nlow/2 {
			f.Reason = "variable demand: observed peak range is too wide"
			return f
		}
		r, ok := withHeadroom(nhigh)
		if !ok {
			f.Reason = "overflow: reservation for observed peak exceeds representable range"
			return f
		}
		normalReserve = r
	}

	raw := normalReserve
	limitDecided := false
	if haveLimit && limitCap > raw {
		raw = limitCap
		limitDecided = true
	}
	reserve, ok := roundReserve(raw)
	if !ok {
		f.Reason = "overflow: reservation for observed peak exceeds representable range"
		return f
	}
	f.Low = low
	f.High = high
	f.Reserve = reserve
	if limitDecided {
		f.Reason = fmt.Sprintf("advisory estimate from %d successful runs; some ran at their memory limit, so the reserve is the largest such limit", len(peaks))
	} else {
		f.Reason = fmt.Sprintf("advisory estimate from %d successful runs", len(peaks))
	}
	return f
}

// sampleAtLimit reports whether a sample's peak reached its cap, allowing 1 MiB of
// slack. It cannot underflow for caps below 1 MiB.
func sampleAtLimit(s Sample) bool {
	if s.Cap == 0 {
		return false
	}
	if s.Cap <= mib {
		return true
	}
	return s.Peak >= s.Cap-mib
}

func withHeadroom(high uint64) (uint64, bool) {
	headroom := high / 4
	if high%4 != 0 {
		headroom++
	}
	if high > maxUint64-headroom {
		return 0, false
	}
	return high + headroom, true
}

func roundReserve(r uint64) (uint64, bool) {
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
