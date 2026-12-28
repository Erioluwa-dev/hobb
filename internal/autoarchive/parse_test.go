package autoarchive

import (
	"maps"
	"testing"
)

func TestParsePanes(t *testing.T) {
	got, err := parsePanes([]byte("20 0\n30 2\n40 0\n40 1\n"))
	if err != nil || !maps.Equal(got, map[int32]bool{20: false, 30: true, 40: true}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "\n", "20\n", "20 0\n30\n", "20 1 x\n20 0\n", "%1 0\n", "20 yes\n", "20 -1\n", "20 0\nno server running\n"} {
		if got, err := parsePanes([]byte(bad)); err == nil {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}

func TestParseTTY(t *testing.T) {
	for stat, want := range map[string]bool{
		"7 (claude) S 1 7 7 34816 7 0": true,
		"7 (claude) S 1 7 7 0 -1 0":    false,
		"7 (a b) c) S 1 7 7 0 -1":      false,
	} {
		if got, err := parseTTY([]byte(stat)); err != nil || got != want {
			t.Errorf("%q: %v %v", stat, got, err)
		}
	}
	for _, bad := range []string{"", "7 claude S 1 7 7 0 -1", "7 (claude)", "7 (claude) S 1 7 7", "7 (claude) S 1 7 7 x -1"} {
		if got, err := parseTTY([]byte(bad)); err == nil {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}

const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func tcpRow(local, state, inode string) string {
	return "   0: " + local + " 00000000:0000 " + state + " 00000000:00000000 00:00000000 00000000     0        0 " + inode + " 1 0\n"
}

func TestParseListeners(t *testing.T) {
	got, err := parseListeners([]byte(tcpHeader + tcpRow("0100007F:0BB8", "0A", "111") + tcpRow("0100007F:1F90", "01", "222")))
	if err != nil || !maps.Equal(got, map[string]uint32{"111": 3000}) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := parseListeners([]byte(tcpHeader)); err != nil || len(got) != 0 {
		t.Fatalf("an empty table: %v %v", got, err)
	}
	for _, bad := range []string{
		"", "nonsense\n",
		tcpHeader + "   0: 0100007F:0BB8 00000000:0000 0A\n",
		tcpHeader + tcpRow("0100007F", "0A", "111"),
		tcpHeader + tcpRow("0100007F:ZZ", "0A", "111"),
	} {
		if got, err := parseListeners([]byte(bad)); err == nil {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}
