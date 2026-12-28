package scope_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

func TestBusctlCalls(t *testing.T) {
	var got []string
	out := `s "/user.slice/user@1.service"` + "\n"
	run := func(args ...string) (string, error) {
		got = append(got, strings.Join(args, " "))
		return out, nil
	}
	s := scope.Busctl(true, run)
	root, err := s.Root()
	if err != nil || root != "/user.slice/user@1.service" {
		t.Fatalf("%q %v", root, err)
	}
	if err := s.LimitSlice("hobb.slice", 20, 1000); err != nil {
		t.Fatal(err)
	}
	if err := s.StartScope("a.scope", "hobb.slice", 42, 0, 750); err != nil {
		t.Fatal(err)
	}
	if err := s.StartScope("b.scope", "hobb.slice", 43, 200, 750); err != nil {
		t.Fatal(err)
	}
	const to = "org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager"
	want := []string{
		"--user get-property " + to + " ControlGroup",
		"--user call " + to + " SetUnitProperties sba(sv) hobb.slice true 2 CPUWeight t 20 MemoryMax t 1000",
		"--user call " + to + " StartTransientUnit ssa(sv)a(sa(sv)) a.scope fail 5 PIDs au 1 42 Slice s hobb.slice" +
			" MemoryMax t 750 OOMPolicy s continue CollectMode s inactive-or-failed 0",
		"--user call " + to + " StartTransientUnit ssa(sv)a(sa(sv)) b.scope fail 6 PIDs au 1 43 Slice s hobb.slice" +
			" MemoryMax t 750 OOMPolicy s continue CollectMode s inactive-or-failed CPUWeight t 200 0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	broken := scope.Busctl(false, func(...string) (string, error) { return "", errors.New("no bus") })
	if _, err := broken.Root(); err == nil {
		t.Error("no error without a bus")
	}
}
