package fleet

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func snap(host string, mem, total uint64, cores, cpus, waiting int) Snapshot {
	return Snapshot{
		Host:    host,
		At:      testNow,
		Memory:  mem,
		Total:   total,
		Cores:   cores,
		CPUs:    cpus,
		Waiting: waiting,
	}
}

func gpuPtr(v uint64) *uint64 { return &v }

func TestSnapshotJSONTags(t *testing.T) {
	in := Snapshot{
		Host:      "node-1.example",
		At:        testNow,
		Memory:    123,
		Total:     456,
		Cores:     6,
		CPUs:      8,
		Waiting:   2,
		GPUFree:   gpuPtr(789),
		DiskRead:  gpuPtr(11),
		DiskWrite: gpuPtr(22),
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`"host":"node-1.example"`,
		`"at":"2026-12-31T12:00:00Z"`,
		`"memory_free_bytes":123`,
		`"memory_total_bytes":456`,
		`"cpus_free":6`,
		`"cpus":8`,
		`"waiting":2`,
		`"gpu_free_bytes":789`,
		`"disk_read_bytes_per_sec":11`,
		`"disk_write_bytes_per_sec":22`,
	}
	for _, w := range want {
		if !strings.Contains(string(raw), w) {
			t.Errorf("JSON %s missing %s", raw, w)
		}
	}
	var back Snapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Host != in.Host || !back.At.Equal(in.At) || back.Memory != in.Memory ||
		back.Total != in.Total || back.Cores != in.Cores || back.CPUs != in.CPUs ||
		back.Waiting != in.Waiting || back.GPUFree == nil || *back.GPUFree != 789 ||
		back.DiskRead == nil || *back.DiskRead != 11 ||
		back.DiskWrite == nil || *back.DiskWrite != 22 {
		t.Errorf("round trip mismatch: %+v", back)
	}
}

func TestChooseRejectsInputSizeOutsideRange(t *testing.T) {
	if _, err := Choose(nil, testNow, 1, 1, 0); err == nil {
		t.Error("empty input should error")
	}
	if _, err := Choose([]Snapshot{}, testNow, 1, 1, 0); err == nil {
		t.Error("empty input should error")
	}
	tooMany := make([]Snapshot, 129)
	for i := range tooMany {
		tooMany[i] = snap("h"+string(rune('a'+i%26))+string(rune('a'+i/26)), 100, 200, 4, 4, 0)
	}
	if _, err := Choose(tooMany, testNow, 1, 1, 0); err == nil {
		t.Error("129 hosts should error")
	}
	exact := make([]Snapshot, 128)
	for i := range exact {
		exact[i] = snap("h"+string(rune('a'+i%26))+string(rune('a'+i/26)), 100, 200, 4, 4, 0)
	}
	if _, err := Choose(exact, testNow, 1, 1, 0); err != nil {
		t.Errorf("128 hosts should be accepted: %v", err)
	}
	if _, err := Choose([]Snapshot{snap("one", 100, 200, 4, 4, 0)}, testNow, 1, 1, 0); err != nil {
		t.Errorf("1 host should be accepted: %v", err)
	}
}

func TestChooseValidatesHostAliases(t *testing.T) {
	valid := []string{
		"a",
		"Z9",
		"node-1.example",
		"a_b-c.d",
		strings.Repeat("a", 63),
	}
	for _, host := range valid {
		t.Run("valid_"+host, func(t *testing.T) {
			got, err := Choose([]Snapshot{snap(host, 100, 200, 4, 4, 0)}, testNow, 1, 1, 0)
			if err != nil {
				t.Fatalf("host %q should be valid: %v", host, err)
			}
			if got != host {
				t.Fatalf("got %q want %q", got, host)
			}
		})
	}
	invalid := []string{
		"",
		strings.Repeat("a", 64),
		".node",
		"-node",
		"_node",
		"node!",
		"node/1",
		"node 1",
		"node@1",
		"nöde",
		"node:1",
	}
	for _, host := range invalid {
		t.Run("invalid_"+host, func(t *testing.T) {
			if _, err := Choose([]Snapshot{snap(host, 100, 200, 4, 4, 0)}, testNow, 1, 1, 0); err == nil {
				t.Fatalf("host %q should be rejected", host)
			}
		})
	}
}

func TestChooseRejectsDuplicateAliases(t *testing.T) {
	in := []Snapshot{
		snap("node-a", 100, 200, 4, 4, 0),
		snap("node-b", 90, 200, 4, 4, 0),
		snap("node-a", 80, 200, 4, 4, 0),
	}
	if _, err := Choose(in, testNow, 1, 1, 0); err == nil {
		t.Fatal("duplicate aliases should error")
	}
}

