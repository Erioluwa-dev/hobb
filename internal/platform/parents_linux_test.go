package platform

import (
	"os"
	"testing"
)

func TestParentsMatchFullScan(t *testing.T) {
	pid := int32(os.Getpid())
	chain, err := Parents(pid)
	if err != nil || len(chain) == 0 || (pid != 1 && len(chain) < 2) {
		t.Fatalf("chain: %+v %v", chain, err)
	}
	all, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range chain {
		if p.Pid != pid {
			t.Fatalf("entry %d got pid %d want %d", i, p.Pid, pid)
		}
		found := false
		for _, q := range all {
			if q.Pid == pid {
				found = true
				if p.Name != q.Name || p.PPid != q.PPid || p.Created != q.Created || p.Supervised != q.Supervised {
					t.Fatalf("chain %+v scan %+v", p, q)
				}
				break
			}
		}
		if !found {
			t.Fatalf("missing pid %d", pid)
		}
		pid = p.PPid
	}
	if pid != 0 {
		t.Fatal("incomplete chain")
	}
	if _, err := Parents(-1); err == nil {
		t.Fatal("accepted negative pid")
	}
}
