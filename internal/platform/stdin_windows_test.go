package platform

import "testing"

func TestIsMsysPty(t *testing.T) {
	cases := map[string]bool{
		`\msys-1888ae32e00d56aa-pty0-from-master`:     true,
		`\msys-1888ae32e00d56aa-pty12-to-master`:      true,
		`\cygwin-e022582115c10879-pty1-from-master`:   true,
		`\msys-1888ae32e00d56aa-pty0-from-master-nat`: false,
		`\msys-1888ae32e00d56aa-1234-pipe-0x5`:        false,
		`\LOCAL\mojo.1234.5678.9`:                     false,
		`\Device\NamedPipe\msys-x-pty0-from-master`:   false,
		``: false,
	}
	for name, want := range cases {
		if got := isMsysPty(name); got != want {
			t.Errorf("isMsysPty(%q) = %v, want %v", name, got, want)
		}
	}
}
