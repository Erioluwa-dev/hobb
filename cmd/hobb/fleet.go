package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/fleet"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const (
	maxFleetSnapshots = 128
	maxFleetLine      = 1 << 20
)

var (
	fleetBudget = func() (scope.Budget, error) { return scope.New().Budget(scope.Look) }
	fleetGPU    = fleet.GPUAvailable
	fleetDisk   = fleet.DiskRate
	fleetNow    = time.Now
	fleetChoose = fleet.Choose
)

func fleetCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "fleet takes snapshot or choose")
		return 2
	}
	switch args[0] {
	case "snapshot":
		return fleetSnapshot(args[1:], stdout, stderr)
	case "choose":
		return fleetChooseCmd(args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown fleet command %q\n", args[0])
		return 2
	}
}

func fleetSnapshot(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fleet snapshot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "name of this host")
	gpu := fs.Bool("gpu", false, "include free GPU memory")
	disk := fs.Bool("disk", false, "include disk throughput")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *host == "" {
		fmt.Fprintln(stderr, "fleet snapshot takes --host <name>, and may take --gpu and --disk")
		return 2
	}
	if err := fleet.ValidateHost(*host); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	b, err := fleetBudget()
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	s := fleet.Snapshot{
		Host:    *host,
		At:      fleetNow(),
		Memory:  b.Memory,
		Total:   b.Total,
		Cores:   b.Cores,
		CPUs:    b.CPUs,
		Waiting: len(b.Waiting),
	}
	if *gpu {
		s.GPUFree = fleetGPU()
	}
	if *disk {
		s.DiskRead, s.DiskWrite = fleetDisk()
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 1
	}
	return 0
}

func fleetChooseCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fleet choose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	memText := fs.String("mem", "", "memory needed, such as 1G or 800M")
	cores := fs.Int("cpus", 0, "cores needed")
	gpuText := fs.String("gpu-mem", "", "GPU memory needed, such as 1G")
	asJSON := fs.Bool("json", false, "emit the host as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *memText == "" || *cores < 1 {
		fmt.Fprintln(stderr, "fleet choose takes --mem <size> --cpus <n>, and may take --gpu-mem <size> and --json")
		return 2
	}
	memory, err := parseSize(*memText)
	if err != nil {
		fmt.Fprintf(stderr, "hobb fleet choose: %v\n", err)
		return 2
	}
	var gpu uint64
	if *gpuText != "" {
		if gpu, err = parseSize(*gpuText); err != nil {
			fmt.Fprintf(stderr, "hobb fleet choose: %v\n", err)
			return 2
		}
	}
	snaps, err := readFleetSnapshots(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "hobb fleet choose: %v\n", err)
		return 2
	}
	host, skipped, err := fleetChoose(snaps, fleetNow(), memory, *cores, gpu)
	if err != nil {
		fmt.Fprintf(stderr, "hobb: %v\n", err)
		return 2
	}
	for _, s := range skipped {
		switch s.Reason {
		case fleet.SkipClockAhead:
			fmt.Fprintf(stderr, "hobb: skipped %s: its clock is %ds ahead of this machine\n", s.Host, int64(s.Offset/time.Second))
		case fleet.SkipTooOld:
			fmt.Fprintf(stderr, "hobb: skipped %s: its snapshot is %ds old, over the 30s limit (or its clock is behind)\n", s.Host, int64(s.Offset/time.Second))
		}
	}
	if host == "" {
		fmt.Fprintln(stderr, "hobb: no host fits")
		return exitNoRoom
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(struct {
			Host string `json:"host"`
		}{host}); err != nil {
			fmt.Fprintf(stderr, "hobb: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(stdout, host)
	return 0
}

var errFleetLineTooLong = errors.New("snapshot line is too long")

func readFleetSnapshots(stdin io.Reader) ([]fleet.Snapshot, error) {
	if stdin == nil {
		return nil, errors.New("no snapshot input")
	}
	r := bufio.NewReaderSize(stdin, 64<<10)
	var snaps []fleet.Snapshot
	for lineNo := 1; ; lineNo++ {
		line, err := readFleetLine(r)
		if errors.Is(err, io.EOF) && len(line) == 0 {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(snaps) >= maxFleetSnapshots {
			return nil, fmt.Errorf("more than %d snapshots", maxFleetSnapshots)
		}
		s, derr := fleet.Decode(line)
		if derr != nil {
			return nil, fmt.Errorf("snapshot line %d: %w", lineNo, derr)
		}
		snaps = append(snaps, s)
		if errors.Is(err, io.EOF) {
			break
		}
	}
	if len(snaps) == 0 {
		return nil, errors.New("no snapshots on stdin")
	}
	return snaps, nil
}

func readFleetLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > maxFleetLine {
			return nil, errFleetLineTooLong
		}
		line = append(line, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte("\n")), err
	}
}
