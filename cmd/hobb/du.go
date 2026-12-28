package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/Erioluwa-dev/hobb/internal/app"
	"github.com/Erioluwa-dev/hobb/internal/disk"
)

func duCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("du", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit JSON with raw byte counts")
	// flag stops at the first positional argument; looping lets --json follow
	// the paths as the usage line shows.
	var paths []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		paths = append(paths, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	warn := func(s string) { fmt.Fprintf(stderr, "warning: %s\n", s) }
	rep, err := app.Du(paths, warn)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}

	if *asJSON {
		err = disk.JSON(stdout, rep)
	} else {
		err = disk.Table(stdout, rep)
	}
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}
