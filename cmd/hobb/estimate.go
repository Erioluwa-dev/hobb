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
	Reason       string `json:"reason"`
	Advice       string `json:"advice,omitempty"`
}

func estimateCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("estimate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON with byte counts")
	cache := fs.String("cache", "unknown", "cache state the command runs with: unknown, cold or warm")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "hobb estimate: no command; write hobb estimate [--json] [--cache unknown|cold|warm] -- <command>")
		return 2
	}
	switch *cache {
	case "unknown", "cold", "warm":
	default:
		fmt.Fprintf(stderr, "hobb estimate: --cache must be unknown, cold or warm, not %q\n", *cache)
		return 2
	}
	cmdArgs := fs.Args()
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "hobb estimate: %v\n", err)
		return 1
	}
	key, err := estimate.Key(dir, cmdArgs, *cache)
	if err != nil {
		fmt.Fprintf(stderr, "hobb estimate: %v\n", err)
		return 2
	}
	samples, err := estimate.Load(key)
	if err != nil {
		fmt.Fprintf(stderr, "hobb estimate: %v\n", err)
		return 1
	}
	f := estimate.Predict(samples)
	cmd := strings.Join(cmdArgs, " ")
	advice := estimateAdvice(f, cmd)
	if *asJSON {
		return writeJSON(stdout, stderr, estimateReport{
			Count:        f.Count,
			LowBytes:     f.Low,
			HighBytes:    f.High,
			ReserveBytes: f.Reserve,
			Reason:       f.Reason,
			Advice:       advice,
		})
	}
	fmt.Fprintf(stdout, "estimate for %s (cache %s)\n", cmd, *cache)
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
	fmt.Fprintf(stdout, "  reserve: %s\n", scope.Size(f.Reserve))
	fmt.Fprintf(stdout, "  %s\n", f.Reason)
	return 0
}

func estimateAdvice(f estimate.Forecast, cmd string) string {
	if f.Reserve > 0 {
		return ""
	}
	if strings.HasPrefix(f.Reason, "missing evidence") {
		return "not enough history yet; record runs with: hobb run --learn -- " + cmd
	}
	return "no reservation suggested; record more runs with: hobb run --learn -- " + cmd
}
