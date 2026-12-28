package heavy

import (
	"strings"
	"testing"
)

// hobb run caps and queues its command itself, so the hook has nothing to add.
func TestHobbRunIsNotHeavyItself(t *testing.T) {
	for _, c := range []string{"hobb run --mem 3G -- go test ./...", "/root/.local/bin/hobb run -- make", "nohup hobb run -- blender -b x.blend &",
		"cd x && A=1 hobb run --cpus 2 -- npm run build", "timeout 60 hobb run -- make"} {
		if why, ok := Heavy(c); ok {
			t.Errorf("Heavy(%q) = %v", c, why)
		}
	}
	if _, ok := Heavy("hobb run -- true && make"); !ok {
		t.Error("a heavy command beside it is still heavy")
	}
}

func TestProgramLooksThroughWrappers(t *testing.T) {
	for in, want := range map[string]string{
		"env HOME=/x A=b nice -n 15 /usr/bin/time -v /opt/blender -b": "/opt/blender -b",
		"env -u A go test": "go test", "timeout -k 5 10m make all": "make all", "A=b nohup sh x.sh": "sh x.sh",
		"blender -b": "blender -b", "env A=b": "", "command -v go": "", "": "",
	} {
		if got := strings.Join(Program(strings.Fields(in)), " "); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
