package main

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func TestTopCommand(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		code    int
		message string
	}{
		{[]string{"--interval", "500ms"}, 2, "at least 1s"},
	} {
		var out, err bytes.Buffer
		if code := topCmd(tc.args, &out, &err); code != tc.code || !strings.Contains(err.String(), tc.message) {
			t.Fatalf("%v: code %d, stderr %q", tc.args, code, err.String())
		}
	}
}

func TestTopOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Setenv("HOBB_HOME", t.TempDir())
	var out, stderr bytes.Buffer
	if code := topCmd([]string{"--once", "--no-color"}, &out, &stderr); code != 0 || out.Len() == 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out.String(), stderr.String())
	}
}
