package govern

import "time"

// admitVersion changes when an older caller could misread the answer.
const (
	admitVersion = 1
	leaseTTL     = 15 * time.Second
	retryAfter   = 2 * time.Second
	// A start is over within seconds, a shortage is not.
	retryStarting = 500 * time.Millisecond
)

// Start is one start that was let through, and how long its caller had asked
// for it; zero when the first ask got it.
type Start struct {
	At     time.Time
	Waited time.Duration
}

// Admission answers "may one more agent start now?". A start comes with a lease:
// until it ends it takes one of the few places, because the load of a fresh
// agent does not show yet.
type Admission struct {
	V        int    `json:"v"`
	Decision string `json:"decision"` // start or wait
	Lease    string `json:"lease,omitempty"`
	TTL      int64  `json:"ttl_ms,omitempty"`
	Reason   string `json:"reason,omitempty"` // cpu, memory or starting
	Retry    int64  `json:"retry_ms,omitempty"`
	Degraded string `json:"degraded,omitempty"`
}

// Release says whether the lease existed.
type Release struct {
	V        int  `json:"v"`
	Released bool `json:"released"`
}

func start(lease string) Admission {
	return Admission{V: admitVersion, Decision: "start", Lease: lease, TTL: leaseTTL.Milliseconds()}
}

func wait(reason string) Admission {
	retry := retryAfter
	if reason == "starting" {
		retry = retryStarting
	}
	return Admission{V: admitVersion, Decision: "wait", Reason: reason, Retry: retry.Milliseconds()}
}

// starting is how many agents may start at once: a start keeps about one core
// busy, and half of them stay for the work that runs already.
func starting(cpus int) int { return max(1, cpus/2) }
