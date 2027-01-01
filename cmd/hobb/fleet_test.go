package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/fleet"
	"github.com/Erioluwa-dev/hobb/internal/scope"
)

type fleetFixture struct {
	now  time.Time
	b    scope.Budget
	berr error
	gpu  *uint64
	disk struct{ read, write *uint64 }
	// calls counts probes
	gpuCalls, diskCalls, budgetCalls int
	chosen                           struct {
		in     []fleet.Snapshot
		now    time.Time
		memory uint64
		cpus   int
		gpu    uint64
	}
	chooseResult  string
	chooseSkipped []fleet.Skipped
	chooseErr     error
	chooseCalls   int
}

func newFleetFixture(t *testing.T) *fleetFixture {
	t.Helper()
	f := &fleetFixture{
		now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC),
		b: scope.Budget{
			Memory: 3 << 30, Total: 8 << 30, Cores: 5, CPUs: 8,
			Holding: []scope.Use{{Session: "session-secret", Agent: "agent-secret", Label: "secret-job", Memory: 1 << 30}},
			Waiting: []scope.Use{{Session: "wait-session", Agent: "wait-agent", Label: "wait-job", Memory: 2 << 30}},
		},
	}
	oldBudget, oldNow := fleetBudget, fleetNow
	oldGPU, oldDisk := fleetGPU, fleetDisk
	oldChoose := fleetChoose
	t.Cleanup(func() {
		fleetBudget, fleetNow = oldBudget, oldNow
		fleetGPU, fleetDisk = oldGPU, oldDisk
		fleetChoose = oldChoose
	})
	fleetBudget = func() (scope.Budget, error) {
		f.budgetCalls++
		return f.b, f.berr
	}
	fleetNow = func() time.Time { return f.now }
	fleetGPU = func() *uint64 {
		f.gpuCalls++
		return f.gpu
	}
	fleetDisk = func() (*uint64, *uint64) {
		f.diskCalls++
		return f.disk.read, f.disk.write
	}
	fleetChoose = func(in []fleet.Snapshot, now time.Time, memory uint64, cpus int, gpu uint64) (string, []fleet.Skipped, error) {
		f.chooseCalls++
		f.chosen.in = append([]fleet.Snapshot(nil), in...)
		f.chosen.now, f.chosen.memory, f.chosen.cpus, f.chosen.gpu = now, memory, cpus, gpu
		return f.chooseResult, f.chooseSkipped, f.chooseErr
	}
	return f
}

func ptr64(v uint64) *uint64 { return &v }

func TestFleetSnapshotPrintsBudgetAndOmitsSessionMetadata(t *testing.T) {
	f := newFleetFixture(t)
	var out, errs bytes.Buffer
	code := run([]string{"fleet", "snapshot", "--host", "node-a"}, &out, &errs)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
	text := out.String()
	if strings.Count(text, "\n") != 1 {
		t.Fatalf("want one JSON line, got %q", text)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("bad JSON %q: %v", text, err)
	}
	want := map[string]any{
		"host":               "node-a",
		"at":                 f.now.Format(time.RFC3339Nano),
		"memory_free_bytes":  float64(3 << 30),
		"memory_total_bytes": float64(8 << 30),
		"cpus_free":          float64(5),
		"cpus":               float64(8),
		"waiting":            float64(1),
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %v want %v", k, got[k], w)
		}
	}
	if f.budgetCalls != 1 || f.gpuCalls != 0 || f.diskCalls != 0 {
		t.Errorf("calls budget=%d gpu=%d disk=%d", f.budgetCalls, f.gpuCalls, f.diskCalls)
	}
	for _, leak := range []string{"session-secret", "agent-secret", "secret-job", "wait-session", "wait-agent", "wait-job", "holding", "waiting_list"} {
		if strings.Contains(text, leak) {
			t.Errorf("snapshot leaked session metadata %q: %s", leak, text)
		}
	}
	if _, ok := got["holding"]; ok {
		t.Errorf("snapshot included holding: %s", text)
	}
}

