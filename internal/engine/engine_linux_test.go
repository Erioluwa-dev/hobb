package engine

import (
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

func TestSupervisedServiceIsNotOrphaned(t *testing.T) {
	for _, supervised := range []bool{true, false} {
		s := &fakeSnap{}
		s.add(1, 0, "systemd", "/", "/sbin/init")
		s.add(20, 1, "python3", "/srv", "python3 app.py").info.Supervised = supervised
		want := model.Orphaned
		if supervised {
			want = model.Active
		}
		g := Build(s, &fakeGit{}, nil).Groups
		if len(g) != 1 || g[0].State != want {
			t.Errorf("supervised=%v: got %+v, want %s", supervised, g, want)
		}
	}
}

func TestPosixCommandLinePaths(t *testing.T) {
	for in, want := range map[string]string{
		`node /srv/app/x.js`: "/srv/app/x.js", `node --dir=/srv/app`: "/srv/app", `node C:\src\x.js`: `C:\src\x.js`,
	} {
		if m := barePath.FindStringSubmatch(in); m == nil || m[1] != want {
			t.Errorf("%q: got %v, want %q", in, m, want)
		}
	}
}