func TestChooseRejectsMalformedSnapshots(t *testing.T) {
	cases := map[string]Snapshot{
		"zero_at":          {Host: "node", At: time.Time{}, Memory: 100, Total: 200, Cores: 4, CPUs: 4},
		"zero_total":       snap("node", 0, 0, 0, 0, 0),
		"memory_gt_total":  snap("node", 201, 200, 4, 4, 0),
		"zero_cpus":        snap("node", 100, 200, 0, 0, 0),
		"negative_cpus":    snap("node", 100, 200, -1, 4, 0),
		"cores_gt_cpus":    snap("node", 100, 200, 5, 4, 0),
		"negative_waiting": snap("node", 100, 200, 4, 4, -1),
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Choose([]Snapshot{s}, testNow, 1, 1, 0); err == nil {
				t.Fatalf("%s should be rejected", name)
			}
		})
	}
	t.Run("malformed_old_host_still_rejected", func(t *testing.T) {
		s := snap("node", 100, 200, 4, 4, 0)
		s.At = testNow.Add(-31 * time.Second)
		s.Memory = 300
		if _, err := Choose([]Snapshot{s}, testNow, 1, 1, 0); err == nil {
			t.Fatal("malformed stale snapshot should error")
		}
	})
	t.Run("malformed_queued_host_still_rejected", func(t *testing.T) {
		s := snap("node", 100, 200, 5, 4, 1)
		if _, err := Choose([]Snapshot{s}, testNow, 1, 1, 0); err == nil {
			t.Fatal("malformed queued snapshot should error")
		}
	})
}

func TestChooseRejectsInvalidRequest(t *testing.T) {
	if _, err := Choose([]Snapshot{snap("node", 100, 200, 4, 4, 0)}, testNow, 1, -1, 0); err == nil {
		t.Fatal("negative cpus request should error")
	}
}

func TestChooseTimeWindow(t *testing.T) {
	t.Run("old_30s_is_eligible", func(t *testing.T) {
		s := snap("node", 100, 200, 4, 4, 0)
		s.At = testNow.Add(-30 * time.Second)
		got, err := Choose([]Snapshot{s}, testNow, 1, 1, 0)
		if err != nil || got != "node" {
			t.Fatalf("got %q err %v, want node", got, err)
		}
	})
	t.Run("older_than_30s_is_ignored", func(t *testing.T) {
		s := snap("node", 100, 200, 4, 4, 0)
		s.At = testNow.Add(-30*time.Second - time.Nanosecond)
		got, err := Choose([]Snapshot{s}, testNow, 1, 1, 0)
		if err != nil || got != "" {
			t.Fatalf("got %q err %v, want empty nil", got, err)
		}
	})
	t.Run("future_2s_is_eligible", func(t *testing.T) {
		s := snap("node", 100, 200, 4, 4, 0)
		s.At = testNow.Add(2 * time.Second)
		got, err := Choose([]Snapshot{s}, testNow, 1, 1, 0)
		if err != nil || got != "node" {
			t.Fatalf("got %q err %v, want node", got, err)
		}
	})
	t.Run("future_over_2s_is_rejected", func(t *testing.T) {
		s := snap("node", 100, 200, 4, 4, 0)
		s.At = testNow.Add(2*time.Second + time.Nanosecond)
		if _, err := Choose([]Snapshot{s}, testNow, 1, 1, 0); err == nil {
			t.Fatal("future over 2s should error")
		}
	})
	t.Run("future_old_clock_is_rejected_even_with_fresh_host", func(t *testing.T) {
		fresh := snap("fresh", 100, 200, 4, 4, 0)
		bad := snap("bad", 200, 300, 4, 4, 0)
		bad.At = testNow.Add(3 * time.Second)
		if _, err := Choose([]Snapshot{fresh, bad}, testNow, 1, 1, 0); err == nil {
			t.Fatal("future host should error")
		}
	})
}

func TestChooseSkipsQueuedHosts(t *testing.T) {
	in := []Snapshot{
		snap("queued", 1000, 2000, 16, 16, 1),
		snap("free", 500, 2000, 4, 4, 0),
	}
	got, err := Choose(in, testNow, 1, 1, 0)
	if err != nil || got != "free" {
		t.Fatalf("got %q err %v, want free", got, err)
	}
	onlyQueued := []Snapshot{snap("queued", 1000, 2000, 16, 16, 2)}
	got, err = Choose(onlyQueued, testNow, 1, 1, 0)
	if err != nil || got != "" {
		t.Fatalf("got %q err %v, want empty nil", got, err)
	}
}

func TestChooseRequiresMemoryAndCPU(t *testing.T) {
	in := []Snapshot{
		snap("short-mem", 99, 200, 8, 8, 0),
		snap("short-cpu", 500, 2000, 1, 8, 0),
		snap("exact", 100, 200, 2, 8, 0),
	}
	got, err := Choose(in, testNow, 100, 2, 0)
	if err != nil || got != "exact" {
		t.Fatalf("got %q err %v, want exact", got, err)
	}
}

func TestChooseNoFitReturnsEmptyNil(t *testing.T) {
	in := []Snapshot{
		snap("a", 50, 200, 2, 4, 0),
		snap("b", 100, 200, 1, 4, 0),
	}
	got, err := Choose(in, testNow, 100, 2, 0)
	if err != nil || got != "" {
		t.Fatalf("got %q err %v, want empty nil", got, err)
	}
}

