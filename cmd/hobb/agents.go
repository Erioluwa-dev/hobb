package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

func agentsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agents", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	idle := fs.Duration("idle", 3*time.Hour, "quiet time after which a session counts as unused")
	sample := fs.Duration("sample", 200*time.Millisecond, "how long to measure CPU; 0 skips it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	r, err := activity.Take(*sample, *idle, warnTo(stderr))
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(r)
	} else {
		err = activity.Table(stdout, r)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}
