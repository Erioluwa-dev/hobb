package estimate

import (
	"strings"
	"testing"
)

const testPage = uint64(4096)

func atLimit(peak, limit uint64) Sample {
	return Sample{Peak: peak, Cap: limit, Success: true}
}

func TestPredictFiveAtLimitRunsReserveEqualsCap(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(200*mb, 200*mb))
	}
	got := Predict(samples)
	if got.Reserve != 200*mb {
		t.Fatalf("Reserve = %d, want %d (%+v)", got.Reserve, 200*mb, got)
	}
	if got.Low != 200*mb || got.High != 200*mb || got.Count != 5 {
		t.Fatalf("got %+v, want low=high=cap and count 5", got)
	}
	if !strings.Contains(got.Reason, "limit") {
		t.Fatalf("Reason = %q, want mention of the limit", got.Reason)
	}
}

func TestPredictPeakOnePageOverCap(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(200*mb+testPage, 200*mb))
	}
	got := Predict(samples)
	if got.Reserve != 200*mb {
		t.Fatalf("Reserve = %d, want %d (%+v)", got.Reserve, 200*mb, got)
	}
	if got.High != 200*mb+testPage {
		t.Fatalf("High = %d, want observed peak", got.High)
	}
}

func TestPredictAtLimitWithinOneMiBOfCap(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(200*mb-mb, 200*mb))
	}
	if got := Predict(samples); got.Reserve != 200*mb {
		t.Fatalf("Reserve = %d, want %d", got.Reserve, 200*mb)
	}
}

func TestPredictNotAtLimitJustBelowMargin(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(200*mb-mb-1, 200*mb))
	}
	got := Predict(samples)
	if got.Reserve <= 200*mb {
		t.Fatalf("Reserve = %d, want headroom above the cap", got.Reserve)
	}
}

func TestPredictSmallCapAtLimitNoUnderflow(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(mb/2, mb/2))
	}
	got := Predict(samples)
	if got.Reserve != minReserve {
		t.Fatalf("Reserve = %d, want floor %d", got.Reserve, minReserve)
	}
}

func TestPredictMixedAtLimitAndNormal(t *testing.T) {
	samples := []Sample{
		atLimit(200*mb, 200*mb),
		atLimit(200*mb, 200*mb),
		measured(100 * mb),
		measured(104 * mb),
		measured(102 * mb),
	}
	got := Predict(samples)
	// Headroom reserve of 104 MiB is 130 MiB; the cap of 200 MiB is larger.
	if got.Reserve != 200*mb {
		t.Fatalf("Reserve = %d, want %d (%+v)", got.Reserve, 200*mb, got)
	}
	if got.Low != 100*mb || got.High != 200*mb {
		t.Fatalf("Low/High = %d/%d, want observed peaks", got.Low, got.High)
	}
}

func TestPredictMixedNormalHeadroomWins(t *testing.T) {
	samples := []Sample{
		atLimit(64*mb, 64*mb),
		measured(200 * mb),
		measured(210 * mb),
		measured(205 * mb),
		measured(200 * mb),
	}
	got := Predict(samples)
	if got.Reserve != 263*mb { // 210 MiB * 1.25 = 262.5, rounded up
		t.Fatalf("Reserve = %d, want %d (%+v)", got.Reserve, 263*mb, got)
	}
	if strings.Contains(got.Reason, "limit") {
		t.Fatalf("Reason = %q, limit samples did not decide", got.Reason)
	}
}

func TestPredictRangeCheckIgnoresAtLimitSamples(t *testing.T) {
	samples := []Sample{
		measured(100 * mb),
		measured(101 * mb),
		measured(102 * mb),
		atLimit(400*mb, 400*mb),
		atLimit(400*mb, 400*mb),
	}
	got := Predict(samples)
	if got.Reserve == 0 {
		t.Fatalf("got refusal %q, want suggestion", got.Reason)
	}
	if got.Reserve != 400*mb {
		t.Fatalf("Reserve = %d, want %d", got.Reserve, 400*mb)
	}
}

func TestPredictForgetsOutlierOutsideWindow(t *testing.T) {
	samples := []Sample{measured(100 * mb)}
	for i := 0; i < 10; i++ {
		samples = append(samples, measured(400*mb))
	}
	got := Predict(samples)
	if got.Reserve != 500*mb || got.Low != 400*mb || got.Count != predictWindow {
		t.Fatalf("got %+v, want reserve 500 MiB from the latest window", got)
	}
}

func TestPredictRefusesOutlierInsideWindow(t *testing.T) {
	samples := []Sample{measured(100 * mb)}
	for i := 0; i < 9; i++ {
		samples = append(samples, measured(400*mb))
	}
	got := Predict(samples)
	if got.Reserve != 0 || !strings.Contains(got.Reason, "variable demand") {
		t.Fatalf("got %+v, want variable demand refusal", got)
	}
}

func TestPredictWindowSkipsFailedAndCappedSamples(t *testing.T) {
	samples := []Sample{measured(100 * mb)}
	for i := 0; i < 10; i++ {
		samples = append(samples, measured(400*mb))
	}
	// Six failures after the window do not push successes out of it.
	for i := 0; i < 6; i++ {
		samples = append(samples, Sample{Peak: 900 * mb, Success: false})
	}
	got := Predict(samples)
	if got.Reserve != 500*mb {
		t.Fatalf("got %+v, want reserve 500 MiB", got)
	}
}

func TestPredictMissingPeakInsideWindowRefuses(t *testing.T) {
	samples := []Sample{
		measured(100 * mb), measured(100 * mb), measured(100 * mb),
		measured(100 * mb), measured(100 * mb), measured(100 * mb),
		{Peak: 0, Success: true},
		measured(100 * mb),
	}
	got := Predict(samples)
	if got.Reserve != 0 || !strings.Contains(got.Reason, "missing evidence") {
		t.Fatalf("got %+v, want missing evidence refusal", got)
	}
}

func TestPredictMissingPeakOutsideWindowIgnored(t *testing.T) {
	samples := []Sample{{Peak: 0, Success: true}}
	for i := 0; i < 10; i++ {
		samples = append(samples, measured(100*mb))
	}
	got := Predict(samples)
	if got.Reserve != 125*mb {
		t.Fatalf("got %+v, want reserve 125 MiB", got)
	}
}

func TestPredictFewerThanFiveWithAtLimitRuns(t *testing.T) {
	samples := []Sample{
		atLimit(200*mb, 200*mb), atLimit(200*mb, 200*mb),
		atLimit(200*mb, 200*mb), atLimit(200*mb, 200*mb),
	}
	got := Predict(samples)
	if got.Reserve != 0 || got.Count != 4 || !strings.Contains(got.Reason, "at least 5") {
		t.Fatalf("got %+v, want fewer-than-five refusal", got)
	}
}

func TestPredictAtLimitReserveOverflowRefused(t *testing.T) {
	var samples []Sample
	for i := 0; i < 5; i++ {
		samples = append(samples, atLimit(maxUint64-10, maxUint64-10))
	}
	got := Predict(samples)
	if got.Reserve != 0 || !strings.Contains(got.Reason, "overflow") {
		t.Fatalf("got %+v, want overflow refusal", got)
	}
}