func TestFleetSnapshotOptInProbes(t *testing.T) {
	f := newFleetFixture(t)
	f.gpu = ptr64(4 << 30)
	f.disk.read, f.disk.write = ptr64(100), ptr64(200)
	for name, c := range map[string]struct {
		args []string
		gpu  int
		disk int
	}{
		"gpu only":  {[]string{"--gpu"}, 1, 0},
		"disk only": {[]string{"--disk"}, 0, 1},
		"both":      {[]string{"--gpu", "--disk"}, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f.gpuCalls, f.diskCalls = 0, 0
			var out, errs bytes.Buffer
			args := append([]string{"fleet", "snapshot", "--host", "node-a"}, c.args...)
			if code := run(args, &out, &errs); code != 0 {
				t.Fatalf("code %d stderr %q", code, errs.String())
			}
			if f.gpuCalls != c.gpu || f.diskCalls != c.disk {
				t.Fatalf("calls gpu=%d disk=%d want %d %d", f.gpuCalls, f.diskCalls, c.gpu, c.disk)
			}
			var got fleet.Snapshot
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("bad JSON: %v", err)
			}
			if c.gpu == 1 && (got.GPUFree == nil || *got.GPUFree != *f.gpu) {
				t.Errorf("gpu = %v want %d", got.GPUFree, *f.gpu)
			}
			if c.disk == 1 && (got.DiskRead == nil || *got.DiskRead != 100 || got.DiskWrite == nil || *got.DiskWrite != 200) {
				t.Errorf("disk = %v %v want 100 200", got.DiskRead, got.DiskWrite)
			}
		})
	}
}

func TestFleetSnapshotRejectsBadArgumentsAndBudgetFailure(t *testing.T) {
	f := newFleetFixture(t)
	for name, args := range map[string][]string{
		"missing host": {"fleet", "snapshot"},
		"empty host":   {"fleet", "snapshot", "--host", ""},
		"invalid host": {"fleet", "snapshot", "--host=-oBad"},
		"extra arg":    {"fleet", "snapshot", "--host", "node-a", "extra"},
		"bad flag":     {"fleet", "snapshot", "--host", "node-a", "--nope"},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := run(args, &out, &errs); code != 2 {
				t.Fatalf("code %d want 2; stderr %q", code, errs.String())
			}
		})
	}
	f.berr = errors.New("no manager")
	var out, errs bytes.Buffer
	if code := run([]string{"fleet", "snapshot", "--host", "node-a"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "no manager") {
		t.Fatalf("code %d stderr %q, want 1 with error", code, errs.String())
	}
}

func TestFleetSnapshotMapsBudgetFieldsFromScope(t *testing.T) {
	f := newFleetFixture(t)
	f.b = scope.Budget{Memory: 111, Total: 222, Cores: 7, CPUs: 9, Waiting: make([]scope.Use, 3)}
	var out, errs bytes.Buffer
	if code := fleetCmd([]string{"snapshot", "--host", "n"}, nil, &out, &errs); code != 0 {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
	var got fleet.Snapshot
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Memory != 111 || got.Total != 222 || got.Cores != 7 || got.CPUs != 9 || got.Waiting != 3 {
		t.Fatalf("got %+v", got)
	}
}

func snapshotLine(host string, at time.Time, mem, total uint64, cores, cpus, waiting int) string {
	b, _ := json.Marshal(map[string]any{
		"host": host, "at": at.Format(time.RFC3339Nano),
		"memory_free_bytes": mem, "memory_total_bytes": total,
		"cpus_free": cores, "cpus": cpus, "waiting": waiting,
	})
	return string(b)
}

func TestFleetChoosePlainAndJSONOutput(t *testing.T) {
	f := newFleetFixture(t)
	f.chooseResult = "node-b"
	input := snapshotLine("node-a", f.now.Add(-time.Second), 4<<30, 8<<30, 4, 8, 0) + "\n" +
		snapshotLine("node-b", f.now.Add(-time.Second), 2<<30, 8<<30, 2, 8, 0) + "\n"
	var out, errs bytes.Buffer
	code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "2"}, strings.NewReader(input), &out, &errs)
	if code != 0 || out.String() != "node-b\n" {
		t.Fatalf("code %d out %q stderr %q", code, out.String(), errs.String())
	}
	if f.chooseCalls != 1 || len(f.chosen.in) != 2 || f.chosen.memory != 1<<30 || f.chosen.cpus != 2 || f.chosen.gpu != 0 {
		t.Fatalf("Choose called with %+v", f.chosen)
	}
	if !f.chosen.now.Equal(f.now) {
		t.Errorf("now = %v want %v", f.chosen.now, f.now)
	}

	out.Reset()
	errs.Reset()
	code = fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "2", "--json"}, strings.NewReader(input), &out, &errs)
	if code != 0 {
		t.Fatalf("json code %d stderr %q", code, errs.String())
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("want one JSON line, got %q", out.String())
	}
	var decoded struct{ Host string }
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.Host != "node-b" {
		t.Fatalf("json %q err %v", out.String(), err)
	}
}

