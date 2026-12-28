package autoarchive

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeProc is a /proc with pid 7 holding the given descriptors and tables.
func fakeProc(t *testing.T, fds []string, tables map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"7/fd", "7/net"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i, to := range fds {
		if err := os.Symlink(to, filepath.Join(root, "7", "fd", string(rune('0'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range tables {
		if err := os.WriteFile(filepath.Join(root, "7", "net", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestListeningIsWhatTheProcessesOwnSocketsListenOn(t *testing.T) {
	root := fakeProc(t, []string{"/dev/null", "socket:[111]", "socket:[222]", "socket:[111]"}, map[string]string{
		"tcp":  tcpHeader + tcpRow("0100007F:0BB8", "0A", "111") + tcpRow("0100007F:0050", "0A", "999"),
		"tcp6": tcpHeader + tcpRow("00000000000000000000000000000000:1F90", "0A", "222"),
	})
	got, err := listening(root, 7)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []uint32{3000, 8080}) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestListeningWhenItCannotBeTold(t *testing.T) {
	sock := []string{"socket:[111]"}
	for name, root := range map[string]string{
		"no table":       fakeProc(t, sock, nil),
		"an empty table": fakeProc(t, sock, map[string]string{"tcp": ""}),
		"a broken tcp6":  fakeProc(t, sock, map[string]string{"tcp": tcpHeader, "tcp6": "?"}),
		"no descriptors": func() string { r := fakeProc(t, nil, nil); os.Remove(filepath.Join(r, "7", "fd")); return r }(),
		"descriptors not a directory": func() string {
			r := fakeProc(t, nil, nil)
			os.Remove(filepath.Join(r, "7", "fd"))
			os.WriteFile(filepath.Join(r, "7", "fd"), nil, 0o600)
			return r
		}(),
	} {
		if got, err := listening(root, 7); err == nil {
			t.Errorf("%s: read as %v", name, got)
		}
	}
	// A process that has exited holds nothing.
	if got, err := listening(t.TempDir(), 7); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestListeningAndTTYOfThisProcess(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got, err := Listening(int32(os.Getpid()))
	if port := uint32(l.Addr().(*net.TCPAddr).Port); err != nil || !slices.Contains(got, port) {
		t.Fatalf("port %d not in %v: %v", port, got, err)
	}
	if _, err := HasTTY(int32(os.Getpid())); err != nil {
		t.Fatal(err)
	}
	if _, err := HasTTY(-1); err == nil {
		t.Fatal("a process that is not there was read")
	}
}
