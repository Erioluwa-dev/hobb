package fleet

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const sampleStats = `   8       0 sda 100 0 1000 0 50 0 2000 0 0 0 0
   8       1 sda1 100 0 1000 0 50 0 2000 0 0 0 0
   7       0 loop0 999 0 9999 0 999 0 9999 0 0 0 0
 253       0 dm-0 999 0 9999 0 999 0 9999 0 0 0 0
 259       0 nvme0n1 10 0 100 0 20 0 200 0 0 0 0
 259       1 nvme0n1p1 10 0 100 0 20 0 200 0 0 0 0
 179       0 mmcblk0 1 0 10 0 2 0 20 0 0 0 0
 179       1 mmcblk0p1 1 0 10 0 2 0 20 0 0 0 0
`

func TestDiskRate(t *testing.T) {
	origPath, origGap := diskstatsPath, diskSampleGap
	t.Cleanup(func() { diskstatsPath, diskSampleGap = origPath, origGap })
	path := filepath.Join(t.TempDir(), "diskstats")
	if err := os.WriteFile(path, []byte(sampleStats), 0o600); err != nil {
		t.Fatal(err)
	}
	diskstatsPath, diskSampleGap = path, time.Millisecond
	r, w := DiskRate()
	if r == nil || w == nil {
		t.Fatalf("got %v %v want zero rates", r, w)
	}
	if *r != 0 || *w != 0 {
		t.Fatalf("got %d %d want 0 0", *r, *w)
	}
}

func TestDiskRateMissing(t *testing.T) {
	origPath := diskstatsPath
	t.Cleanup(func() { diskstatsPath = origPath })
	diskstatsPath = filepath.Join(t.TempDir(), "missing")
	if r, w := DiskRate(); r != nil || w != nil {
		t.Fatalf("got %v %v want nil nil", r, w)
	}
}

func TestDiskRateInvalid(t *testing.T) {
	origPath := diskstatsPath
	t.Cleanup(func() { diskstatsPath = origPath })
	path := filepath.Join(t.TempDir(), "diskstats")
	if err := os.WriteFile(path, []byte("8 0 sda 1 2 bad 4 5 6 7 8 9 10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diskstatsPath = path
	if r, w := DiskRate(); r != nil || w != nil {
		t.Fatalf("got %v %v want nil nil", r, w)
	}
}

func TestParseDiskStatsFiltering(t *testing.T) {
	got, ok := parseDiskStats(sampleStats)
	if !ok {
		t.Fatal("parse failed")
	}
	want := map[string]diskCounters{
		"sda":     {read: 1000, write: 2000},
		"nvme0n1": {read: 100, write: 200},
		"mmcblk0": {read: 10, write: 20},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Fatalf("%s = %v want %v", name, got[name], w)
		}
	}
}

func TestDiskRatesDelta(t *testing.T) {
	a := map[string]diskCounters{"sda": {read: 1000, write: 2000}}
	b := map[string]diskCounters{"sda": {read: 2000, write: 2500}}
	r, w := diskRates(a, b, 200*time.Millisecond)
	if r == nil || w == nil {
		t.Fatal("got nil")
	}
	if *r != 2_560_000 || *w != 1_280_000 {
		t.Fatalf("got %d %d want 2560000 1280000", *r, *w)
	}
}

func TestDiskRatesInvalid(t *testing.T) {
	a := map[string]diskCounters{"sda": {read: 2000, write: 2000}}
	b := map[string]diskCounters{"sda": {read: 1000, write: 2500}}
	if r, w := diskRates(a, b, time.Second); r != nil || w != nil {
		t.Fatalf("decrease got %v %v", r, w)
	}
	same := map[string]diskCounters{"sda": {read: 1000, write: 2000}}
	if r, w := diskRates(same, same, 0); r != nil || w != nil {
		t.Fatalf("zero dt got %v %v", r, w)
	}
	if r, w := diskRates(map[string]diskCounters{}, map[string]diskCounters{}, time.Second); r != nil || w != nil {
		t.Fatalf("no devices got %v %v", r, w)
	}
}

func TestDiskRatesLargeDelta(t *testing.T) {
	const readBytes uint64 = 20 << 30
	const writeBytes uint64 = 25 << 30
	a := map[string]diskCounters{"sda": {read: 100, write: 200}}
	b := map[string]diskCounters{"sda": {
		read:  100 + readBytes/512,
		write: 200 + writeBytes/512,
	}}
	r, w := diskRates(a, b, time.Second)
	if r == nil || w == nil {
		t.Fatal("got nil")
	}
	if *r != readBytes || *w != writeBytes {
		t.Fatalf("got %d %d want %d %d", *r, *w, readBytes, writeBytes)
	}
}

func TestDiskRatesOverflow(t *testing.T) {
	cases := []struct {
		name    string
		a, b    map[string]diskCounters
		elapsed time.Duration
	}{
		{
			name:    "sector multiplication",
			a:       map[string]diskCounters{"sda": {read: 0, write: 0}},
			b:       map[string]diskCounters{"sda": {read: ^uint64(0), write: 0}},
			elapsed: time.Second,
		},
		{
			name:    "rate multiplication",
			a:       map[string]diskCounters{"sda": {read: 0, write: 0}},
			b:       map[string]diskCounters{"sda": {read: (20 << 30) / 512, write: 0}},
			elapsed: time.Nanosecond,
		},
		{
			name:    "device total",
			a:       map[string]diskCounters{"sda": {read: 0, write: 0}, "sdb": {read: 0, write: 0}},
			b:       map[string]diskCounters{"sda": {read: 1 << 54, write: 0}, "sdb": {read: 1 << 54, write: 0}},
			elapsed: time.Duration(1 << 62),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r, w := diskRates(c.a, c.b, c.elapsed); r != nil || w != nil {
				t.Fatalf("got %v %v want nil nil", r, w)
			}
		})
	}
}

func TestDiskRatesRequiresSameDeviceSet(t *testing.T) {
	cases := []struct {
		name string
		a, b map[string]diskCounters
	}{
		{
			name: "renamed device",
			a:    map[string]diskCounters{"sda": {read: 0, write: 0}, "sdb": {read: 0, write: 0}},
			b:    map[string]diskCounters{"sda": {read: 1000, write: 1000}, "sdc": {read: 1000, write: 1000}},
		},
		{
			name: "added device",
			a:    map[string]diskCounters{"sda": {read: 0, write: 0}},
			b:    map[string]diskCounters{"sda": {read: 1000, write: 1000}, "sdb": {read: 1000, write: 1000}},
		},
		{
			name: "removed device",
			a:    map[string]diskCounters{"sda": {read: 0, write: 0}, "sdb": {read: 0, write: 0}},
			b:    map[string]diskCounters{"sda": {read: 1000, write: 1000}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r, w := diskRates(c.a, c.b, time.Second); r != nil || w != nil {
				t.Fatalf("got %v %v want nil nil", r, w)
			}
		})
	}
}