func TestFleetChooseNoFitExits75(t *testing.T) {
	f := newFleetFixture(t)
	f.chooseResult = ""
	input := snapshotLine("node-a", f.now, 1<<20, 8<<30, 1, 8, 0) + "\n"
	var out, errs bytes.Buffer
	code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "1"}, strings.NewReader(input), &out, &errs)
	if code != 75 {
		t.Fatalf("code %d want 75; stderr %q", code, errs.String())
	}
	if out.Len() != 0 {
		t.Fatalf("no-fit wrote stdout %q", out.String())
	}
}

func TestFleetChooseParsesSizesAndCpuFlag(t *testing.T) {
	f := newFleetFixture(t)
	f.chooseResult = "node-a"
	input := snapshotLine("node-a", f.now, 8<<30, 16<<30, 8, 16, 0)
	var out, errs bytes.Buffer
	code := fleetCmd([]string{"choose", "--mem", "1.5G", "--cpus", "3", "--gpu-mem", "2G"}, strings.NewReader(input), &out, &errs)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
	if f.chosen.memory != uint64(1.5*float64(1<<30)) || f.chosen.cpus != 3 || f.chosen.gpu != 2<<30 {
		t.Fatalf("memory=%d cpus=%d gpu=%d", f.chosen.memory, f.chosen.cpus, f.chosen.gpu)
	}
}

func TestFleetChooseRejectsBadArgumentsAndInput(t *testing.T) {
	f := newFleetFixture(t)
	good := snapshotLine("node-a", f.now, 8<<30, 16<<30, 8, 16, 0)
	badArgs := map[string][]string{
		"missing mem":      {"choose", "--cpus", "1"},
		"missing cpus":     {"choose", "--mem", "1G"},
		"zero cpus":        {"choose", "--mem", "1G", "--cpus", "0"},
		"bad mem":          {"choose", "--mem", "lots", "--cpus", "1"},
		"bad gpu":          {"choose", "--mem", "1G", "--cpus", "1", "--gpu-mem", "nope"},
		"extra positional": {"choose", "--mem", "1G", "--cpus", "1", "node"},
		"bad flag":         {"choose", "--mem", "1G", "--cpus", "1", "--nope"},
	}
	for name, args := range badArgs {
		t.Run(name, func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := fleetCmd(args, strings.NewReader(good), &out, &errs); code != 2 {
				t.Fatalf("code %d want 2; stderr %q", code, errs.String())
			}
			if f.chooseCalls != 0 {
				t.Fatal("Choose called despite bad arguments")
			}
		})
	}

	tooLong := `{"host":"node-a"}` + strings.Repeat(" ", 1<<20) + "\n"
	tooMany := strings.Repeat(good+"\n", 129)
	badInput := map[string]string{
		"empty":          "",
		"blank line":     good + "\n\n" + good + "\n",
		"malformed json": "{\"host\":\n",
		"trailing junk":  good + " garbage\n",
		"two objects":    good + " " + good + "\n",
		"not an object":  "[1,2,3]\n",
		"unknown field":  strings.TrimSuffix(good, "}") + `,"extra":1}` + "\n",
		"line too long":  tooLong,
		"too many lines": tooMany,
	}
	for name, input := range badInput {
		t.Run(name, func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "1"}, strings.NewReader(input), &out, &errs); code != 2 {
				t.Fatalf("code %d want 2; stderr %q", code, errs.String())
			}
		})
	}
}

