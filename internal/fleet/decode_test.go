package fleet

import (
	"strings"
	"testing"
)

func TestDecodeRequiresUnambiguousCapacity(t *testing.T) {
	const base = `{"host":"a","at":"2026-12-31T00:00:00Z","memory_free_bytes":0,"memory_total_bytes":2,"cpus_free":0,"cpus":1,"waiting":0}`
	if _, err := Decode([]byte(base)); err != nil {
		t.Fatal(err)
	}
	for _, tail := range []string{"", `,"waiting":null`, `,"waiting":1,"waiting":0`, `,"Waiting":0`, `,"waiting":0,"cpus":3`} {
		if _, err := Decode([]byte(strings.TrimSuffix(base, `,"waiting":0}`) + tail + "}")); err == nil {
			t.Errorf("accepted %q", tail)
		}
	}
}
