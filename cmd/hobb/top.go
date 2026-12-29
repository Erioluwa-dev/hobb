package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/top"
	"github.com/Erioluwa-dev/hobb/internal/top/source"
)

func topCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("top", flag.ContinueOnError)
	fs.SetOutput(stderr)
	interval := fs.Duration("interval", 2*time.Second, "refresh interval")
	once := fs.Bool("once", false, "print one frame")
	noColor := fs.Bool("no-color", false, "disable color")
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 0 || *interval < time.Second {
		fmt.Fprintln(stderr, "top: interval must be at least 1s and no arguments are allowed")
		return 2
	}
	if err := top.Run(context.Background(), source.New(nil), top.Options{Interval: *interval, Once: *once, NoColor: *noColor, Output: stdout}); err != nil {
		fmt.Fprintf(stderr, "hobb top: %v\n", err)
		return 1
	}
	return 0
}
