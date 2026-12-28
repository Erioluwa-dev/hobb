package scope

import "testing"

func TestInSlicePath(t *testing.T) {
	for path, want := range map[string]bool{
		"/user.slice/hobb.slice/hobb-ab12cd34-0011aabb.scope": true,
		"/hobb.slice":                       true,
		"/user.slice/session-1.scope":       false,
		"/user.slice/nothobb.slice/a.scope": false,
	} {
		if got := sliced(path); got != want {
			t.Errorf("sliced(%q) = %v, want %v", path, got, want)
		}
	}
}
