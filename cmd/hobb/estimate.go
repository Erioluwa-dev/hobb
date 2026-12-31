package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

type estimateReport struct {
	Count        int    `json:"count"`
	LowBytes     uint64 `json:"low_bytes"`
	HighBytes    uint64 `json:"high_bytes"`
	ReserveBytes uint64 `json:"reserve_bytes"`
	ReserveMiB   uint64 `json:"reserve_mib,omitempty"`
	Reason       string `json:"reason"`
	Advice       string `json:"advice,omitempty"`
}

func estimateCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("estimate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit JSON with byte counts")
	cache := fs.String("cache", "unknown", "cache state the command runs with: unknown, cold or warm")
	if err := fs.Parse(args); err != nil {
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
	advice := estimateAdvice(f, *cache)
	if *asJSON {
		reserveMiB := uint64(0)
		if f.Reserve > 0 {
			reserveMiB = f.Reserve >> 20
		}
		return writeJSON(stdout, stderr, estimateReport{
			Count:        f.Count,
			LowBytes:     f.Low,
			HighBytes:    f.High,
			ReserveBytes: f.Reserve,
			ReserveMiB:   reserveMiB,
			Reason:       f.Reason,
			Advice:       advice,
		})
	}
	fmt.Fprintf(stdout, "estimate (cache %s)\n", *cache)
	fmt.Fprintf(stdout, "  count: %d\n", f.Count)
	if f.Reserve == 0 {
		fmt.Fprintf(stdout, "  %s\n", f.Reason)
		fmt.Fprintf(stdout, "  %s\n", advice)
		return 0
	}
	if f.Low == f.High {
		fmt.Fprintf(stdout, "  peak: %s\n", scope.Size(f.Low))
	} else {
		fmt.Fprintf(stdout, "  peak: %s to %s\n", scope.Size(f.Low), scope.Size(f.High))
	}
	fmt.Fprintf(stdout, "  reserve: %d MiB (advisory reservation, not a hard cap; use --max for a hard cap)\n", f.Reserve>>20)
	fmt.Fprintf(stdout, "  %s\n", f.Reason)
	fmt.Fprintf(stdout, "  %s\n", advice)
	return 0
}

func estimateAdvice(f estimate.Forecast, cache string) string {
	run := "hobb run --cache " + cache + " --mem <size> --learn -- <command>"
	capNote := "; reservation is advisory, not a hard cap, and --max <size> sets the hard cap"
	if f.Reserve > 0 {
		return "run with: " + run + capNote
	}
	if strings.HasPrefix(f.Reason, "missing evidence") {
		return "not enough history yet; record runs with: " + run + capNote
	}
	return "no reservation suggested; record more runs with: " + run + capNote
}
