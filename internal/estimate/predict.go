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
		if !s.Success {
			continue
		}
		if s.Peak == 0 {
			missing = true
			continue
		}
		if s.Capped {
			continue
		}
		usable = append(usable, s.Peak)
	}

	f := Forecast{Count: len(usable)}
	if missing {
		f.Reason = "missing evidence: successful run without measured peak"
		return f
	}
	if recentCapped {
		f.Reason = "recent capped run: no reservation suggested"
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

	f.Low = low
	f.High = high
	f.Reserve = reserveFor(high)
	f.Reason = fmt.Sprintf("advisory estimate from %d successful runs", len(usable))
	return f
}

func reserveFor(high uint64) uint64 {
	headroom := high / 4
	if high%4 != 0 {
		headroom++
	}
	var r uint64
	if headroom > maxUint64-high {
		r = maxUint64
	} else {
		r = high + headroom
	}
	if r < minReserve {
		r = minReserve
	}
	if rem := r % mib; rem != 0 {
		add := mib - rem
		if r > maxUint64-add {
			return maxUint64 - (maxUint64 % mib)
		}
		r += add
	}
	return r
}
