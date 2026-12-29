//go:build !linux

package scope

import (
	"context"
	"fmt"
	"time"
)

// Entrance moves shells into scopes, which needs Linux and systemd.
type Entrance struct{}

// New has nothing to set up here.
func New() Entrance { return Entrance{} }

// Enter leaves every command where it is.
func (Entrance) Enter(int32, string, time.Duration) error {
	return fmt.Errorf("scopes need Linux with systemd: %w", ErrLeft)
}

// InSlice finds nothing: there are no slices here.
func InSlice(int32) (bool, error) { return false, nil }

// Of knows no scopes here.
func Of(int32) (string, bool) { return "", false }

// Caller cannot look around here, so it goes by the environment.
func (Entrance) Caller(getenv func(string) string) (session, agent string) {
	for _, name := range []string{"HOBB_SESSION", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		if id := getenv(name); Valid(id) {
			return id, ""
		}
	}
	return "shell-00000000", ""
}

// Start leaves every command where it is.
func (Entrance) Start(int32, Request, func(Budget)) (Job, error) { return Job{}, errOther }

// OutsideFlag marks a hobb run that waits for the watcher.
const OutsideFlag = "--outside"

// Outside finds no watcher here.
func (Entrance) Outside(Request) (string, bool) { return "", false }

// Await has nobody to wait for.
func (Entrance) Await(int32, string, time.Duration, func(Budget)) (Job, error) {
	return Job{}, errOther
}

// Serve has nobody to serve.
func (Entrance) Serve(context.Context, func(string)) error { return errOther }

// Budget needs the slice.
func (Entrance) Budget(time.Duration) (Budget, error) { return Budget{}, errOther }

// Failed has no promise to end.
func (Entrance) Failed(Job) {}

// Outstanding is nothing here.
func (Entrance) Outstanding() uint64 { return 0 }

// Used cannot be told here.
func (Job) Used() (uint64, error) { return 0, errOther }

// Killed cannot be told here.
func (Job) Killed() uint64 { return 0 }

var errOther = fmt.Errorf("budgets need Linux with systemd: %w", ErrLeft)
