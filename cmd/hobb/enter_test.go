package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

const enterID = "0f1e2d3c-4b5a-6978-8a9b-acbdcedf0123"

func TestEnter(t *testing.T) {
	refusal := &scope.Refusal{Short: "900 MiB of memory is available and 1536 MiB is needed"}
	for name, c := range map[string]struct {
		args  []string
		err   error
		debug string
		code  int
		wait  time.Duration
		says  []string
	}{
		"moved":          {args: nil, code: 0, wait: 10 * time.Second},
		"background":     {args: []string{"--background"}, code: 0, wait: time.Minute},
		"wait given":     {args: []string{"--background", "--wait", "3s"}, code: 0, wait: 3 * time.Second},
		"no room":        {err: refusal, code: 75, wait: 10 * time.Second, says: []string{"900 MiB", "NOT started", "retry later", "smaller"}},
		"broken":         {err: errors.New("no bus"), code: 0, wait: 10 * time.Second},
		"broken, asked":  {err: errors.New("no bus"), debug: "1", code: 0, wait: 10 * time.Second, says: []string{"no bus"}},
		"left, asked":    {err: scope.ErrLeft, debug: "1", code: 0, wait: 10 * time.Second, says: []string{"left"}},
		"left, silently": {err: scope.ErrLeft, code: 0, wait: 10 * time.Second},
	} {
		t.Setenv("HOBB_DEBUG", c.debug)
		var stderr bytes.Buffer
		called := false
		code := enterWith(append([]string{"--session", enterID}, c.args...), &stderr, 77, func(pid int32, session string, wait time.Duration) error {
			called = true
			if pid != 77 || session != enterID || wait != c.wait {
				t.Errorf("%s: entered %d %q %v", name, pid, session, wait)
			}
			return c.err
		})
		if code != c.code || !called {
			t.Errorf("%s: exit %d, called %v", name, code, called)
		}
		out := stderr.String()
		if len(c.says) == 0 && out != "" || strings.Count(out, "\n") > 1 {
			t.Errorf("%s: said %q", name, out)
		}
		for _, s := range c.says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: %q lacks %q", name, out, s)
			}
		}
	}
}

func TestEnterUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--session", "../../etc"},
		{"--session", enterID, "123"},
		{"--session", enterID, "--pid", "1"},
		{"--session", enterID, "--wait", "-1s"},
	} {
		var stderr bytes.Buffer
		code := enterWith(args, &stderr, 77, func(int32, string, time.Duration) error {
			t.Errorf("%q entered", args)
			return nil
		})
		// Anything but 75: the command must still run.
		if code != 2 || stderr.Len() == 0 {
			t.Errorf("%q: exit %d %q", args, code, stderr.String())
		}
	}
}

// With --gate only a decided refusal may succeed: the shell stops the command
// on success, so a crash or an old binary must not look like one.
func TestEnterGate(t *testing.T) {
	refusal := &scope.Refusal{Short: "no room"}
	for name, c := range map[string]struct {
		enter func() error
		code  int
	}{
		"refused": {func() error { return refusal }, 0},
		"moved":   {func() error { return nil }, 1},
		"broken":  {func() error { return errors.New("no bus") }, 1},
		"panic":   {func() error { panic("boom") }, 1},
	} {
		var stderr bytes.Buffer
		code := enterWith([]string{"--session", enterID, "--gate"}, &stderr, 77, func(int32, string, time.Duration) error { return c.enter() })
		if code != c.code {
			t.Errorf("%s: exit %d", name, code)
		}
		if (name == "refused") != strings.Contains(stderr.String(), "NOT started") {
			t.Errorf("%s: said %q", name, stderr.String())
		}
	}
}

func TestEnterSurvivesAPanic(t *testing.T) {
	var stderr bytes.Buffer
	code := enterWith([]string{"--session", enterID}, &stderr, 77, func(int32, string, time.Duration) error { panic("x") })
	if code != 0 || stderr.Len() != 0 {
		t.Errorf("exit %d %q", code, stderr.String())
	}
}

func TestEnterIsACommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"enter"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--session") {
		t.Errorf("exit %d %q", code, stderr.String())
	}
}
