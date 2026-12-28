// What hobb does inside a session without being asked. Everything here
// fails open: a problem means the hook says nothing and the call goes ahead.
package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/heavy"
)

// How long the harness lets a Bash call run when the call does not say.
const callDefault = 2 * time.Minute

// startSources are the SessionStart sources after which the agent's context
// does not yet hold the introduction.
var startSources = []string{"startup", "resume", "clear", "compact"}

const introCapped = "hobb: heavy commands (builds, test suites and the like) start by themselves in a shared, capped group.\n"

// introUncapped takes the two rules that would turn capping on. A SessionStart
// carries no permission mode, so it must hold in every mode.
const introUncapped = "hobb: heavy commands are capped by themselves in auto and bypass modes; in other modes they are not capped until %s and %s are allowed in your user settings.\n"

const introRest = "hobb: exit 75 means NOT started, too little room: try again later or run something smaller.\n" +
	"hobb: `hobb budget` says how much you may use; start long or heavy work with `hobb run --mem <size> --cpus <n> -- <command>`, which waits its turn.\n"

func introduce(in Input, d Deps) error {
	if !d.Enter || d.Out == nil || !slices.Contains(startSources, in.Source) {
		return nil
	}
	first := introCapped
	if !quiet(in, d) {
		r := Rules(d.Exe)
		first = fmt.Sprintf(introUncapped, r[0], r[1])
	}
	if _, err := io.WriteString(d.Out, first+introRest); err != nil {
		return fmt.Errorf("printing what hobb does: %w", err)
	}
	return nil
}

// quiet reports whether the line in front of a command would run without a
// question. In any mode not known to never ask, the rules must say so.
func quiet(in Input, d Deps) bool {
	switch in.PermissionMode {
	case "bypassPermissions", "auto":
		return true
	}
	return d.Allowed != nil && d.Allowed(in.Cwd)
}

// held asks about the first line of command, which is the one hobb added.
func held(in Input, d Deps, command string) bool {
	line, _, _ := strings.Cut(command, "\n")
	if d.Held != nil {
		return d.Held(in.Cwd, line)
	}
	return UserSettings().Holds(in.Cwd, line)
}

// wrap rewrites a heavy Bash call so that it starts in the capped group. It
// changes the command only and never decides whether the call is allowed.
func wrap(in Input, d Deps) error {
	if !d.Enter || d.Out == nil {
		return nil
	}
	// The whole input goes back, so fields hobb does not know survive.
	var fields map[string]json.RawMessage
	var call struct {
		Command    string   `json:"command"`
		Timeout    *float64 `json:"timeout"` // ms
		Background bool     `json:"run_in_background"`
	}
	if err := json.Unmarshal(in.ToolInput, &fields); err != nil {
		return fmt.Errorf("reading the Bash call: %w", err)
	}
	if err := json.Unmarshal(in.ToolInput, &call); err != nil {
		return fmt.Errorf("reading the Bash call: %w", err)
	}
	if _, ok := heavy.Heavy(call.Command); !ok {
		return nil
	}
	command, ok := heavy.Wrap(call.Command, d.Exe, in.SessionID, call.Background, wait(call.Timeout, call.Background))
	if !ok || !quiet(in, d) || held(in, d, command) {
		return nil
	}
	raw, err := encode(command)
	if err != nil {
		return err
	}
	fields["command"] = raw
	out, err := encode(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "updatedInput": fields,
	}})
	if err != nil {
		return err
	}
	// Built whole and written once: half an object must never reach the agent.
	if _, err := d.Out.Write(out); err != nil {
		return fmt.Errorf("printing the rewritten call: %w", err)
	}
	return nil
}

// wait is how long enter may hold the call for memory: a tenth of the time the
// call has, so that the command keeps the rest. Zero leaves it to enter.
func wait(timeout *float64, background bool) time.Duration {
	limit, most := callDefault, 10*time.Second
	given := timeout != nil && *timeout > 0
	if background {
		if !given {
			return 0
		}
		most = time.Minute
	}
	if given {
		// Capped before the conversion, which a huge number would overflow.
		limit = time.Duration(min(*timeout, 1e9)) * time.Millisecond
	}
	return max(min(limit/10, most), 100*time.Millisecond).Truncate(time.Millisecond)
}

// encode is json.Marshal without HTML escaping, which would turn a command's
// <, > and & into escapes.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, fmt.Errorf("encoding the hook's answer: %w", err)
	}
	return b.Bytes(), nil
}
