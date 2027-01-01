package fleet

import (
	"errors"
	"fmt"
	"time"
)

const (
	maxHosts      = 128
	maxHostLen    = 63
	maxAge        = 30 * time.Second
	maxClockAhead = 2 * time.Second
)

type Snapshot struct {
	Host      string    `json:"host"`
	At        time.Time `json:"at"`
	Memory    uint64    `json:"memory_free_bytes"`
	Total     uint64    `json:"memory_total_bytes"`
	Cores     int       `json:"cpus_free"`
	CPUs      int       `json:"cpus"`
	Waiting   int       `json:"waiting"`
	GPUFree   *uint64   `json:"gpu_free_bytes"`
	DiskRead  *uint64   `json:"disk_read_bytes_per_sec"`
	DiskWrite *uint64   `json:"disk_write_bytes_per_sec"`
}

// SkipReason says why Choose set a snapshot aside before ranking.
type SkipReason int

const (
	// SkipClockAhead means the snapshot is stamped more than 2 s ahead of now.
	SkipClockAhead SkipReason = iota + 1
	// SkipTooOld means the snapshot is more than 30 s old.
	SkipTooOld
)

// Skipped names a host whose snapshot was not considered. Offset is how far
// the timestamp is ahead of now (SkipClockAhead) or how old it is (SkipTooOld),
// rounded up to whole seconds.
type Skipped struct {
	Host   string
	Reason SkipReason
	Offset time.Duration
}

// Choose picks a host. Snapshots with a bad shape, a duplicate host or
// impossible numbers are an error. Snapshots with a clock too far ahead or
// that are too old are skipped and reported, in input order.
func Choose(in []Snapshot, now time.Time, memory uint64, cpus int, gpu uint64) (string, []Skipped, error) {
	if len(in) < 1 || len(in) > maxHosts {
		return "", nil, fmt.Errorf("fleet snapshot count %d outside 1..%d", len(in), maxHosts)
	}
	if cpus < 0 {
		return "", nil, errors.New("requested cpus must not be negative")
	}

	var skipped []Skipped
	usable := make([]bool, len(in))
	seen := make(map[string]struct{}, len(in))
	for i, s := range in {
		if err := validate(s); err != nil {
			return "", nil, fmt.Errorf("snapshot %d (%q): %w", i, s.Host, err)
		}
		if _, ok := seen[s.Host]; ok {
			return "", nil, fmt.Errorf("duplicate host alias %q", s.Host)
		}
		seen[s.Host] = struct{}{}
		switch age := now.Sub(s.At); {
		case age < -maxClockAhead:
			skipped = append(skipped, Skipped{s.Host, SkipClockAhead, ceilSecond(-age)})
		case age > maxAge:
			skipped = append(skipped, Skipped{s.Host, SkipTooOld, ceilSecond(age)})
		default:
			usable[i] = true
		}
	}

	var (
		best    string
		bestMem uint64
		bestCPU int
		found   bool
	)
	for i, s := range in {
		if !usable[i] {
			continue
		}
		if s.Waiting != 0 {
			continue
		}
		if s.Memory < memory || s.Cores < cpus {
			continue
		}
		if gpu > 0 && (s.GPUFree == nil || *s.GPUFree < gpu) {
			continue
		}
		remMem := s.Memory - memory
		remCPU := s.Cores - cpus
		if !found || remMem > bestMem || (remMem == bestMem && (remCPU > bestCPU || (remCPU == bestCPU && s.Host < best))) {
			best, bestMem, bestCPU, found = s.Host, remMem, remCPU, true
		}
	}
	if !found {
		return "", skipped, nil
	}
	return best, skipped, nil
}

func ceilSecond(d time.Duration) time.Duration {
	return (d + time.Second - 1) / time.Second * time.Second
}

func validate(s Snapshot) error {
	if err := ValidateHost(s.Host); err != nil {
		return err
	}
	if s.At.IsZero() {
		return errors.New("timestamp is zero")
	}
	if s.Total == 0 {
		return errors.New("total memory must be positive")
	}
	if s.Memory > s.Total {
		return errors.New("free memory exceeds total memory")
	}
	if s.CPUs <= 0 {
		return errors.New("total cpus must be positive")
	}
	if s.Cores < 0 || s.Cores > s.CPUs {
		return errors.New("free cpus outside 0..total cpus")
	}
	if s.Waiting < 0 {
		return errors.New("waiting count must not be negative")
	}
	return nil
}

func ValidateHost(host string) error {
	if len(host) < 1 || len(host) > maxHostLen {
		return fmt.Errorf("host alias length %d outside 1..%d", len(host), maxHostLen)
	}
	if !isAlphaNum(host[0]) {
		return errors.New("host alias must start with a letter or digit")
	}
	for i := 1; i < len(host); i++ {
		c := host[i]
		if !isAlphaNum(c) && c != '.' && c != '_' && c != '-' {
			return fmt.Errorf("host alias has invalid character %q", c)
		}
	}
	return nil
}

func isAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}
