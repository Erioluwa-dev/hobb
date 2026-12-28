package pathkey

import (
	"runtime"
	"testing"
)

func TestCaseFollowsTheOS(t *testing.T) {
	fold := runtime.GOOS == "windows"
	if Equal("/srv/App", "/srv/app") != fold || (Of("/srv/App") == Of("/srv/app")) != fold {
		t.Fatal("case rule does not match the OS")
	}
	if !Equal("/srv/app", "/srv/app") {
		t.Fatal("equal paths differ")
	}
}
