package scope_test

import (
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const id = "0f1e2d3c-4b5a-6978-8a9b-acbdcedf0123"

func TestCaps(t *testing.T) {
	const gib = 1 << 30
	for total, want := range map[uint64]uint64{
		1 * gib:  0, // the reserve alone is more than it has
		8 * gib:  8*gib - 8*gib/5,
		4 * gib:  4*gib - 1536<<20,
		64 * gib: 64*gib - 64*gib/5,
	} {
		max, ok := scope.SliceMax(total)
		if max != want || ok != (want > 0) {
			t.Errorf("SliceMax(%d) = %d %v, want %d", total, max, ok, want)
		}
	}
	if got := scope.ScopeMax(8 * gib); got != 6*gib {
		t.Errorf("ScopeMax = %d", got)
	}
}

func TestNameRoundTrip(t *testing.T) {
	for _, session := range []string{id, "abcd1234", "a-b-c-d-deadbeef", strings.Repeat("x", 64)} {
		name := scope.Name(session, 0xbeef)
		for _, in := range []string{
			name,
			"/hobb.slice/" + name,
			"/user.slice/user-1.slice/user@1.service/hobb.slice/" + name + "/sub",
		} {
			if got, ok := scope.Session(in); !ok || got != session {
				t.Errorf("Session(%q) = %q %v, want %q", in, got, ok, session)
			}
		}
	}
}

func TestSessionRefusesOtherNames(t *testing.T) {
	for _, in := range []string{
		"", "/", "/system.slice/claude-remote.service", "hobb.slice", "hobb-abc.scope",
		"hobb-" + id + ".service", "hobb-short-0000beef.scope",
		"hobb-" + strings.Repeat("x", 65) + "-0000beef.scope",
		"hobb-" + id + "-BEEF.scope", "hobb-a_b_c_d_e-0000beef.scope",
		"xhobb-" + id + "-0000beef.scope",
	} {
		if got, ok := scope.Session(in); ok {
			t.Errorf("Session(%q) = %q, want none", in, got)
		}
	}
}

func TestValid(t *testing.T) {
	for in, want := range map[string]bool{
		id: true, "abcd1234": true, "": false, "short": false, "../../etc/x": false, "abcd 1234": false,
		"abcd1234;rm": false, "abcd1234.scope": false, "abcd1234\n": false, strings.Repeat("a", 65): false,
	} {
		if scope.Valid(in) != want {
			t.Errorf("Valid(%q) = %v", in, !want)
		}
	}
}
