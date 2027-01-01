package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math/bits"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const estimateHelp = `usage:
  hobb estimate [--json] [--cache unknown|cold|warm] -- <command>

Predict a command's memory reservation from recorded --learn runs. It only
reads history; it never runs the command or writes anything.

Numbers:
  count       successful, uncapped runs with a recorded peak used for the
              memory forecast (the latest 10 at most).
  peak        lowest and highest observed memory peak in those runs.
  reserve     highest peak plus 25%, or the largest cap of runs that reached
              their cap (no headroom), whichever is larger. Rounded up to
              whole MiB and floored at 64 MiB. Only run --auto applies this
              as the reservation.
  cpu suggestion
              ceiling of the p90 (90th percentile) of CPU time divided by
              elapsed wall time, across valid successful runs. A result of 2 means
              about 2 whole cores; shown only when a memory forecast exists.
  unused reservation
              median of max(0, reserved - peak) bytes across valid successful
              runs: the memory kept by --mem that the run did not use.

Historical CPU and unused reservation numbers need at least 5 valid
successful, uncapped runs, each with positive measured peak, CPU time and
elapsed time. Without enough valid measurements those numbers are 0 in JSON
and omitted from text. Without a memory forecast the CPU suggestion is
suppressed. --json includes cpu_suggestion and unused_reservation_bytes.
`

type estimateReport struct {
	Count                  int    `json:"count"`
	LowBytes               uint64 `json:"low_bytes"`
	HighBytes              uint64 `json:"high_bytes"`
	ReserveBytes           uint64 `json:"reserve_bytes"`
	ReserveMiB             uint64 `json:"reserve_mib"`
	CPUSuggestion          uint64 `json:"cpu_suggestion"`
	HasUsageHistory        bool   `json:"has_usage_history"`
	UnusedReservationBytes uint64 `json:"unused_reservation_bytes"`
	Reason                 string `json:"reason"`
	Advice                 string `json:"advice"`
}

func estimateCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("estimate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit JSON with byte counts")
	cache := fs.String("cache", "unknown", "cache state the command runs with: unknown, cold or warm")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, estimateHelp)
			return 0
		}
		fmt.Fprintln(stderr, "hobb estimate: invalid flags; write hobb estimate [--json] [--cache unknown|cold|warm] -- <command>")
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "hobb estimate: no command; write hobb estimate [--json] [--cache unknown|cold|warm] -- <command>")
		return 2
	}
	switch *cache {
	case "unknown", "cold", "warm":
	default:
		fmt.Fprintln(stderr, "hobb estimate: --cache must be unknown, cold or warm")
		return 2
	}
	cmdArgs := fs.Args()
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "hobb estimate: cannot determine working directory")
		return 1
	}
	key, err := estimate.Key(dir, cmdArgs, *cache)
	if err != nil {
		fmt.Fprintln(stderr, "hobb estimate: command is not supported or is invalid")
		return 2
	}
	samples, err := estimate.Load(key)
	if err != nil {
		fmt.Fprintln(stderr, "hobb estimate: cannot read recorded history")
		return 1
	}
	f := estimate.Predict(samples)
	cpuSuggestion, cpuOK, unusedReservation, unusedOK := historicalNumbers(samples, f.Reserve > 0)
	advice := estimateAdvice(f, *cache)
	if *asJSON {
		reserveMiB := uint64(0)
		if f.Reserve > 0 {
			reserveMiB = f.Reserve >> 20
		}
		return writeJSON(stdout, stderr, estimateReport{
			Count:                  f.Count,
			LowBytes:               f.Low,
			HighBytes:              f.High,
			ReserveBytes:           f.Reserve,
			ReserveMiB:             reserveMiB,
			CPUSuggestion:          cpuSuggestion,
			HasUsageHistory:        unusedOK,
			UnusedReservationBytes: unusedReservation,
			Reason:                 f.Reason,
			Advice:                 advice,
		})
	}
	fmt.Fprintf(stdout, "estimate (cache %s)\n", *cache)
	fmt.Fprintf(stdout, "  count: %d\n", f.Count)
	if f.Reserve == 0 {
		writeHistoricalNumbers(stdout, cpuSuggestion, cpuOK, unusedReservation, unusedOK)
		fmt.Fprintf(stdout, "  %s\n", f.Reason)
		fmt.Fprintf(stdout, "  %s\n", advice)
		return 0
	}
	if f.Low == f.High {
		fmt.Fprintf(stdout, "  peak: %s\n", scope.Size(f.Low))
	} else {
		fmt.Fprintf(stdout, "  peak: %s to %s\n", scope.Size(f.Low), scope.Size(f.High))
	}
	fmt.Fprintf(stdout, "  reserve: %d MiB (advisory reservation)\n", f.Reserve>>20)
	writeHistoricalNumbers(stdout, cpuSuggestion, cpuOK, unusedReservation, unusedOK)
	fmt.Fprintf(stdout, "  %s\n", f.Reason)
	fmt.Fprintf(stdout, "  %s\n", advice)
	return 0
}

type cpuRatio struct {
	cpu     time.Duration
	elapsed time.Duration
}

func historicalNumbers(samples []estimate.Sample, hasForecast bool) (cpu uint64, cpuOK bool, unused uint64, unusedOK bool) {
	ratios := make([]cpuRatio, 0, len(samples))
	unusedValues := make([]uint64, 0, len(samples))
	for _, s := range samples {
		if !s.Success || s.Capped || s.Peak == 0 || s.CPU <= 0 || s.Elapsed <= 0 {
			continue
		}
		ratios = append(ratios, cpuRatio{cpu: s.CPU, elapsed: s.Elapsed})
		var spare uint64
		if s.Reserved > s.Peak {
			spare = s.Reserved - s.Peak
		}
		unusedValues = append(unusedValues, spare)
	}
	if len(unusedValues) >= 5 {
		unused = median(unusedValues)
		unusedOK = true
	}
	if hasForecast && len(ratios) >= 5 {
		sort.Slice(ratios, func(i, j int) bool { return ratioLess(ratios[i], ratios[j]) })
		i := (9*len(ratios) - 1) / 10
		r := ratios[i]
		cpu = uint64(r.cpu / r.elapsed)
		if r.cpu%r.elapsed != 0 {
			cpu++
		}
		cpuOK = true
	}
	return cpu, cpuOK, unused, unusedOK
}

func ratioLess(a, b cpuRatio) bool {
	ahi, alo := bits.Mul64(uint64(a.cpu), uint64(b.elapsed))
	bhi, blo := bits.Mul64(uint64(b.cpu), uint64(a.elapsed))
	if ahi != bhi {
		return ahi < bhi
	}
	return alo < blo
}

func median(values []uint64) uint64 {
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	mid := len(values) / 2
	if len(values)%2 == 1 {
		return values[mid]
	}
	a, b := values[mid-1], values[mid]
	return a/2 + b/2 + (a%2+b%2)/2
}

func writeHistoricalNumbers(w io.Writer, cpu uint64, cpuOK bool, unused uint64, unusedOK bool) {
	if cpuOK {
		fmt.Fprintf(w, "  cpu suggestion: %d (historical ceil p90 CPU time/elapsed)\n", cpu)
	}
	if unusedOK {
		if unused%(1<<20) == 0 {
			fmt.Fprintf(w, "  unused reservation: %d MiB (%d bytes median, historical)\n", unused>>20, unused)
		} else {
			fmt.Fprintf(w, "  unused reservation: %s (%d bytes median, historical)\n", scope.Size(unused), unused)
		}
	}
}

func estimateAdvice(f estimate.Forecast, cache string) string {
	run := "hobb run --cache " + cache + " --mem <size> --learn -- <command>"
	capNote := "; --mem also caps the job unless you set a higher --max"
	if f.Reserve > 0 {
		return "run with: " + run + capNote
	}
	if strings.HasPrefix(f.Reason, "missing evidence") {
		return "not enough history yet; record runs with: " + run + capNote
	}
	return "no reservation suggested; record more runs with: " + run + capNote
}
