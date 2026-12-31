package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/estimate"
)

func recordEstimateSamples(t *testing.T, dir, cache string, samples []estimate.Sample) {
	t.Helper()
	key, err := estimate.Key(dir, []string{"go", "test", "./..."}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		if err := estimate.Record(key, s); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEstimateReportsHistoricalCPUSuggestionAndUnusedReservation(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)

	const mib = uint64(1 << 20)
	peak := 100 * mib
	reservedMiB := []uint64{80, 150, 200, 250, 300, 350, 400, 450, 500, 550}
	samples := make([]estimate.Sample, 0, len(reservedMiB))
	for i, r := range reservedMiB {
		samples = append(samples, estimate.Sample{
			Peak:     peak,
			Reserved: r * mib,
			Cap:      4 * 1024 * mib,
			CPU:      time.Duration(i*10+11) * 100 * time.Millisecond,
			Elapsed:  time.Second,
			Success:  true,
		})
	}
	recordEstimateSamples(t, dir, "warm", samples)

	var out, errs bytes.Buffer
	if code := estimateCmd([]string{"--json", "--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON %q: %v", out.String(), err)
	}
	if got["cpu_suggestion"] != float64(10) {
		t.Errorf("cpu_suggestion = %v, want 10 (ceil p90 CPU time/elapsed)", got["cpu_suggestion"])
	}
	if got["unused_reservation_bytes"] != float64(225*mib) {
		t.Errorf("unused_reservation_bytes = %v, want %d", got["unused_reservation_bytes"], 225*mib)
	}

	out.Reset()
	errs.Reset()
	if code := estimateCmd([]string{"--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	said := out.String()
	for _, want := range []string{"cpu suggestion: 10", "unused reservation: 225 MiB"} {
		if !contains(said, want) {
			t.Errorf("output %q does not mention %q", said, want)
		}
	}
}

func contains(s, sub string) bool {
	return bytes.Contains([]byte(s), []byte(sub))
}

func TestEstimateSuppressesHistoricalMetricsWithoutEnoughValidMeasurements(t *testing.T) {
	const mib = uint64(1 << 20)
	valid := func() estimate.Sample {
		return estimate.Sample{
			Peak:     100 * mib,
			Reserved: 200 * mib,
			Cap:      400 * mib,
			CPU:      2 * time.Second,
			Elapsed:  time.Second,
			Success:  true,
		}
	}

	t.Run("fewer than five valid", func(t *testing.T) {
		t.Setenv("HOBB_HOME", t.TempDir())
		dir := t.TempDir()
		t.Chdir(dir)
		bad := valid()
		bad.Elapsed = 0
		recordEstimateSamples(t, dir, "warm", []estimate.Sample{valid(), valid(), valid(), valid(), bad})

		var out, errs bytes.Buffer
		if code := estimateCmd([]string{"--json", "--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, errs.String())
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got["cpu_suggestion"] != float64(0) {
			t.Errorf("cpu_suggestion = %v, want 0", got["cpu_suggestion"])
		}
		if got["has_usage_history"] != false {
			t.Fatal("missing history must be distinct from zero unused bytes")
		}
		if got["unused_reservation_bytes"] != float64(0) {
			t.Errorf("unused_reservation_bytes = %v, want 0", got["unused_reservation_bytes"])
		}

		out.Reset()
		errs.Reset()
		if code := estimateCmd([]string{"--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, errs.String())
		}
		if contains(out.String(), "cpu suggestion") || contains(out.String(), "unused reservation") {
			t.Errorf("text shows metrics without enough valid samples: %q", out.String())
		}
	})

	t.Run("no memory forecast suppresses cpu suggestion", func(t *testing.T) {
		t.Setenv("HOBB_HOME", t.TempDir())
		dir := t.TempDir()
		t.Chdir(dir)
		samples := make([]estimate.Sample, 5)
		for i := range samples {
			samples[i] = valid()
			if i%2 == 0 {
				samples[i].Peak = 64 * mib
			} else {
				samples[i].Peak = 180 * mib
			}
		}
		recordEstimateSamples(t, dir, "warm", samples)

		var out, errs bytes.Buffer
		if code := estimateCmd([]string{"--json", "--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, errs.String())
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got["reserve_bytes"] != float64(0) {
			t.Fatalf("reserve_bytes = %v, want 0 (no forecast)", got["reserve_bytes"])
		}
		if got["cpu_suggestion"] != float64(0) {
			t.Errorf("cpu_suggestion = %v, want 0 without a forecast", got["cpu_suggestion"])
		}

		out.Reset()
		errs.Reset()
		if code := estimateCmd([]string{"--cache", "warm", "--", "go", "test", "./..."}, &out, &errs); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, errs.String())
		}
		if contains(out.String(), "cpu suggestion") {
			t.Errorf("text shows cpu suggestion without a forecast: %q", out.String())
		}
	})
}

func TestEstimateHelpExplainsHistoricalNumbers(t *testing.T) {
	var out, errs bytes.Buffer
	if code := estimateCmd([]string{"--help"}, &out, &errs); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
	said := out.String()
	for _, want := range []string{"p90", "ceil", "CPU time", "elapsed", "median", "unused", "reserved", "peak", "5"} {
		if !contains(said, want) {
			t.Errorf("help %q does not mention %q", said, want)
		}
	}
}
