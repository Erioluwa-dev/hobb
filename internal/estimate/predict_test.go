package estimate

import (
	"strings"
	"testing"
)

const mb = uint64(1 << 20)

func measured(peak uint64) Sample {
	return Sample{Peak: peak, Success: true}
}

func TestPredictRefusesFewerThanFiveSuccessfulRuns(t *testing.T) {
	samples := []Sample{
		measured(100 * mb),
		measured(102 * mb),
		measured(101 * mb),
		measured(103 * mb),
		{Peak: 500 * mb, Success: false},
	}
	got := Predict(samples)
	if got.Count != 4 {
		t.Fatalf("Count = %d, want 4 successful measured runs", got.Count)
	}
	if got.Low != 0 || got.High != 0 || got.Reserve != 0 {
		t.Fatalf("got suggestion %+v, want no suggestion", got)
	}
	if !strings.Contains(got.Reason, "at least 5") {
		t.Fatalf("Reason = %q, want mention of 5 successful runs", got.Reason)
	}
}

func TestPredictRefusesRecentCappedRun(t *testing.T) {
	samples := []Sample{
		measured(100 * mb),
		measured(102 * mb),
		measured(101 * mb),
		measured(103 * mb),
		measured(104 * mb),
		{Peak: 256 * mb, Success: false, Capped: true},
	}
	got := Predict(samples)
	if got.Low != 0 || got.High != 0 || got.Reserve != 0 {
		t.Fatalf("got suggestion %+v, want no suggestion", got)
	}
	if !strings.Contains(got.Reason, "capped") {
		t.Fatalf("Reason = %q, want mention of capped run", got.Reason)
	}
}

func TestPredictAllowsSuggestionAfterOldCappedRun(t *testing.T) {
	samples := []Sample{
		{Peak: 500 * mb, Success: false, Capped: true},
		measured(100 * mb),
		measured(102 * mb),
		measured(101 * mb),
		measured(103 * mb),
		measured(104 * mb),
		measured(102 * mb),
	}
	got := Predict(samples)
	if got.Reserve == 0 {
		t.Fatalf("got no suggestion %+v, want a suggestion after recovery", got)
	}
}

func TestPredictRefusesVariableDemand(t *testing.T) {
	samples := []Sample{
		measured(64 * mb),
		measured(64 * mb),
		measured(180 * mb),
		measured(64 * mb),
		measured(64 * mb),
	}
	got := Predict(samples)
	if got.Low != 0 || got.High != 0 || got.Reserve != 0 {
		t.Fatalf("got suggestion %+v, want no suggestion", got)
	}
	if !strings.Contains(got.Reason, "variable") {
		t.Fatalf("Reason = %q, want mention of variable demand", got.Reason)
	}
}

func TestPredictRefusesMissingEvidence(t *testing.T) {
	t.Run("empty samples", func(t *testing.T) {
		got := Predict(nil)
		if got.Count != 0 || got.Low != 0 || got.High != 0 || got.Reserve != 0 {
			t.Fatalf("got %+v, want empty refusal", got)
		}
		if !strings.Contains(got.Reason, "evidence") {
			t.Fatalf("Reason = %q, want mention of missing evidence", got.Reason)
		}
	})

	t.Run("successful sample without peak", func(t *testing.T) {
		samples := []Sample{
			measured(100 * mb),
			measured(101 * mb),
			measured(102 * mb),
			measured(103 * mb),
			{Success: true},
		}
		got := Predict(samples)
		if got.Low != 0 || got.High != 0 || got.Reserve != 0 {
			t.Fatalf("got suggestion %+v, want no suggestion", got)
		}
		if !strings.Contains(got.Reason, "evidence") {
			t.Fatalf("Reason = %q, want mention of missing evidence", got.Reason)
		}
	})
}

func TestPredictReturnsConservativeRoundedReservation(t *testing.T) {
	samples := []Sample{
		measured(100 * mb),
		measured(110 * mb),
		measured(120 * mb),
		measured(115 * mb),
		measured(105 * mb),
	}
	got := Predict(samples)
	if got.Count != 5 {
		t.Fatalf("Count = %d, want 5", got.Count)
	}
	if got.Low != 100*mb || got.High != 120*mb {
		t.Fatalf("range = [%d, %d], want [%d, %d]", got.Low, got.High, 100*mb, 120*mb)
	}
	if got.Reserve != 150*mb {
		t.Fatalf("Reserve = %d, want %d (25%% headroom rounded to MiB)", got.Reserve, 150*mb)
	}
	if got.Reserve%mb != 0 {
		t.Fatalf("Reserve = %d, want whole MiB", got.Reserve)
	}
	if got.Reason == "" {
		t.Fatal("Reason is empty, want an advisory note")
	}
}

func TestPredictReservationFloorIs64MiB(t *testing.T) {
	samples := []Sample{
		measured(1 * mb),
		measured(1 * mb),
		measured(1 * mb),
		measured(1 * mb),
		measured(1 * mb),
	}
	got := Predict(samples)
	if got.Reserve != 64*mb {
		t.Fatalf("Reserve = %d, want 64MiB floor (%d)", got.Reserve, 64*mb)
	}
}

