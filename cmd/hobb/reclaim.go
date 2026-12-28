package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/Erioluwa-dev/hobb/internal/reclaim"
)

// takeReclaim is replaceable so that tests do not read this machine.
var takeReclaim = reclaim.Take

func reclaimCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reclaim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON with raw byte counts")
	minText := fs.String("min", "1MB", "leave out items smaller than this (0 shows all)")
	paths, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	min, err := reclaim.ParseSize(*minText)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 2
	}
	r, err := takeReclaim(paths, warnTo(stderr))
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	r = r.Min(min)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(r)
	} else {
		err = reclaim.Text(stdout, r)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}
