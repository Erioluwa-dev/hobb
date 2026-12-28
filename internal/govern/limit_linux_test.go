package govern

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseSpan(t *testing.T) {
	for in, want := range map[string]time.Duration{"1s 500ms": 1500 * time.Millisecond, "200ms": 200 * time.Millisecond, "2s": 2 * time.Second} {
		if d, err := parseSpan(in); err != nil || d != want {
			t.Errorf("%q: %v %v", in, d, err)
		}
	}
}

func TestALimitNeverLoosensAService(t *testing.T) {
	for _, c := range []struct {
		before        string
		weight, quota int
		want          string
	}{
		{"CPUWeight=70 CPUQuota=150%", 20, 0, "CPUWeight=20 CPUQuota=150%"},
		{"CPUWeight=5 CPUQuota=", 20, 0, "CPUWeight=5 CPUQuota="},
		{"CPUWeight= CPUQuota=150%", 20, 100, "CPUWeight=20 CPUQuota=100%"},
		{"CPUWeight= CPUQuota=50%", 20, 100, "CPUWeight=20 CPUQuota=50%"},
		{"", 20, 0, "CPUWeight=20 CPUQuota="},
	} {
		before := serviceState{weight: -1}
		for _, p := range strings.Fields(c.before) {
			k, v, _ := strings.Cut(p, "=")
			if n, err := strconv.Atoi(strings.TrimSuffix(v, "%")); err == nil && k == "CPUWeight" {
				before.weight = n
			} else if err == nil {
				before.quota = int64(n) * usPerPercent
			}
		}
		if got := strings.Join(before.tighter(c.weight, c.quota).props(), " "); got != c.want {
			t.Errorf("%q: got %q, want %q", c.before, got, c.want)
		}
	}
}