func TestFleetChoosePropagatesErrorsAndAcceptsFinalLineWithoutNewline(t *testing.T) {
	f := newFleetFixture(t)
	f.chooseErr = errors.New("bad fleet")
	var out, errs bytes.Buffer
	input := snapshotLine("node-a", f.now, 8<<30, 16<<30, 8, 16, 0)
	code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "1"}, strings.NewReader(input), &out, &errs)
	if code == 0 || code == 75 || !strings.Contains(errs.String(), "bad fleet") {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
	if len(f.chosen.in) != 1 || f.chosen.in[0].Host != "node-a" || !reflect.DeepEqual(f.chosen.in[0].At.UTC(), f.now) {
		t.Fatalf("unexpected snapshot: %+v", f.chosen.in)
	}
}

func TestFleetChooseUsesRealChooseForFitAndNoFit(t *testing.T) {
	f := newFleetFixture(t)
	fleetChoose = fleet.Choose
	a := snapshotLine("node-a", f.now.Add(-time.Second), 1<<30, 8<<30, 1, 8, 0)
	b := snapshotLine("node-b", f.now.Add(-time.Second), 4<<30, 8<<30, 4, 8, 0)
	waiting := snapshotLine("node-c", f.now.Add(-time.Second), 64<<30, 128<<30, 64, 128, 1)
	input := a + "\n" + b + "\n" + waiting + "\n"
	var out, errs bytes.Buffer
	if code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "1"}, strings.NewReader(input), &out, &errs); code != 0 {
		t.Fatalf("fit code %d stderr %q", code, errs.String())
	}
	if got := strings.TrimSpace(out.String()); got != "node-b" {
		t.Fatalf("host %q want node-b", got)
	}
	out.Reset()
	errs.Reset()
	if code := fleetCmd([]string{"choose", "--mem", "8G", "--cpus", "1"}, strings.NewReader(input), &out, &errs); code != 75 {
		t.Fatalf("no fit code %d stderr %q", code, errs.String())
	}
}

func TestFleetUnknownSubcommand(t *testing.T) {
	var out, errs bytes.Buffer
	if code := run([]string{"fleet"}, &out, &errs); code != 2 {
		t.Fatalf("code %d want 2", code)
	}
	if code := run([]string{"fleet", "nope"}, &out, &errs); code != 2 {
		t.Fatalf("code %d want 2", code)
	}
}

