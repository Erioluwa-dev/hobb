//go:build linux

package fleet

import (
	"math/bits"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	diskstatsPath = "/proc/diskstats"
	diskSampleGap = 200 * time.Millisecond
)

type diskCounters struct {
	read, write uint64
}

func DiskRate() (*uint64, *uint64) {
	first, err := os.ReadFile(diskstatsPath)
	if err != nil {
		return nil, nil
	}
	start := time.Now()
	a, ok := parseDiskStats(string(first))
	if !ok || len(a) == 0 {
		return nil, nil
	}
	time.Sleep(diskSampleGap)
	second, err := os.ReadFile(diskstatsPath)
	if err != nil {
		return nil, nil
	}
	elapsed := time.Since(start)
	b, ok := parseDiskStats(string(second))
	if !ok {
		return nil, nil
	}
	return diskRates(a, b, elapsed)
}

func parseDiskStats(text string) (map[string]diskCounters, bool) {
	out := make(map[string]diskCounters)
	for line := range strings.Lines(text) {
		f := strings.Fields(line)
		if len(f) < 10 || !wholeDisk(f[2]) {
			continue
		}
		read, err := strconv.ParseUint(f[5], 10, 64)
		if err != nil {
			return nil, false
		}
		write, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			return nil, false
		}
		out[f[2]] = diskCounters{read: read, write: write}
	}
	return out, true
}

func wholeDisk(name string) bool {
	switch {
	case strings.HasPrefix(name, "nvme"):
		rest := name[len("nvme"):]
		return splitNumber(rest, 'n')
	case strings.HasPrefix(name, "mmcblk"):
		return allDigits(name[len("mmcblk"):])
	case strings.HasPrefix(name, "sd"):
		return allLower(name[2:])
	case strings.HasPrefix(name, "vd"):
		return allLower(name[2:])
	case strings.HasPrefix(name, "xvd"):
		return allLower(name[3:])
	case strings.HasPrefix(name, "hd"):
		return allLower(name[2:])
	}
	return false
}

func splitNumber(s string, sep byte) bool {
	left, right, ok := strings.Cut(s, string(sep))
	if !ok || strings.Contains(right, string(sep)) {
		return false
	}
	return allDigits(left) && allDigits(right)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func allLower(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func diskRates(a, b map[string]diskCounters, elapsed time.Duration) (*uint64, *uint64) {
	if elapsed <= 0 || len(a) == 0 || len(a) != len(b) {
		return nil, nil
	}
	ns := uint64(elapsed.Nanoseconds())
	var readBytes, writeBytes uint64
	for name, prev := range a {
		next, ok := b[name]
		if !ok {
			return nil, nil
		}
		if next.read < prev.read || next.write < prev.write {
			return nil, nil
		}
		readDelta, ok := sectorsToBytes(next.read - prev.read)
		if !ok {
			return nil, nil
		}
		writeDelta, ok := sectorsToBytes(next.write - prev.write)
		if !ok {
			return nil, nil
		}
		readBytes, ok = addUint64(readBytes, readDelta)
		if !ok {
			return nil, nil
		}
		writeBytes, ok = addUint64(writeBytes, writeDelta)
		if !ok {
			return nil, nil
		}
	}
	read, ok := bytesPerSecond(readBytes, ns)
	if !ok {
		return nil, nil
	}
	write, ok := bytesPerSecond(writeBytes, ns)
	if !ok {
		return nil, nil
	}
	return &read, &write
}

func sectorsToBytes(sectors uint64) (uint64, bool) {
	hi, lo := bits.Mul64(sectors, 512)
	return lo, hi == 0
}

func addUint64(a, b uint64) (uint64, bool) {
	sum := a + b
	return sum, sum >= a
}

func bytesPerSecond(bytes uint64, ns uint64) (uint64, bool) {
	hi, lo := bits.Mul64(bytes, 1_000_000_000)
	if hi >= ns {
		return 0, false
	}
	rate, _ := bits.Div64(hi, lo, ns)
	return rate, true
}