func TestChooseOptionalGPU(t *testing.T) {
	noGPU := snap("no-gpu", 500, 1000, 4, 4, 0)
	small := snap("small-gpu", 500, 1000, 4, 4, 0)
	small.GPUFree = gpuPtr(1024)
	enough := snap("enough-gpu", 500, 1000, 4, 4, 0)
	enough.GPUFree = gpuPtr(2048)

	t.Run("gpu_zero_ignores_gpu_field", func(t *testing.T) {
		got, err := Choose([]Snapshot{noGPU}, testNow, 1, 1, 0)
		if err != nil || got != "no-gpu" {
			t.Fatalf("got %q err %v, want no-gpu", got, err)
		}
	})
	t.Run("gpu_required_missing_rejected", func(t *testing.T) {
		got, err := Choose([]Snapshot{noGPU}, testNow, 1, 1, 1)
		if err != nil || got != "" {
			t.Fatalf("got %q err %v, want empty nil", got, err)
		}
	})
	t.Run("gpu_too_small_rejected", func(t *testing.T) {
		got, err := Choose([]Snapshot{small}, testNow, 1, 1, 1025)
		if err != nil || got != "" {
			t.Fatalf("got %q err %v, want empty nil", got, err)
		}
	})
	t.Run("gpu_equal_accepted_and_smaller_not_chosen", func(t *testing.T) {
		got, err := Choose([]Snapshot{small, enough}, testNow, 1, 1, 2048)
		if err != nil || got != "enough-gpu" {
			t.Fatalf("got %q err %v, want enough-gpu", got, err)
		}
		got, err = Choose([]Snapshot{small}, testNow, 1, 1, 1024)
		if err != nil || got != "small-gpu" {
			t.Fatalf("got %q err %v, want small-gpu", got, err)
		}
	})
}

func TestChooseRanksByRemainingMemory(t *testing.T) {
	in := []Snapshot{
		snap("a", 800, 1600, 8, 8, 0), // remaining 700
		snap("b", 900, 1600, 8, 8, 0), // remaining 800
		snap("c", 850, 1600, 8, 8, 0), // remaining 750
	}
	got, err := Choose(in, testNow, 100, 1, 0)
	if err != nil || got != "b" {
		t.Fatalf("got %q err %v, want b", got, err)
	}
}

func TestChooseRanksByRemainingCPUOnMemoryTie(t *testing.T) {
	in := []Snapshot{
		snap("a", 900, 1600, 3, 8, 0), // remaining cpu 2
		snap("b", 900, 1600, 5, 8, 0), // remaining cpu 4
		snap("c", 900, 1600, 4, 8, 0), // remaining cpu 3
	}
	got, err := Choose(in, testNow, 100, 1, 0)
	if err != nil || got != "b" {
		t.Fatalf("got %q err %v, want b", got, err)
	}
}

func TestChooseRanksLexicographicallyOnTies(t *testing.T) {
	in := []Snapshot{
		snap("node-c", 900, 1600, 5, 8, 0),
		snap("node-a", 900, 1600, 5, 8, 0),
		snap("node-b", 900, 1600, 5, 8, 0),
	}
	got, err := Choose(in, testNow, 100, 1, 0)
	if err != nil || got != "node-a" {
		t.Fatalf("got %q err %v, want node-a", got, err)
	}
}

func TestChooseSkipsStaleWhenRanking(t *testing.T) {
	stale := snap("stale", 1500, 1600, 8, 8, 0)
	stale.At = testNow.Add(-31 * time.Second)
	fresh := snap("fresh", 900, 1600, 4, 8, 0)
	got, err := Choose([]Snapshot{stale, fresh}, testNow, 100, 1, 0)
	if err != nil || got != "fresh" {
		t.Fatalf("got %q err %v, want fresh", got, err)
	}
}

func TestChooseExplicitJSONFreeCPUsDoNotSatisfyRequest(t *testing.T) {
	raw := []byte(`[{"host":"node","at":"2026-12-31T12:00:00Z","memory_free_bytes":100,"memory_total_bytes":200,"cpus_free":2,"cpus":8,"waiting":0,"gpu_free_bytes":null,"disk_read_bytes_per_sec":null,"disk_write_bytes_per_sec":null}]`)
	var in []Snapshot
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	if in[0].Cores != 2 || in[0].CPUs != 8 {
		t.Fatalf("decoded Cores=%d CPUs=%d, want free 2 total 8", in[0].Cores, in[0].CPUs)
	}
	got, err := Choose(in, testNow, 1, 3, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "" {
		t.Fatalf("got %q, want no host because only 2 cpus are free", got)
	}
	got, err = Choose(in, testNow, 1, 2, 0)
	if err != nil || got != "node" {
		t.Fatalf("got %q err %v, want node for 2 cpus", got, err)
	}
}
