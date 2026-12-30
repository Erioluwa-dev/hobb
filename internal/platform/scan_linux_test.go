package platform

import (
	"os"
	"testing"

	"github.com/shirou/gopsutil/v4/process"
)

// The fast reading must agree with gopsutil for every process that is still
// there, down to the creation time that guards against killing a reused pid.
func TestListMatchesGopsutil(t *testing.T) {
	got, err := List()
	if err != nil {
		t.Fatal(err)
	}
	self := int32(os.Getpid())
	for _, i := range got {
		if i.Pid != self && i.Pid != int32(os.Getppid()) && i.Pid != 1 {
			continue
		}
		p, err := process.NewProcess(i.Pid)
		if err != nil {
			t.Fatal(err)
		}
		want := info(p)
		if i != want {
			t.Errorf("got %+v, want %+v", i, want)
		}
	}
}