func TestPredictSeparatesCapFromReservation(t *testing.T) {
	peaks := []uint64{500 * mb, 510 * mb, 505 * mb, 495 * mb, 508 * mb}
	withCap := func(cap, reserved uint64) []Sample {
		samples := make([]Sample, 0, len(peaks))
		for _, p := range peaks {
			samples = append(samples, Sample{
				Peak:     p,
				Reserved: reserved,
				Cap:      cap,
				Success:  true,
			})
		}
		return samples
	}

	tight := Predict(withCap(600*mb, 100*mb))
	roomy := Predict(withCap(4*(1<<30), 4*(1<<30)))

	if tight.Reserve != roomy.Reserve {
		t.Fatalf("Reserve changed with Cap: tight=%d roomy=%d", tight.Reserve, roomy.Reserve)
	}
	if tight.Reserve == 600*mb {
		t.Fatalf("Reserve = %d, copied or clamped to Cap", tight.Reserve)
	}
	if tight.Reserve <= 600*mb {
		t.Fatalf("Reserve = %d, want independent of tight 600MiB Cap", tight.Reserve)
	}
	if tight.Reserve == 4*(1<<30) {
		t.Fatalf("Reserve = %d, copied roomy Cap", tight.Reserve)
	}
}

func TestPredictChronologicalEvaluationAgainstFixedBaseline(t *testing.T) {
	trainMiB := []uint64{96, 100, 102, 98, 104, 100, 106, 102, 108, 104, 110, 106}
	testMiB := []uint64{112, 114, 110, 116, 118, 115, 111, 117}

	train := make([]Sample, 0, len(trainMiB))
	for _, p := range trainMiB {
		train = append(train, measured(p*mb))
	}
	unseen := make([]Sample, 0, len(testMiB))
	for _, p := range testMiB {
		unseen = append(unseen, measured(p*mb))
	}

	got := Predict(train)
	if got.Reserve == 0 {
		t.Fatalf("got no suggestion %+v for stable chronological training data", got)
	}

	var baseline uint64
	for _, s := range train {
		if s.Peak > baseline {
			baseline = s.Peak
		}
	}

	predictedHits := 0
	baselineHits := 0
	for _, s := range unseen {
		if s.Peak <= got.Reserve {
			predictedHits++
		}
		if s.Peak <= baseline {
			baselineHits++
		}
	}
	if predictedHits != len(unseen) {
		t.Fatalf("Reserve %d covered %d/%d unseen peaks, want all", got.Reserve, predictedHits, len(unseen))
	}
	if baselineHits == len(unseen) {
		t.Fatalf("fixed baseline %d covered all unseen peaks; test cannot separate methods", baseline)
	}
	var maxUnseen uint64
	for _, s := range unseen {
		if s.Peak > maxUnseen {
			maxUnseen = s.Peak
		}
	}
	if got.Reserve > 2*maxUnseen {
		t.Fatalf("Reserve %d is more than 2x max unseen peak %d", got.Reserve, maxUnseen)
	}
}

func TestPredictRecentCappedReasonTakesPriority(t *testing.T) {
	samples := []Sample{
		measured(100 * mb),
		measured(102 * mb),
		measured(101 * mb),
		measured(103 * mb),
		measured(104 * mb),
		{Success: true},
		{Peak: 256 * mb, Capped: true},
	}
	got := Predict(samples)
	if got.Reserve != 0 || got.Low != 0 || got.High != 0 {
		t.Fatalf("got suggestion %+v, want none", got)
	}
	if !strings.Contains(got.Reason, "capped") {
		t.Fatalf("Reason = %q, want capped reason before missing evidence", got.Reason)
	}
}

func TestPredictIgnoresOldCappedRunWithoutPeak(t *testing.T) {
	samples := []Sample{
		{Success: true, Capped: true},
		measured(100 * mb),
		measured(102 * mb),
		measured(101 * mb),
		measured(103 * mb),
		measured(104 * mb),
		measured(102 * mb),
	}
	got := Predict(samples)
	if got.Reserve == 0 {
		t.Fatalf("got %+v, want a suggestion when only an old capped run lacks a peak", got)
	}
	if got.Reserve < got.High {
		t.Fatalf("Reserve %d < High %d", got.Reserve, got.High)
	}
}

func TestPredictRejectsReservationOverflow(t *testing.T) {
	for _, peak := range []uint64{
		^uint64(0),
		14757395258967641292,
	} {
		samples := []Sample{
			measured(peak),
			measured(peak),
			measured(peak),
			measured(peak),
			measured(peak),
		}
		got := Predict(samples)
		if got.Low != 0 || got.High != 0 || got.Reserve != 0 {
			t.Fatalf("peak %d: got suggestion %+v, want overflow refusal", peak, got)
		}
		if !strings.Contains(got.Reason, "overflow") {
			t.Fatalf("peak %d: Reason = %q, want overflow", peak, got.Reason)
		}
	}
}