func TestFleetChooseAccepts128Snapshots(t *testing.T) {
	f := newFleetFixture(t)
	f.chooseResult = "node-0"
	var b strings.Builder
	for i := 0; i < 128; i++ {
		fmt.Fprintln(&b, snapshotLine(fmt.Sprintf("node-%d", i), f.now, 8<<30, 16<<30, 8, 16, 0))
	}
	var out, errs bytes.Buffer
	if code := fleetCmd([]string{"choose", "--mem", "1G", "--cpus", "1"}, strings.NewReader(b.String()), &out, &errs); code != 0 {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
	if f.chooseCalls != 1 || len(f.chosen.in) != 128 {
		t.Fatalf("Choose saw %d snapshots", len(f.chosen.in))
	}
}

func runRealChoose(t *testing.T, f *fleetFixture, input string, extra ...string) (int, string, string) {
	t.Helper()
	fleetChoose = fleet.Choose
	var out, errs bytes.Buffer
	args := append([]string{"choose", "--mem", "1G", "--cpus", "1"}, extra...)
	code := fleetCmd(args, strings.NewReader(input), &out, &errs)
	return code, out.String(), errs.String()
}

func TestFleetChooseSkipsFastClockAndUsesGoodHost(t *testing.T) {
	f := newFleetFixture(t)
	a := snapshotLine("a", f.now.Add(-time.Second), 2<<30, 8<<30, 2, 8, 0)
	b := snapshotLine("b", f.now.Add(3*time.Second), 6<<30, 8<<30, 6, 8, 0)
	input := a + "\n" + b + "\n"
	code, out, errs := runRealChoose(t, f, input)
	if code != 0 || out != "a\n" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
	if errs != "hobb: skipped b: its clock is 3s ahead of this machine\n" {
		t.Fatalf("stderr %q", errs)
	}
	code, out, errs = runRealChoose(t, f, input, "--json")
	if code != 0 || out != "{\"host\":\"a\"}\n" {
		t.Fatalf("json code %d out %q stderr %q", code, out, errs)
	}
	if !strings.Contains(errs, "skipped b: its clock is 3s ahead") {
		t.Fatalf("json stderr %q", errs)
	}
}

func TestFleetChooseSkipsStaleHostAndUsesGoodHost(t *testing.T) {
	f := newFleetFixture(t)
	a := snapshotLine("a", f.now.Add(-31*time.Second), 6<<30, 8<<30, 6, 8, 0)
	b := snapshotLine("b", f.now, 2<<30, 8<<30, 2, 8, 0)
	code, out, errs := runRealChoose(t, f, a+"\n"+b+"\n")
	if code != 0 || out != "b\n" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
	want := "hobb: skipped a: its snapshot is 31s old, over the 30s limit (or its clock is behind)\n"
	if errs != want {
		t.Fatalf("stderr %q", errs)
	}
}

func TestFleetChooseOnlyFastHostExits75WithWarning(t *testing.T) {
	f := newFleetFixture(t)
	b := snapshotLine("b", f.now.Add(3*time.Second), 6<<30, 8<<30, 6, 8, 0)
	code, out, errs := runRealChoose(t, f, b+"\n")
	if code != 75 || out != "" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
	skip := strings.Index(errs, "skipped b: its clock is 3s ahead")
	fit := strings.Index(errs, "no host fits")
	if skip < 0 || fit < skip {
		t.Fatalf("stderr %q", errs)
	}
}

func TestFleetChooseClockBoundariesAreAccepted(t *testing.T) {
	f := newFleetFixture(t)
	a := snapshotLine("a", f.now.Add(2*time.Second), 2<<30, 8<<30, 2, 8, 0)
	b := snapshotLine("b", f.now.Add(-30*time.Second), 1<<30, 8<<30, 1, 8, 0)
	code, out, errs := runRealChoose(t, f, a+"\n"+b+"\n")
	if code != 0 || out != "a\n" || errs != "" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
}

func TestFleetChooseDuplicateWithSkippedCopyExits2(t *testing.T) {
	f := newFleetFixture(t)
	a := snapshotLine("a", f.now, 2<<30, 8<<30, 2, 8, 0)
	fast := snapshotLine("a", f.now.Add(10*time.Second), 2<<30, 8<<30, 2, 8, 0)
	code, out, errs := runRealChoose(t, f, a+"\n"+fast+"\n")
	if code != 2 || out != "" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
}

func TestFleetChooseInvalidNumbersOnFastHostExits2(t *testing.T) {
	f := newFleetFixture(t)
	a := snapshotLine("a", f.now, 2<<30, 8<<30, 2, 8, 0)
	bad := snapshotLine("b", f.now.Add(10*time.Second), 9<<30, 8<<30, 2, 8, 0)
	code, out, errs := runRealChoose(t, f, a+"\n"+bad+"\n")
	if code != 2 || out != "" {
		t.Fatalf("code %d out %q stderr %q", code, out, errs)
	}
}
